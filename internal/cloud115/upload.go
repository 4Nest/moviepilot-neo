package cloud115

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

const (
	minUploadPartSize     = 1 * 1024 * 1024
	uploadPartCountTarget = 96
	hashIndexCacheKey     = "hash_index_v1"
	resumeStateVersion    = 1
)

var uploadPartSizeSteps = []int64{
	10 * 1024 * 1024,
	16 * 1024 * 1024,
	32 * 1024 * 1024,
	64 * 1024 * 1024,
	128 * 1024 * 1024,
	256 * 1024 * 1024,
	512 * 1024 * 1024,
	1024 * 1024 * 1024,
}

func calcUploadPartSize(fileSize int64) int64 {
	if fileSize <= 0 {
		return uploadPartSizeSteps[0]
	}
	target := (fileSize + uploadPartCountTarget - 1) / uploadPartCountTarget
	if target < minUploadPartSize {
		target = minUploadPartSize
	}
	for _, step := range uploadPartSizeSteps {
		if target <= step {
			return step
		}
	}
	return uploadPartSizeSteps[len(uploadPartSizeSteps)-1]
}

func expectedPartSize(partNumber int, partSize, fileSize int64) int64 {
	offset := int64(partNumber-1) * partSize
	rem := fileSize - offset
	if rem <= 0 {
		return 0
	}
	if rem < partSize {
		return rem
	}
	return partSize
}

type hashCacheEntry struct {
	Identity  FileIdentity `json:"identity"`
	SHA1      string       `json:"sha1"`
	PreID     string       `json:"preid"`
	UpdatedAt int64        `json:"updated_at"`
}

type hashIndexEntry struct {
	Keys []string `json:"keys"`
}

type resumePartEntry struct {
	ETag string `json:"etag"`
	Size int64  `json:"size"`
}

// ResumeState 保存 OSS 分片断点续传状态，供断线恢复与优雅停机持久化。
type ResumeState struct {
	Version    int                        `json:"version"`
	Identity   FileIdentity               `json:"identity"`
	FileSHA1   string                     `json:"file_sha1"`
	TargetCID  string                     `json:"target_cid"`
	TargetName string                     `json:"target_name"`
	PickCode   string                     `json:"pick_code"`
	Bucket     string                     `json:"bucket"`
	Object     string                     `json:"object"`
	UploadID   string                     `json:"upload_id"`
	PartSize   int64                      `json:"part_size"`
	Parts      map[string]resumePartEntry `json:"parts"`
	UpdatedAt  int64                      `json:"updated_at"`
}

func hashCacheKey(id FileIdentity) string {
	b, _ := json.Marshal(id)
	sum := sha256.Sum256(b)
	return "hash_" + hex.EncodeToString(sum[:])
}

func resumeCacheKey(id FileIdentity, targetCID, targetName string) string {
	b, _ := json.Marshal([]any{id, targetCID, targetName})
	sum := sha256.Sum256(b)
	return "resume_" + hex.EncodeToString(sum[:])
}

func (c *Client) getOrCalcUploadDigests(localPath string) (FileIdentity, string, string, error) {
	idBefore, err := BuildFileIdentity(localPath)
	if err != nil {
		return FileIdentity{}, "", "", err
	}
	key := hashCacheKey(idBefore)
	if raw, ok := c.uploadCache.Get(key); ok {
		var entry hashCacheEntry
		if json.Unmarshal(raw, &entry) == nil &&
			entry.Identity == idBefore &&
			len(entry.SHA1) == 40 && len(entry.PreID) == 40 {
			return idBefore, entry.SHA1, entry.PreID, nil
		}
	}

	fullSHA1, preID, err := CalcUploadDigests(localPath)
	if err != nil {
		return FileIdentity{}, "", "", err
	}
	idAfter, statErr := BuildFileIdentity(localPath)
	if statErr == nil && idAfter == idBefore {
		c.storeHashCacheEntry(key, idBefore, fullSHA1, preID)
	} else if statErr == nil {
		idBefore = idAfter
	}
	return idBefore, fullSHA1, preID, nil
}

func (c *Client) storeHashCacheEntry(key string, id FileIdentity, sha1Hex, preID string) {
	payload, err := json.Marshal(hashCacheEntry{
		Identity:  id,
		SHA1:      sha1Hex,
		PreID:     preID,
		UpdatedAt: time.Now().Unix(),
	})
	if err != nil {
		return
	}
	_ = c.uploadCache.Set(key, payload, DefaultUploadCacheTTL)

	c.uploadCacheLock.Lock()
	defer c.uploadCacheLock.Unlock()
	var idx hashIndexEntry
	if raw, ok := c.uploadCache.Get(hashIndexCacheKey); ok {
		_ = json.Unmarshal(raw, &idx)
	}
	filtered := make([]string, 0, len(idx.Keys)+1)
	for _, k := range idx.Keys {
		if k != "" && k != key {
			filtered = append(filtered, k)
		}
	}
	filtered = append(filtered, key)
	for len(filtered) > DefaultHashCacheMax {
		evict := filtered[0]
		filtered = filtered[1:]
		_ = c.uploadCache.Delete(evict)
	}
	if b, err := json.Marshal(hashIndexEntry{Keys: filtered}); err == nil {
		_ = c.uploadCache.Set(hashIndexCacheKey, b, DefaultUploadCacheTTL)
	}
}

// SnapshotPendingResumes 导出当前所有未完成的分片续传状态（供 6 步优雅停机步骤 3 落盘保存）。
func (c *Client) SnapshotPendingResumes() map[string]ResumeState {
	rawMap := c.uploadCache.SnapshotKeys("resume_")
	out := make(map[string]ResumeState, len(rawMap))
	for k, v := range rawMap {
		var st ResumeState
		if json.Unmarshal(v, &st) == nil {
			out[k] = st
		}
	}
	return out
}

// ============================
// 文件/目录基础操作
// ============================

// GetItemStrict 严格查询指定云端路径，确认不存在返回 (nil, nil)，网络/风控不确定返回错误。
// 内置 singleflight 同路径并发折叠，避免多协程同时查询同一父目录触发 115 秒级流控。
func (c *Client) GetItemStrict(ctx context.Context, cloudPath string) (*FileItem, error) {
	if err := domain.AssertNotHTTPURL(cloudPath); err != nil {
		return nil, err
	}
	norm := normalizeCloudPath(cloudPath, false)
	sfKey := "getitem:" + norm
	v, err, _ := c.readSF.Do(sfKey, func() (any, error) {
		form := url.Values{}
		form.Set("path", norm)
		raw, err := c.doOpenAPIRequest(ctx, domain.QoSP1Transfer, BucketAPI, http.MethodPost, "/open/folder/get_info", nil, form, "", getInfoAcceptedCodes)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrStorageQuery, err)
		}
		var parsed struct {
			Data json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(raw, &parsed); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrStorageQuery, err)
		}
		var info folderInfoData
		if err := unmarshalObjectOrEmpty(parsed.Data, &info); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrStorageQuery, err)
		}
		if info.FileID.String() == "" {
			return (*FileItem)(nil), nil
		}
		return info.toFileItem(c.cfg.StorageSlug, norm, 0), nil
	})
	if err != nil {
		return nil, err
	}
	item, _ := v.(*FileItem)
	if item == nil {
		return nil, nil
	}
	cp := *item
	return &cp, nil
}

// GetItem 查询指定云端路径，出错或不存在返回 nil。
func (c *Client) GetItem(ctx context.Context, cloudPath string) (*FileItem, error) {
	return c.GetItemStrict(ctx, cloudPath)
}

// GetInfoByID 按 file_id 查询 115 元数据（优先供秒传确认与断层单点自愈使用）。
func (c *Client) GetInfoByID(ctx context.Context, priority domain.QoSPriority, fileID string) (*folderInfoData, error) {
	q := url.Values{}
	q.Set("file_id", fileID)
	raw, err := c.doOpenAPIRequest(ctx, priority, BucketAPI, http.MethodGet, "/open/folder/get_info", q, nil, "", getInfoAcceptedCodes)
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, err
	}
	var info folderInfoData
	if err := unmarshalObjectOrEmpty(parsed.Data, &info); err != nil {
		return nil, err
	}
	if info.FileID.String() == "" {
		return nil, nil
	}
	return &info, nil
}

type flexString string

func (f *flexString) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(string(b))
	if s == "" || s == "null" {
		*f = ""
		return nil
	}
	if strings.HasPrefix(s, `"`) {
		var str string
		if err := json.Unmarshal(b, &str); err != nil {
			return err
		}
		*f = flexString(str)
		return nil
	}
	*f = flexString(s)
	return nil
}

func (f flexString) String() string { return string(f) }

type folderInfoData struct {
	FileID       flexString `json:"file_id"`
	FileName     string     `json:"file_name"`
	FileCategory flexString `json:"file_category"`
	PickCode     string     `json:"pick_code"`
	SizeByte     any        `json:"size_byte"`
	Size         any        `json:"size"`
	Utime        any        `json:"utime"`
	SHA1         string     `json:"sha1"`
	Paths        []struct {
		FileID flexString `json:"file_id"`
		Name   string     `json:"file_name"`
	} `json:"paths"`
}

func (d *folderInfoData) exactSize() (int64, bool) {
	if d.SizeByte != nil {
		if n := parseAnyInt64(d.SizeByte); n > 0 || fmt.Sprint(d.SizeByte) == "0" {
			return n, true
		}
	}
	if d.Size != nil {
		s := strings.TrimSpace(fmt.Sprint(d.Size))
		if s != "" {
			if n, err := strconv.ParseInt(s, 10, 64); err == nil {
				return n, true
			}
		}
	}
	return 0, false
}

func (d *folderInfoData) toFileItem(storageSlug, fullPath string, fallbackSize int64) *FileItem {
	isDir := d.FileCategory.String() == "0"
	name := d.FileName
	if name == "" {
		name = path.Base(strings.TrimSuffix(fullPath, "/"))
	}
	sz, hasSz := d.exactSize()
	if !hasSz && !isDir {
		sz = fallbackSize
	}
	ext := ""
	if !isDir {
		ext = strings.TrimPrefix(path.Ext(name), ".")
	}
	return &FileItem{
		Storage:    storageSlug,
		FileID:     d.FileID.String(),
		PickCode:   d.PickCode,
		Name:       name,
		Path:       normalizeCloudPath(fullPath, isDir),
		Size:       sz,
		SHA1:       d.SHA1,
		IsDir:      isDir,
		Extension:  ext,
		ModifyTime: parseAnyInt64(d.Utime),
	}
}

// ListDir 分页列出指定目录（cid 与展示路径）下的全部直属子项。
func (c *Client) ListDir(ctx context.Context, priority domain.QoSPriority, cid string, dirPath string) ([]FileItem, error) {
	return c.ListDirLimited(ctx, priority, cid, dirPath, 0)
}

// ListDirLimited 分页列出指定目录的直属子项；maxItems > 0 时达到上限即停止翻页，防止文件管理浏览超大目录耗时过长。
// 内置 singleflight 并发折叠，同一目录同上限并发浏览只发一次 OpenAPI 请求。
func (c *Client) ListDirLimited(ctx context.Context, priority domain.QoSPriority, cid string, dirPath string, maxItems int) ([]FileItem, error) {
	if cid == "" {
		cid = "0"
	}
	normDir := normalizeCloudPath(dirPath, true)
	sfKey := fmt.Sprintf("listdir:%s:%d", cid, maxItems)
	v, err, _ := c.readSF.Do(sfKey, func() (any, error) {
		return c.listDirLimitedUncached(ctx, priority, cid, normDir, maxItems)
	})
	if err != nil {
		return nil, err
	}
	items, _ := v.([]FileItem)
	out := make([]FileItem, len(items))
	copy(out, items)
	return out, nil
}

func (c *Client) listDirLimitedUncached(ctx context.Context, priority domain.QoSPriority, cid string, normDir string, maxItems int) ([]FileItem, error) {
	var all []FileItem
	offset := 0
	for {
		pageLimit := 1000
		if maxItems > 0 {
			remain := maxItems - len(all)
			if remain <= 0 {
				break
			}
			if remain < pageLimit {
				pageLimit = remain
			}
		}
		q := url.Values{}
		q.Set("cid", cid)
		q.Set("limit", strconv.Itoa(pageLimit))
		q.Set("offset", strconv.Itoa(offset))
		q.Set("cur", "1")
		q.Set("show_dir", "1")

		raw, err := c.doOpenAPIRequest(ctx, priority, BucketAPI, http.MethodGet, "/open/ufile/files", q, nil, "", defaultAcceptedCodes)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrStorageQuery, err)
		}
		var parsed struct {
			Data json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(raw, &parsed); err != nil {
			return nil, err
		}
		trimmed := strings.TrimSpace(string(parsed.Data))
		if trimmed == "" || trimmed == "null" || trimmed == "{}" {
			break
		}
		var entries []struct {
			FID  flexString `json:"fid"`
			FN   string     `json:"fn"`
			FC   flexString `json:"fc"` // "0"=dir, "1"=file
			FS   any        `json:"fs"`
			ICO  string     `json:"ico"`
			UPT  any        `json:"upt"`
			PC   string     `json:"pc"`
			SHA1 string     `json:"sha1"`
		}
		if err := json.Unmarshal(parsed.Data, &entries); err != nil {
			return nil, err
		}
		if len(entries) == 0 {
			break
		}
		for _, entry := range entries {
			isDir := entry.FC.String() == "0"
			childPath := path.Join(normDir, entry.FN)
			ext := strings.TrimSpace(entry.ICO)
			if !isDir && ext == "" {
				ext = strings.TrimPrefix(path.Ext(entry.FN), ".")
			}
			all = append(all, FileItem{
				Storage:    c.cfg.StorageSlug,
				FileID:     entry.FID.String(),
				ParentCID:  cid,
				PickCode:   entry.PC,
				Name:       entry.FN,
				Path:       normalizeCloudPath(childPath, isDir),
				Size:       parseAnyInt64(entry.FS),
				SHA1:       entry.SHA1,
				IsDir:      isDir,
				Extension:  ext,
				ModifyTime: parseAnyInt64(entry.UPT),
			})
		}
		if len(entries) < pageLimit {
			break
		}
		offset += len(entries)
	}
	return all, nil
}

// CreateFolder 在父目录 CID 下创建单个子目录（若已存在 code=20004 自动查回）。
func (c *Client) CreateFolder(ctx context.Context, parentCID, parentPath, name string) (*FileItem, error) {
	if !isSafeSingleName(name) {
		return nil, ErrInvalidPath
	}
	if parentCID == "" {
		parentCID = "0"
	}
	newPath := normalizeCloudPath(path.Join(normalizeCloudPath(parentPath, true), name), true)
	form := url.Values{}
	form.Set("pid", parentCID)
	form.Set("file_name", name)

	folderAddAccepted := map[int]bool{0: true, 20004: true}
	raw, err := c.doOpenAPIRequest(ctx, domain.QoSP1Transfer, BucketAPI, http.MethodPost, "/open/folder/add", nil, form, "", folderAddAccepted)
	if err != nil {
		return nil, err
	}
	var parsed struct {
		State   flexBool        `json:"state"`
		Code    flexInt64       `json:"code"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, err
	}
	if !bool(parsed.State) {
		if parsed.Code == 20004 {
			return c.GetItem(ctx, newPath)
		}
		return nil, fmt.Errorf("cloud115 创建目录失败 (%d): %s %s", parsed.Code, newPath, strings.TrimSpace(parsed.Message))
	}
	var data struct {
		FileID flexString `json:"file_id"`
	}
	if err := unmarshalObjectOrEmpty(parsed.Data, &data); err != nil {
		return nil, err
	}
	return &FileItem{
		Storage:    c.cfg.StorageSlug,
		FileID:     data.FileID.String(),
		ParentCID:  parentCID,
		Name:       name,
		Path:       newPath,
		IsDir:      true,
		ModifyTime: time.Now().Unix(),
	}, nil
}

// EnsureFolder 确保多级云端目录存在（不存在逐级创建）。
func (c *Client) EnsureFolder(ctx context.Context, cloudDir string) (*FileItem, error) {
	if err := domain.AssertNotHTTPURL(cloudDir); err != nil {
		return nil, err
	}
	norm := normalizeCloudPath(cloudDir, true)
	if norm == "/" {
		return &FileItem{Storage: c.cfg.StorageSlug, FileID: "0", Path: "/", Name: "/", IsDir: true}, nil
	}
	if existing, err := c.GetItem(ctx, norm); err == nil && existing != nil {
		return existing, nil
	}
	cur := &FileItem{Storage: c.cfg.StorageSlug, FileID: "0", Path: "/", IsDir: true}
	for _, seg := range strings.Split(strings.Trim(norm, "/"), "/") {
		if seg == "" {
			continue
		}
		children, err := c.ListDir(ctx, domain.QoSP1Transfer, cur.FileID, cur.Path)
		if err != nil {
			return nil, err
		}
		var found *FileItem
		for i := range children {
			if children[i].IsDir && children[i].Name == seg {
				found = &children[i]
				break
			}
		}
		if found != nil {
			cur = found
			continue
		}
		created, err := c.CreateFolder(ctx, cur.FileID, cur.Path, seg)
		if err != nil {
			return nil, err
		}
		cur = created
	}
	return cur, nil
}

// Rename 重命名云端单个文件或目录。
func (c *Client) Rename(ctx context.Context, fileID, newName string) error {
	if !isSafeSingleName(newName) || strings.TrimSpace(fileID) == "" {
		return ErrInvalidPath
	}
	form := url.Values{}
	form.Set("file_id", fileID)
	form.Set("file_name", newName)
	raw, err := c.doOpenAPIRequest(ctx, domain.QoSP1Transfer, BucketAPI, http.MethodPost, "/open/ufile/update", nil, form, "", defaultAcceptedCodes)
	if err != nil {
		return err
	}
	var parsed struct {
		State flexBool `json:"state"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil || !bool(parsed.State) {
		return errors.New("cloud115 重命名未确认成功")
	}
	return nil
}

// Move 批量将 fileIDs 秒移至目标目录 destCID。
func (c *Client) Move(ctx context.Context, fileIDs []string, destCID string) error {
	if len(fileIDs) == 0 || strings.TrimSpace(destCID) == "" {
		return ErrInvalidPath
	}
	form := url.Values{}
	form.Set("file_ids", strings.Join(fileIDs, ","))
	form.Set("to_cid", destCID)
	raw, err := c.doOpenAPIRequest(ctx, domain.QoSP1Transfer, BucketAPI, http.MethodPost, "/open/ufile/move", nil, form, "", defaultAcceptedCodes)
	if err != nil {
		return err
	}
	var parsed struct {
		State flexBool `json:"state"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil || !bool(parsed.State) {
		return errors.New("cloud115 移动未确认成功")
	}
	return nil
}

// CloudRenameAndMove 执行计划 7.1 规范的「先云端改名 + 同步改名伴生字幕 → 后秒移至目标目录」原子流程。
func (c *Client) CloudRenameAndMove(ctx context.Context, mainFile FileItem, companions []FileItem, newMainName string, destDirCID string) error {
	if !isSafeSingleName(newMainName) || destDirCID == "" || mainFile.FileID == "" {
		return ErrInvalidPath
	}
	newStem := strings.TrimSuffix(newMainName, path.Ext(newMainName))
	oldStem := strings.TrimSuffix(mainFile.Name, path.Ext(mainFile.Name))

	// 1. 先改名主视频文件
	if mainFile.Name != newMainName {
		if err := c.Rename(ctx, mainFile.FileID, newMainName); err != nil {
			return fmt.Errorf("云端主文件改名失败: %w", err)
		}
	}
	moveIDs := []string{mainFile.FileID}

	// 2. 同步改名同级伴生字幕（保留语言后缀如 .zh-cn.ass）
	for _, sub := range companions {
		if sub.FileID == "" {
			continue
		}
		targetSubName := sub.Name
		if oldStem != "" && strings.HasPrefix(sub.Name, oldStem) {
			suffix := strings.TrimPrefix(sub.Name, oldStem)
			if suffix != "" && isSafeSingleName(newStem+suffix) {
				targetSubName = newStem + suffix
			}
		}
		if targetSubName != sub.Name {
			if err := c.Rename(ctx, sub.FileID, targetSubName); err != nil {
				return fmt.Errorf("云端伴生字幕改名失败(%s): %w", sub.Name, err)
			}
		}
		moveIDs = append(moveIDs, sub.FileID)
	}

	// 3. 统一秒移至目标媒体库目录
	return c.Move(ctx, moveIDs, destDirCID)
}

// Delete 删除云端文件或目录（严格拦截根目录与 .. 路径穿越）。
func (c *Client) Delete(ctx context.Context, item FileItem) error {
	if item.Path != "" {
		if hasParentTraversal(item.Path) {
			return ErrInvalidPath
		}
		norm := normalizeCloudPath(item.Path, false)
		if norm == "/" || norm == "." || norm == ".." {
			return ErrInvalidPath
		}
	}
	fid := strings.TrimSpace(item.FileID)
	if fid == "" && item.Path != "" {
		resolved, err := c.GetItem(ctx, item.Path)
		if err != nil || resolved == nil {
			return ErrNotFound
		}
		fid = resolved.FileID
	}
	if fid == "" {
		return ErrInvalidPath
	}
	form := url.Values{}
	form.Set("file_ids", fid)
	raw, err := c.doOpenAPIRequest(ctx, domain.QoSP1Transfer, BucketAPI, http.MethodPost, "/open/ufile/delete", nil, form, "", defaultAcceptedCodes)
	if err != nil {
		return err
	}
	var parsed struct {
		State flexBool `json:"state"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil || !bool(parsed.State) {
		return errors.New("cloud115 删除未确认成功")
	}
	return nil
}

// AccountInfo 查询 115 账号身份、VIP 等级与空间容量（300s 短期缓存，风控冷却期间回退最后已知信息）。
func (c *Client) AccountInfo(ctx context.Context) (*AccountInfo, error) {
	now := time.Now()
	c.usageMu.RLock()
	if c.accountCache != nil && (now.Before(c.usageCachedTo) || c.qos.IsGlobalGuardActive() || c.qos.IsChannelCooling("openapi")) {
		cp := *c.accountCache
		c.usageMu.RUnlock()
		return &cp, nil
	}
	c.usageMu.RUnlock()

	raw, err := c.doOpenAPIRequest(ctx, domain.QoSP2Backfill, BucketAPI, http.MethodGet, "/open/user/info", nil, nil, "", defaultAcceptedCodes)
	if err != nil {
		c.usageMu.RLock()
		defer c.usageMu.RUnlock()
		if c.accountCache != nil {
			cp := *c.accountCache
			return &cp, nil
		}
		return nil, err
	}
	var parsed struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, err
	}
	var data struct {
		UserID    flexString `json:"user_id"`
		UserName  string     `json:"user_name"`
		UserFaceS string     `json:"user_face_s"`
		UserFaceM string     `json:"user_face_m"`
		UserFaceL string     `json:"user_face_l"`
		VIPInfo   struct {
			LevelName string    `json:"level_name"`
			Expire    flexInt64 `json:"expire"`
		} `json:"vip_info"`
		SpaceInfo struct {
			AllTotal struct {
				Size       flexInt64 `json:"size"`
				SizeFormat string    `json:"size_format"`
			} `json:"all_total"`
			AllRemain struct {
				Size       flexInt64 `json:"size"`
				SizeFormat string    `json:"size_format"`
			} `json:"all_remain"`
			AllUse struct {
				Size       flexInt64 `json:"size"`
				SizeFormat string    `json:"size_format"`
			} `json:"all_use"`
		} `json:"rt_space_info"`
	}
	if err := unmarshalObjectOrEmpty(parsed.Data, &data); err != nil {
		return nil, err
	}
	total := int64(data.SpaceInfo.AllTotal.Size)
	avail := int64(data.SpaceInfo.AllRemain.Size)
	used := int64(data.SpaceInfo.AllUse.Size)
	if used <= 0 && total > avail {
		used = total - avail
	}
	avatar := firstNonEmptyTip(data.UserFaceM, data.UserFaceS, data.UserFaceL)
	info := &AccountInfo{
		UserID:       strings.TrimSpace(data.UserID.String()),
		UserName:     strings.TrimSpace(data.UserName),
		Avatar:       avatar,
		VIPLevel:     strings.TrimSpace(data.VIPInfo.LevelName),
		VIPExpire:    int64(data.VIPInfo.Expire),
		Total:        total,
		Available:    avail,
		Used:         used,
		TotalFormat:  strings.TrimSpace(data.SpaceInfo.AllTotal.SizeFormat),
		UsedFormat:   strings.TrimSpace(data.SpaceInfo.AllUse.SizeFormat),
		RemainFormat: strings.TrimSpace(data.SpaceInfo.AllRemain.SizeFormat),
	}
	u := &StorageUsage{
		Total:     total,
		Available: avail,
		Used:      used,
	}
	c.usageMu.Lock()
	c.accountCache = info
	c.usageCache = u
	c.usageCachedTo = now.Add(DefaultUsageCacheTTL)
	c.usageMu.Unlock()
	cp := *info
	return &cp, nil
}

// Usage 查询 115 账号容量（300s 短期缓存，风控冷却期间回退返回最后已知容量）。
func (c *Client) Usage(ctx context.Context) (*StorageUsage, error) {
	info, err := c.AccountInfo(ctx)
	if err != nil {
		return nil, err
	}
	return &StorageUsage{
		Total:     info.Total,
		Available: info.Available,
		Used:      info.Used,
	}, nil
}

// ============================
// 工业级上传：秒传 + 700/701 二次认证 + 同名同 SHA1 冗余收敛 + OSS 轻量断点续传
// ============================

// flexBool 兼容 115 PHP 接口返回布尔、整数 1/0 或字符串 "true"/"1"。
type flexBool bool

func (f *flexBool) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(strings.Trim(string(b), `"`))
	switch strings.ToLower(s) {
	case "true", "1":
		*f = true
	default:
		*f = false
	}
	return nil
}

type uploadCallbackMeta struct {
	Callback    string `json:"callback"`
	CallbackVar string `json:"callback_var"`
}

// UnmarshalJSON 容错 115 PHP 接口在秒传(status=2)或二次挑战(code=700/701)时返回 "callback": [] / null / ""。
func (m *uploadCallbackMeta) UnmarshalJSON(b []byte) error {
	type alias uploadCallbackMeta
	var tmp alias
	if err := unmarshalObjectOrEmpty(json.RawMessage(b), &tmp); err != nil {
		return err
	}
	*m = uploadCallbackMeta(tmp)
	return nil
}

type uploadInitData struct {
	Status    flexInt64          `json:"status"` // 2=秒传成功
	Code      flexInt64          `json:"code"`   // 700/701=需二次认证
	FileID    flexString         `json:"file_id"`
	PickCode  string             `json:"pick_code"`
	Bucket    string             `json:"bucket"`
	Object    string             `json:"object"`
	Callback  uploadCallbackMeta `json:"callback"`
	SignKey   string             `json:"sign_key"`
	SignCheck string             `json:"sign_check"`
}

// UploadProgressFunc 用于汇报上传百分比 [0, 100]。
type UploadProgressFunc func(percent float64)

// UploadProgress 描述 115 上传各阶段的实时字节进度、瞬时速率与预计剩余时间。
type UploadProgress struct {
	Stage            string  `json:"stage"` // hashing | rapid_checking | rapid_hit | uploading | completing
	UploadedBytes    int64   `json:"uploaded_bytes"`
	TotalBytes       int64   `json:"total_bytes"`
	Percent          float64 `json:"percent"`
	SpeedBytesPerSec int64   `json:"speed_bps"`
	ETASeconds       int64   `json:"eta_seconds"`
	PartNumber       int     `json:"part_num"`
	TotalParts       int     `json:"total_parts"`
}

// UploadOptions 控制秒传探测策略与细粒度进度回调。
type UploadOptions struct {
	// RapidOnly 为 true 时仅执行秒传协商与二次认证；未命中时不走 OSS 分片上传，返回 NeedUpload=true。
	RapidOnly bool
	// OnProgress 简化百分比回调（兼容既有调用方）。
	OnProgress UploadProgressFunc
	// OnProgressEvent 结构化字节级进度回调。
	OnProgressEvent func(UploadProgress)
}

// UploadOutcome 明确区分本次 115 入库是「秒传命中」还是「OSS 分片上传」。
type UploadOutcome struct {
	Item       *FileItem
	Rapid      bool
	NeedUpload bool
	FileSize   int64
	FileSHA1   string
}

type partProgressReader struct {
	r           io.Reader
	baseBytes   int64
	totalBytes  int64
	partNum     int
	totalParts  int
	startTime   time.Time
	startBytes  int64
	lastEmit    time.Time
	readInPart  int64
	onEvent     func(UploadProgress)
	onPercent   UploadProgressFunc
}

func (pr *partProgressReader) Read(p []byte) (int, error) {
	n, err := pr.r.Read(p)
	if n > 0 {
		pr.readInPart += int64(n)
		now := time.Now()
		if now.Sub(pr.lastEmit) >= 200*time.Millisecond || err == io.EOF {
			pr.lastEmit = now
			cur := pr.baseBytes + pr.readInPart
			if pr.totalBytes > 0 && cur > pr.totalBytes {
				cur = pr.totalBytes
			}
			pct := 0.0
			if pr.totalBytes > 0 {
				pct = float64(cur*100) / float64(pr.totalBytes)
				if pct > 99.9 {
					pct = 99.9
				}
			}
			elapsed := now.Sub(pr.startTime).Seconds()
			var speed int64
			var eta int64
			if elapsed > 0.05 {
				delta := cur - pr.startBytes
				if delta > 0 {
					speed = int64(float64(delta) / elapsed)
					if speed > 0 && pr.totalBytes > cur {
						eta = (pr.totalBytes - cur) / speed
					}
				}
			}
			if pr.onPercent != nil {
				pr.onPercent(pct)
			}
			if pr.onEvent != nil {
				pr.onEvent(UploadProgress{
					Stage:            "uploading",
					UploadedBytes:    cur,
					TotalBytes:       pr.totalBytes,
					Percent:          pct,
					SpeedBytesPerSec: speed,
					ETASeconds:       eta,
					PartNumber:       pr.partNum,
					TotalParts:       pr.totalParts,
				})
			}
		}
	}
	return n, err
}

// Upload 执行完整 115 工业级上传（向后兼容入口，直接委托 UploadWithOptions）。
func (c *Client) Upload(ctx context.Context, targetDir FileItem, localPath string, newName string, onProgress UploadProgressFunc) (*FileItem, error) {
	out, err := c.UploadWithOptions(ctx, targetDir, localPath, newName, UploadOptions{
		OnProgress: onProgress,
	})
	if err != nil {
		return nil, err
	}
	return out.Item, nil
}

// UploadWithOptions 执行完整 115 秒传探测与 OSS 分片断点续传，返回明确的 Rapid/NeedUpload 结果并实时上报字节级进度：
// 1. 强身份 7 天缓存 + 单遍流式 SHA1 & 128MiB preid；
// 2. Step 1 初始化 + Step 2 700/701 sign_check 闭区间大写 SHA1 二次认证；
// 3. Step 3 秒传确认 (0s, 0.25s, 0.5s, 1.0s) + 同名同大小同 SHA1 冗余副本收敛；
// 4. 若 RapidOnly=true 且未命中秒传，零流量消耗立即返回 NeedUpload=true；
// 5. Step 4~6 纯 Go OSS V1 HMAC-SHA1 分片断点续传（含 ListParts 严格一致性恢复、实时速率上报与孤儿会话清理）。
func (c *Client) UploadWithOptions(ctx context.Context, targetDir FileItem, localPath string, newName string, opts UploadOptions) (*UploadOutcome, error) {
	uploadStart := time.Now()
	logger := c.Logger()
	if newName == "" {
		newName = filepath.Base(localPath)
	}
	if !isSafeSingleName(newName) {
		return nil, ErrInvalidPath
	}
	emitEvent := func(ev UploadProgress) {
		if opts.OnProgressEvent != nil {
			opts.OnProgressEvent(ev)
		}
	}

	var preStatSize int64
	if fi, serr := os.Stat(localPath); serr == nil && !fi.IsDir() {
		preStatSize = fi.Size()
	}
	emitEvent(UploadProgress{
		Stage:      "hashing",
		TotalBytes: preStatSize,
		Percent:    0,
	})

	identity, fileSHA1, filePreID, err := c.getOrCalcUploadDigests(localPath)
	if err != nil {
		return nil, err
	}
	fileSize := identity.Size

	targetCID := strings.TrimSpace(targetDir.FileID)
	if targetCID == "" {
		if targetDir.Path == "/" || targetDir.Path == "" {
			targetCID = "0"
		} else {
			resolved, rerr := c.GetItem(ctx, targetDir.Path)
			if rerr != nil || resolved == nil || resolved.FileID == "" {
				return nil, fmt.Errorf("cloud115 获取目标上传目录 %s 失败", targetDir.Path)
			}
			targetCID = resolved.FileID
		}
	}
	targetPath := normalizeCloudPath(path.Join(normalizeCloudPath(targetDir.Path, true), newName), false)
	targetParam := "U_1_" + targetCID
	rKey := resumeCacheKey(identity, targetCID, newName)

	emitEvent(UploadProgress{
		Stage:      "rapid_checking",
		TotalBytes: fileSize,
		Percent:    0,
	})

	// Step 1 & Step 2: 初始化与 700/701 二次挑战
	initData, err := c.negotiateUploadSession(ctx, localPath, newName, fileSize, targetParam, fileSHA1, filePreID)
	if err != nil {
		return nil, err
	}

	// Step 3: 秒传命中
	if initData.Status == 2 {
		_ = c.uploadCache.Delete(rKey)
		item, confirmErr := c.confirmRapidUpload(ctx, initData.FileID.String(), targetPath, fileSize, targetCID, fileSHA1)
		if confirmErr != nil {
			return nil, confirmErr
		}
		if opts.OnProgress != nil {
			opts.OnProgress(100)
		}
		emitEvent(UploadProgress{
			Stage:         "rapid_hit",
			UploadedBytes: fileSize,
			TotalBytes:    fileSize,
			Percent:       100,
		})
		c.publishCloudUploaded(ctx, item)
		if logger != nil {
			logger.InfoContext(ctx, fmt.Sprintf("115 秒传命中：%s", newName),
				"mode", "rapid", "title", newName, "size", fileSize, "span_ms", time.Since(uploadStart).Milliseconds())
		}
		return &UploadOutcome{
			Item:     item,
			Rapid:    true,
			FileSize: fileSize,
			FileSHA1: fileSHA1,
		}, nil
	}

	// 仅探测秒传模式：未命中时不进入 OSS 分片上传，由上层按延迟等待或跳过策略处理
	if opts.RapidOnly {
		return &UploadOutcome{
			Rapid:      false,
			NeedUpload: true,
			FileSize:   fileSize,
			FileSHA1:   fileSHA1,
		}, nil
	}

	// Step 4: 获取 OSS STS 临时凭证
	ossCred, err := c.getUploadToken(ctx)
	if err != nil {
		return nil, err
	}

	partSize := int64(0)
	if fileSize > 0 {
		partSize = calcUploadPartSize(fileSize)
	}

	bucketName := initData.Bucket
	objectName := initData.Object
	pickCode := initData.PickCode
	callback := initData.Callback

	var ossClient *OSSClient
	var uploadID string
	uploadedParts := make(map[int]OSSPart)

	// Step 5: 尝试分片断点续传恢复
	restored := false
	resumedParts := 0
	if fileSize > 0 {
		if rClient, rState, rCb, rParts, ok := c.tryRestoreMultipart(ctx, rKey, identity, fileSHA1, fileSize, targetCID, newName, targetParam, ossCred, partSize); ok {
			ossClient = rClient
			bucketName = rState.Bucket
			objectName = rState.Object
			uploadID = rState.UploadID
			pickCode = rState.PickCode
			partSize = rState.PartSize
			callback = rCb
			uploadedParts = rParts
			restored = true
			resumedParts = len(rParts)
			if logger != nil {
				totalEst := int(math.Ceil(float64(fileSize) / float64(partSize)))
				logger.InfoContext(ctx, fmt.Sprintf("115 分片上传命中断点续传恢复：%s（已恢复 %d/%d 分片）", newName, resumedParts, totalEst),
					"mode", "resume", "title", newName, "resumed_parts", resumedParts, "total_parts", totalEst, "size", fileSize)
			}
		}
	}

	if !restored {
		if cb, ok := c.requestUploadResumeCallback(ctx, fileSize, targetParam, fileSHA1, pickCode); ok {
			callback = cb
		}
		ossClient = NewOSSClient(ossCred, bucketName, c.uploadHTTP)
	}

	cbHeaders := map[string]string{
		"x-oss-callback":         encodeOSSCallbackHeader(callback.Callback),
		"x-oss-callback-var":     encodeOSSCallbackHeader(callback.CallbackVar),
		"x-oss-forbid-overwrite": "false",
	}

	persistResume := func(activeID string) {
		partsMap := make(map[string]resumePartEntry, len(uploadedParts))
		for num, p := range uploadedParts {
			partsMap[strconv.Itoa(num)] = resumePartEntry{
				ETag: p.ETag,
				Size: expectedPartSize(num, partSize, fileSize),
			}
		}
		b, _ := json.Marshal(ResumeState{
			Version:    resumeStateVersion,
			Identity:   identity,
			FileSHA1:   fileSHA1,
			TargetCID:  targetCID,
			TargetName: newName,
			PickCode:   pickCode,
			Bucket:     bucketName,
			Object:     objectName,
			UploadID:   activeID,
			PartSize:   partSize,
			Parts:      partsMap,
			UpdatedAt:  time.Now().Unix(),
		})
		_ = c.uploadCache.Set(rKey, b, DefaultUploadCacheTTL)
	}

	completing := false
	finished := false
	shouldAbort := false
	defer func() {
		if uploadID != "" && !finished && (shouldAbort || len(uploadedParts) == 0) {
			_ = c.uploadCache.Delete(rKey)
			_ = ossClient.AbortMultipartUpload(context.Background(), objectName, uploadID)
		}
	}()

	if fileSize == 0 {
		cbBody, putErr := ossClient.PutObject(ctx, objectName, nil, cbHeaders)
		_ = c.uploadCache.Delete(rKey)
		if putErr != nil {
			var oe *OSSError
			if errors.As(putErr, &oe) && oe.Code == "FileAlreadyExists" {
				finished = true
			} else {
				return nil, putErr
			}
		} else {
			if err := verifyOSSCallbackJSON(cbBody); err != nil {
				return nil, err
			}
			finished = true
		}
	} else {
		totalParts := int(math.Ceil(float64(fileSize) / float64(partSize)))
		if uploadID == "" {
			uid, initErr := ossClient.InitiateMultipartUpload(ctx, objectName)
			if initErr != nil {
				return nil, initErr
			}
			uploadID = uid
			persistResume(uploadID)
		}

		var uploadedBytes int64
		for num := range uploadedParts {
			uploadedBytes += expectedPartSize(num, partSize, fileSize)
		}
		sessionStart := time.Now()
		sessionStartBytes := uploadedBytes

		initPct := float64(uploadedBytes*100) / float64(fileSize)
		if opts.OnProgress != nil && uploadedBytes > 0 {
			opts.OnProgress(initPct)
		}
		emitEvent(UploadProgress{
			Stage:         "uploading",
			UploadedBytes: uploadedBytes,
			TotalBytes:    fileSize,
			Percent:       initPct,
			PartNumber:    len(uploadedParts),
			TotalParts:    totalParts,
		})

		rawFile, err := os.Open(localPath)
		if err != nil {
			return nil, err
		}
		reader := NewDropBehindReader(rawFile, defaultDropBehindSize)
		defer reader.Close()

		for partNum := 1; partNum <= totalParts; partNum++ {
			if _, done := uploadedParts[partNum]; done {
				continue
			}
			if err := ctx.Err(); err != nil {
				// 保留已确认分片进度供断点续传
				return nil, err
			}
			offset := int64(partNum-1) * partSize
			wantSize := expectedPartSize(partNum, partSize, fileSize)
			if _, err := reader.Seek(offset, io.SeekStart); err != nil {
				return nil, err
			}
			partBody := &partProgressReader{
				r:          io.LimitReader(reader, wantSize),
				baseBytes:  uploadedBytes,
				totalBytes: fileSize,
				partNum:    partNum,
				totalParts: totalParts,
				startTime:  sessionStart,
				startBytes: sessionStartBytes,
				onEvent:    opts.OnProgressEvent,
				onPercent:  opts.OnProgress,
			}
			etag, upErr := ossClient.UploadPart(ctx, objectName, uploadID, partNum, partBody, wantSize)
			if upErr != nil {
				if logger != nil {
					logger.WarnContext(ctx, fmt.Sprintf("115 分片上传中断：%s（第 %d/%d 片，已保存续传断点）", newName, partNum, totalParts),
						"mode", "oss_multipart", "title", newName, "part", partNum, "total_parts", totalParts,
						"span_ms", time.Since(uploadStart).Milliseconds(), "error", upErr.Error())
				}
				return nil, upErr
			}
			reader.ReleaseConsumed()
			uploadedParts[partNum] = OSSPart{PartNumber: partNum, ETag: etag, Size: wantSize}
			persistResume(uploadID)
			uploadedBytes += wantSize
			pct := float64(uploadedBytes*100) / float64(fileSize)
			elapsed := time.Since(sessionStart).Seconds()
			var speed, eta int64
			if elapsed > 0.05 {
				delta := uploadedBytes - sessionStartBytes
				if delta > 0 {
					speed = int64(float64(delta) / elapsed)
					if speed > 0 && fileSize > uploadedBytes {
						eta = (fileSize - uploadedBytes) / speed
					}
				}
			}
			if opts.OnProgress != nil {
				opts.OnProgress(pct)
			}
			emitEvent(UploadProgress{
				Stage:            "uploading",
				UploadedBytes:    uploadedBytes,
				TotalBytes:       fileSize,
				Percent:          pct,
				SpeedBytesPerSec: speed,
				ETASeconds:       eta,
				PartNumber:       partNum,
				TotalParts:       totalParts,
			})
		}

		if len(uploadedParts) != totalParts {
			shouldAbort = true
			return nil, errors.New("cloud115 分片集合不完整，已放弃合并")
		}
		ordered := make([]OSSPart, 0, totalParts)
		for i := 1; i <= totalParts; i++ {
			ordered = append(ordered, uploadedParts[i])
		}
		completing = true
		emitEvent(UploadProgress{
			Stage:         "completing",
			UploadedBytes: fileSize,
			TotalBytes:    fileSize,
			Percent:       99.9,
			PartNumber:    totalParts,
			TotalParts:    totalParts,
		})
		cbBody, compErr := ossClient.CompleteMultipartUpload(ctx, objectName, uploadID, ordered, cbHeaders)
		if compErr != nil {
			var oe *OSSError
			if errors.As(compErr, &oe) && oe.Code == "FileAlreadyExists" {
				finished = true
				_ = c.uploadCache.Delete(rKey)
			} else {
				if completing {
					shouldAbort = true
				}
				return nil, compErr
			}
		} else {
			finished = true
			_ = c.uploadCache.Delete(rKey)
			if err := verifyOSSCallbackJSON(cbBody); err != nil {
				return nil, err
			}
		}
	}

	if opts.OnProgress != nil {
		opts.OnProgress(100)
	}
	emitEvent(UploadProgress{
		Stage:         "completing",
		UploadedBytes: fileSize,
		TotalBytes:    fileSize,
		Percent:       100,
	})
	if logger != nil {
		logger.InfoContext(ctx, fmt.Sprintf("115 OSS 分片上传完成：%s", newName),
			"mode", "oss_multipart", "title", newName, "size", fileSize, "resumed", restored,
			"resumed_parts", resumedParts, "span_ms", time.Since(uploadStart).Milliseconds())
	}
	if item, err := c.GetItem(ctx, targetPath); err == nil && item != nil {
		c.publishCloudUploaded(ctx, item)
		return &UploadOutcome{
			Item:     item,
			Rapid:    false,
			FileSize: fileSize,
			FileSHA1: fileSHA1,
		}, nil
	}
	fallback := &FileItem{
		Storage:    c.cfg.StorageSlug,
		PickCode:   pickCode,
		Name:       newName,
		Path:       targetPath,
		Size:       fileSize,
		SHA1:       fileSHA1,
		IsDir:      false,
		Extension:  strings.TrimPrefix(path.Ext(newName), "."),
		ModifyTime: time.Now().Unix(),
	}
	c.publishCloudUploaded(ctx, fallback)
	return &UploadOutcome{
		Item:     fallback,
		Rapid:    false,
		FileSize: fileSize,
		FileSHA1: fileSHA1,
	}, nil
}

func (c *Client) publishCloudUploaded(ctx context.Context, item *FileItem) {
	if c.cfg.EventPublisher != nil && item != nil {
		c.cfg.EventPublisher.Publish(ctx, domain.EventCloudUploaded, item)
	}
}

func verifyOSSCallbackJSON(body []byte) error {
	var parsed struct {
		State   flexBool `json:"state"`
		Error   string   `json:"error"`
		Message string   `json:"message"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return fmt.Errorf("cloud115 OSS 回调 JSON 解析失败: %w", err)
	}
	if !bool(parsed.State) {
		return fmt.Errorf("cloud115 OSS 回调未确认成功: %s", firstNonEmptyTip(parsed.Error, parsed.Message))
	}
	return nil
}

func (c *Client) negotiateUploadSession(ctx context.Context, localPath, targetName string, fileSize int64, targetParam, fileSHA1, filePreID string) (*uploadInitData, error) {
	form := url.Values{}
	form.Set("file_name", targetName)
	form.Set("file_size", strconv.FormatInt(fileSize, 10))
	form.Set("target", targetParam)
	form.Set("fileid", fileSHA1)
	form.Set("preid", filePreID)

	raw, err := c.doOpenAPIRequest(ctx, domain.QoSP1Transfer, BucketAPI, http.MethodPost, "/open/upload/init", nil, form, "", defaultAcceptedCodes)
	if err != nil {
		return nil, err
	}
	var env struct {
		State   flexBool        `json:"state"`
		Error   string          `json:"error"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, err
	}
	if !bool(env.State) {
		return nil, fmt.Errorf("cloud115 初始化上传失败: %s", firstNonEmptyTip(env.Error, env.Message))
	}
	var res uploadInitData
	if err := unmarshalObjectOrEmpty(env.Data, &res); err != nil {
		return nil, fmt.Errorf("cloud115 解析初始化上传数据失败: %w", err)
	}

	// Step 2: 700 / 701 sign_check 二次认证
	if (res.Code == 700 || res.Code == 701) && res.SignCheck != "" {
		parts := strings.Split(res.SignCheck, "-")
		if len(parts) != 2 {
			return nil, fmt.Errorf("cloud115 非法 sign_check: %s", res.SignCheck)
		}
		start, err1 := strconv.ParseInt(strings.TrimSpace(parts[0]), 10, 64)
		end, err2 := strconv.ParseInt(strings.TrimSpace(parts[1]), 10, 64)
		if err1 != nil || err2 != nil {
			return nil, fmt.Errorf("cloud115 解析 sign_check 区间失败: %s", res.SignCheck)
		}
		signVal, err := CalcRangeSHA1(localPath, start, end)
		if err != nil {
			return nil, err
		}
		form.Set("pick_code", res.PickCode)
		form.Set("sign_key", res.SignKey)
		form.Set("sign_val", signVal)

		raw2, err := c.doOpenAPIRequest(ctx, domain.QoSP1Transfer, BucketAPI, http.MethodPost, "/open/upload/init", nil, form, "", defaultAcceptedCodes)
		if err != nil {
			return nil, err
		}
		var env2 struct {
			State   flexBool        `json:"state"`
			Error   string          `json:"error"`
			Message string          `json:"message"`
			Data    json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(raw2, &env2); err != nil {
			return nil, err
		}
		if !bool(env2.State) {
			return nil, fmt.Errorf("cloud115 上传二次认证失败: %s", firstNonEmptyTip(env2.Error, env2.Message))
		}
		var d2 uploadInitData
		if err := unmarshalObjectOrEmpty(env2.Data, &d2); err != nil {
			return nil, fmt.Errorf("cloud115 解析上传二次认证数据失败: %w", err)
		}
		if d2.PickCode == "" {
			d2.PickCode = res.PickCode
		}
		if d2.Bucket == "" {
			d2.Bucket = res.Bucket
		}
		if d2.Object == "" {
			d2.Object = res.Object
		}
		if d2.Callback.Callback == "" {
			d2.Callback = res.Callback
		}
		res = d2
	}
	return &res, nil
}

func (c *Client) confirmRapidUpload(ctx context.Context, fileID, targetPath string, fileSize int64, targetCID, fileSHA1 string) (*FileItem, error) {
	if fileID != "" && !c.qos.IsGlobalGuardActive() {
		var sizeMissingCandidate *folderInfoData
		totalAttempts := 1 + len(c.cfg.RapidConfirmDelays)
		for attempt := 0; attempt < totalAttempts; attempt++ {
			if attempt > 0 {
				if c.qos.IsGlobalGuardActive() {
					break
				}
				timer := time.NewTimer(c.cfg.RapidConfirmDelays[attempt-1])
				select {
				case <-timer.C:
				case <-ctx.Done():
					timer.Stop()
					return nil, ctx.Err()
				}
			}
			if c.qos.IsGlobalGuardActive() {
				break
			}
			info, err := c.GetInfoByID(ctx, domain.QoSP1Transfer, fileID)
			if err != nil || info == nil {
				continue
			}
			if info.FileID.String() == fileID && info.FileCategory.String() == "1" {
				sz, hasSz := info.exactSize()
				if hasSz && sz == fileSize {
					confirmed := info.toFileItem(c.cfg.StorageSlug, targetPath, fileSize)
					return c.reconcileRapidUpload(ctx, confirmed, targetCID, fileSHA1)
				}
				if !hasSz {
					sizeMissingCandidate = info
				}
			}
		}
		if sizeMissingCandidate != nil {
			confirmed := sizeMissingCandidate.toFileItem(c.cfg.StorageSlug, targetPath, fileSize)
			return c.reconcileRapidUpload(ctx, confirmed, targetCID, fileSHA1)
		}
	}

	if !c.qos.IsGlobalGuardActive() {
		if item, err := c.GetItem(ctx, targetPath); err == nil && item != nil {
			return item, nil
		}
	}
	name := path.Base(targetPath)
	return &FileItem{
		Storage:    c.cfg.StorageSlug,
		FileID:     fileID,
		Name:       name,
		Path:       targetPath,
		Size:       fileSize,
		SHA1:       fileSHA1,
		IsDir:      false,
		Extension:  strings.TrimPrefix(path.Ext(name), "."),
		ModifyTime: time.Now().Unix(),
	}, nil
}

// reconcileRapidUpload 收敛秒传偶发的同目录、同名、同大小、同 SHA1 冗余副本，仅删本次冗余副本。
func (c *Client) reconcileRapidUpload(ctx context.Context, uploaded *FileItem, targetCID, fileSHA1 string) (*FileItem, error) {
	if targetCID == "" || fileSHA1 == "" || uploaded.FileID == "" || uploaded.Path == "" || c.qos.IsGlobalGuardActive() {
		return uploaded, nil
	}
	retained, err := c.GetItem(ctx, uploaded.Path)
	if err != nil || retained == nil || retained.FileID == "" ||
		retained.FileID == uploaded.FileID || retained.IsDir ||
		retained.Name != uploaded.Name || retained.Size != uploaded.Size {
		return uploaded, nil
	}

	// 分页核对目录内同目录、同名、同大小、同 SHA1 的文件 ID 集合
	children, err := c.ListDir(ctx, domain.QoSP1Transfer, targetCID, path.Dir(uploaded.Path))
	if err != nil {
		return uploaded, nil
	}
	matched := make(map[string]bool)
	for _, ch := range children {
		if !ch.IsDir && ch.Name == uploaded.Name && ch.Size == uploaded.Size && strings.EqualFold(ch.SHA1, fileSHA1) {
			matched[ch.FileID] = true
		}
	}
	if !matched[uploaded.FileID] || !matched[retained.FileID] {
		return uploaded, nil
	}

	current, err := c.GetItemStrict(ctx, uploaded.Path)
	if err != nil || current == nil || current.FileID != retained.FileID || current.IsDir ||
		current.Name != uploaded.Name || current.Size != uploaded.Size {
		return uploaded, nil
	}

	if err := c.Delete(ctx, *uploaded); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrDuplicateCleanup, err)
	}
	return current, nil
}

func (c *Client) getUploadToken(ctx context.Context) (OSSCredentials, error) {
	raw, err := c.doOpenAPIRequest(ctx, domain.QoSP1Transfer, BucketAPI, http.MethodGet, "/open/upload/get_token", nil, nil, "", defaultAcceptedCodes)
	if err != nil {
		return OSSCredentials{}, err
	}
	var parsed struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return OSSCredentials{}, err
	}
	var cred OSSCredentials
	trimmed := strings.TrimSpace(string(parsed.Data))
	if strings.HasPrefix(trimmed, "[") {
		var list []OSSCredentials
		if err := json.Unmarshal(parsed.Data, &list); err != nil {
			return OSSCredentials{}, err
		}
		if len(list) > 0 {
			cred = list[0]
		}
	} else {
		if err := unmarshalObjectOrEmpty(parsed.Data, &cred); err != nil {
			return OSSCredentials{}, err
		}
	}
	if cred.AccessKeyID == "" || cred.AccessKeySecret == "" {
		return OSSCredentials{}, errors.New("cloud115 获取 OSS 上传凭证为空")
	}
	return cred, nil
}

func (c *Client) requestUploadResumeCallback(ctx context.Context, fileSize int64, targetParam, fileSHA1, pickCode string) (uploadCallbackMeta, bool) {
	form := url.Values{}
	form.Set("file_size", strconv.FormatInt(fileSize, 10))
	form.Set("target", targetParam)
	form.Set("fileid", fileSHA1)
	form.Set("pick_code", pickCode)
	raw, err := c.doOpenAPIRequest(ctx, domain.QoSP1Transfer, BucketAPI, http.MethodPost, "/open/upload/resume", nil, form, "", defaultAcceptedCodes)
	if err != nil {
		return uploadCallbackMeta{}, false
	}
	var parsed struct {
		Data json.RawMessage `json:"data"`
	}
	if json.Unmarshal(raw, &parsed) != nil {
		return uploadCallbackMeta{}, false
	}
	var data struct {
		Bucket   string             `json:"bucket"`
		Object   string             `json:"object"`
		Callback uploadCallbackMeta `json:"callback"`
	}
	if unmarshalObjectOrEmpty(parsed.Data, &data) != nil || data.Callback.Callback == "" {
		return uploadCallbackMeta{}, false
	}
	return data.Callback, true
}

func (c *Client) tryRestoreMultipart(
	ctx context.Context,
	rKey string,
	identity FileIdentity,
	fileSHA1 string,
	fileSize int64,
	targetCID string,
	targetName string,
	targetParam string,
	ossCred OSSCredentials,
	expectedPartSz int64,
) (*OSSClient, ResumeState, uploadCallbackMeta, map[int]OSSPart, bool) {
	raw, ok := c.uploadCache.Get(rKey)
	if !ok {
		return nil, ResumeState{}, uploadCallbackMeta{}, nil, false
	}
	var st ResumeState
	if json.Unmarshal(raw, &st) != nil {
		_ = c.uploadCache.Delete(rKey)
		return nil, ResumeState{}, uploadCallbackMeta{}, nil, false
	}
	validMeta := st.Version == resumeStateVersion &&
		st.Identity == identity &&
		st.FileSHA1 == fileSHA1 &&
		st.TargetCID == targetCID &&
		st.TargetName == targetName &&
		st.Bucket != "" && st.Object != "" && st.UploadID != "" && st.PickCode != "" &&
		st.PartSize == expectedPartSz &&
		st.Parts != nil
	if !validMeta {
		_ = c.uploadCache.Delete(rKey)
		return nil, ResumeState{}, uploadCallbackMeta{}, nil, false
	}

	oldClient := NewOSSClient(ossCred, st.Bucket, c.uploadHTTP)
	form := url.Values{}
	form.Set("file_size", strconv.FormatInt(fileSize, 10))
	form.Set("target", targetParam)
	form.Set("fileid", fileSHA1)
	form.Set("pick_code", st.PickCode)

	resumeRaw, err := c.doOpenAPIRequest(ctx, domain.QoSP1Transfer, BucketAPI, http.MethodPost, "/open/upload/resume", nil, form, "", defaultAcceptedCodes)
	if err != nil {
		_ = c.uploadCache.Delete(rKey)
		_ = oldClient.AbortMultipartUpload(ctx, st.Object, st.UploadID)
		return nil, ResumeState{}, uploadCallbackMeta{}, nil, false
	}
	var resumeEnv struct {
		Data struct {
			Bucket   string             `json:"bucket"`
			Object   string             `json:"object"`
			Callback uploadCallbackMeta `json:"callback"`
		} `json:"data"`
	}
	if json.Unmarshal(resumeRaw, &resumeEnv) != nil ||
		(resumeEnv.Data.Bucket != "" && resumeEnv.Data.Bucket != st.Bucket) ||
		(resumeEnv.Data.Object != "" && resumeEnv.Data.Object != st.Object) ||
		resumeEnv.Data.Callback.Callback == "" || resumeEnv.Data.Callback.CallbackVar == "" {
		_ = c.uploadCache.Delete(rKey)
		_ = oldClient.AbortMultipartUpload(ctx, st.Object, st.UploadID)
		return nil, ResumeState{}, uploadCallbackMeta{}, nil, false
	}

	remoteParts, err := oldClient.ListParts(ctx, st.Object, st.UploadID)
	if err != nil {
		_ = c.uploadCache.Delete(rKey)
		_ = oldClient.AbortMultipartUpload(ctx, st.Object, st.UploadID)
		return nil, ResumeState{}, uploadCallbackMeta{}, nil, false
	}

	totalParts := int(math.Ceil(float64(fileSize) / float64(st.PartSize)))
	verified := make(map[int]OSSPart, len(remoteParts))
	for _, rp := range remoteParts {
		if rp.PartNumber < 1 || rp.PartNumber > totalParts {
			_ = c.uploadCache.Delete(rKey)
			_ = oldClient.AbortMultipartUpload(ctx, st.Object, st.UploadID)
			return nil, ResumeState{}, uploadCallbackMeta{}, nil, false
		}
		if _, dup := verified[rp.PartNumber]; dup {
			_ = c.uploadCache.Delete(rKey)
			_ = oldClient.AbortMultipartUpload(ctx, st.Object, st.UploadID)
			return nil, ResumeState{}, uploadCallbackMeta{}, nil, false
		}
		expSize := expectedPartSize(rp.PartNumber, st.PartSize, fileSize)
		if rp.Size != expSize || strings.TrimSpace(rp.ETag) == "" {
			_ = c.uploadCache.Delete(rKey)
			_ = oldClient.AbortMultipartUpload(ctx, st.Object, st.UploadID)
			return nil, ResumeState{}, uploadCallbackMeta{}, nil, false
		}
		rec, exists := st.Parts[strconv.Itoa(rp.PartNumber)]
		if !exists || strings.Trim(rec.ETag, `"`) != strings.Trim(rp.ETag, `"`) || rec.Size != expSize {
			_ = c.uploadCache.Delete(rKey)
			_ = oldClient.AbortMultipartUpload(ctx, st.Object, st.UploadID)
			return nil, ResumeState{}, uploadCallbackMeta{}, nil, false
		}
		verified[rp.PartNumber] = rp
	}
	return oldClient, st, resumeEnv.Data.Callback, verified, true
}
