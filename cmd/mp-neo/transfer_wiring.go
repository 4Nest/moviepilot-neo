package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/chain"
	"github.com/4Nest/moviepilot-neo-go/internal/cloud115"
	"github.com/4Nest/moviepilot-neo-go/internal/config"
	"github.com/4Nest/moviepilot-neo-go/internal/db"
	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/downloader"
	"github.com/4Nest/moviepilot-neo-go/internal/metainfo"
	"github.com/4Nest/moviepilot-neo-go/internal/scheduler"
	"github.com/4Nest/moviepilot-neo-go/internal/strm"
)

// ==================== 1. 本地文件整理执行器 ====================

type localTransferExecutor struct{}

var _ chain.LocalTransferExecutor = (*localTransferExecutor)(nil)

// TransferLocal 实现本地 link（跨设备自动降级 copy）、copy（原子流式覆写）、move（跨设备自动 copy+remove）与 softlink，
// 自动创建父目录，并安全支持高画质洗版覆写目标文件。
func (e *localTransferExecutor) TransferLocal(ctx context.Context, srcPath, destPath string, mode chain.TransferMode) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	src := strings.TrimSpace(srcPath)
	dst := strings.TrimSpace(destPath)
	if src == "" || dst == "" {
		return errors.New("本地整理源路径或目标路径为空")
	}
	srcInfo, err := os.Stat(src)
	if err != nil {
		return fmt.Errorf("源文件不可访问(%s): %w", src, err)
	}
	if srcInfo.IsDir() {
		return e.transferLocalDir(ctx, src, dst, mode, srcInfo)
	}
	if sameLocalFile(src, dst, srcInfo) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return fmt.Errorf("创建目标目录失败: %w", err)
	}

	normMode := strings.ToLower(strings.TrimSpace(string(mode)))
	switch normMode {
	case "link", "hardlink":
		return hardlinkOrFallbackCopy(ctx, src, dst)
	case "move":
		if err := os.Rename(src, dst); err == nil {
			return nil
		}
		// 跨设备或目标不可直接 rename 时降级为原子拷贝再删除源文件
		if err := copyFileAtomic(ctx, src, dst); err != nil {
			return err
		}
		if err := os.Remove(src); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("跨盘移动后删除源文件失败: %w", err)
		}
		return nil
	case "softlink", "symlink":
		return symlinkAtomic(src, dst)
	default:
		// copy 或默认模式：原子流式拷贝（安全支持洗版覆写目标）
		return copyFileAtomic(ctx, src, dst)
	}
}

// transferLocalDir 完整保留原目录结构迁移文件夹（用于 BDMV 原盘整文件夹整理）：
// - 保留全部原有子目录（含空目录）与文件，跳过 .DS_Store / ._* 系统垃圾；
// - link / softlink 在目标创建真实目录树并逐文件链接，确保补齐标准空目录时绝不污染做种源目录；
// - move 在同分区且目标不存在时 O(1) 直接 os.Rename，跨分区自动降级逐文件移动并清理空源目录；
// - 迁移完成后若源或目标属于 BDMV 原盘，自动补齐全部 15 个 Blu-ray 标准子目录。
func (e *localTransferExecutor) transferLocalDir(ctx context.Context, src, dst string, mode chain.TransferMode, srcInfo os.FileInfo) error {
	isBluray := chain.IsLocalBlurayDir(src)
	if sameLocalFile(src, dst, srcInfo) {
		if isBluray {
			return chain.EnsureBlurayStandardDirs(dst)
		}
		return nil
	}
	absSrc, err1 := filepath.Abs(src)
	absDst, err2 := filepath.Abs(dst)
	if err1 == nil && err2 == nil {
		if rel, rerr := filepath.Rel(absSrc, absDst); rerr == nil && rel != "." && !strings.HasPrefix(rel, "..") {
			return fmt.Errorf("拒绝将目录整理到其自身子目录中: src=%s dst=%s", src, dst)
		}
		if rel, rerr := filepath.Rel(absDst, absSrc); rerr == nil && rel != "." && !strings.HasPrefix(rel, "..") {
			return fmt.Errorf("拒绝将目录整理到其父目录覆盖自身: src=%s dst=%s", src, dst)
		}
	}

	normMode := strings.ToLower(strings.TrimSpace(string(mode)))
	if normMode == "move" {
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return fmt.Errorf("创建目标父目录失败: %w", err)
		}
		if _, statErr := os.Stat(dst); os.IsNotExist(statErr) {
			if rerr := os.Rename(src, dst); rerr == nil {
				cleanLocalBlurayJunkFiles(dst)
				if isBluray || chain.IsLocalBlurayDir(dst) {
					return chain.EnsureBlurayStandardDirs(dst)
				}
				return nil
			}
		}
	}

	if err := os.MkdirAll(dst, 0o755); err != nil {
		return fmt.Errorf("创建目标目录失败: %w", err)
	}

	var srcSubDirs []string
	walkErr := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		rel, rerr := filepath.Rel(src, p)
		if rerr != nil {
			return rerr
		}
		if rel == "." {
			return nil
		}
		if chain.IsBlurayJunkFileName(d.Name()) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		targetPath := filepath.Join(dst, rel)
		if d.IsDir() {
			if mkErr := os.MkdirAll(targetPath, 0o755); mkErr != nil {
				return fmt.Errorf("创建子目录失败(%s): %w", rel, mkErr)
			}
			if normMode == "move" {
				srcSubDirs = append(srcSubDirs, p)
			}
			return nil
		}
		if mkErr := os.MkdirAll(filepath.Dir(targetPath), 0o755); mkErr != nil {
			return fmt.Errorf("创建文件父目录失败(%s): %w", rel, mkErr)
		}
		if d.Type()&os.ModeSymlink != 0 {
			linkDest, lerr := os.Readlink(p)
			if lerr != nil {
				return fmt.Errorf("读取源符号链接失败(%s): %w", rel, lerr)
			}
			_ = os.Remove(targetPath)
			if serr := os.Symlink(linkDest, targetPath); serr != nil {
				return fmt.Errorf("重建符号链接失败(%s): %w", rel, serr)
			}
			if normMode == "move" {
				_ = os.Remove(p)
			}
			return nil
		}
		switch normMode {
		case "link", "hardlink":
			return hardlinkOrFallbackCopy(ctx, p, targetPath)
		case "move":
			if rerr := os.Rename(p, targetPath); rerr == nil {
				return nil
			}
			if cerr := copyFileAtomic(ctx, p, targetPath); cerr != nil {
				return cerr
			}
			if rerr := os.Remove(p); rerr != nil && !os.IsNotExist(rerr) {
				return fmt.Errorf("跨盘移动后删除源文件失败(%s): %w", rel, rerr)
			}
			return nil
		case "softlink", "symlink":
			return symlinkAtomic(p, targetPath)
		default:
			return copyFileAtomic(ctx, p, targetPath)
		}
	})
	if walkErr != nil {
		return walkErr
	}

	if normMode == "move" {
		// 由深到浅清理已搬空的源子目录和源根目录
		sort.Slice(srcSubDirs, func(i, j int) bool { return len(srcSubDirs[i]) > len(srcSubDirs[j]) })
		for _, sd := range srcSubDirs {
			_ = os.Remove(sd)
		}
		_ = os.Remove(src)
	}

	if isBluray || chain.IsLocalBlurayDir(dst) {
		if err := chain.EnsureBlurayStandardDirs(dst); err != nil {
			return err
		}
	}
	return nil
}

func cleanLocalBlurayJunkFiles(root string) {
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == root {
			return nil
		}
		if chain.IsBlurayJunkFileName(d.Name()) {
			if d.IsDir() {
				_ = os.RemoveAll(p)
				return filepath.SkipDir
			}
			_ = os.Remove(p)
		}
		return nil
	})
}

func sameLocalFile(src, dst string, srcInfo os.FileInfo) bool {
	absSrc, err1 := filepath.Abs(src)
	absDst, err2 := filepath.Abs(dst)
	if err1 == nil && err2 == nil && absSrc == absDst {
		return true
	}
	if dstInfo, err := os.Stat(dst); err == nil && srcInfo != nil {
		if os.SameFile(srcInfo, dstInfo) {
			return true
		}
	}
	return false
}

func tempSiblingPath(dst string) string {
	var rnd [6]byte
	_, _ = rand.Read(rnd[:])
	return filepath.Join(filepath.Dir(dst), "."+filepath.Base(dst)+".mp-tmp-"+hex.EncodeToString(rnd[:]))
}

func hardlinkOrFallbackCopy(ctx context.Context, src, dst string) error {
	tmp := tempSiblingPath(dst)
	if err := os.Link(src, tmp); err == nil {
		if rerr := os.Rename(tmp, dst); rerr == nil {
			return nil
		}
		_ = os.Remove(tmp)
	}
	// 跨分区 EXDEV 或底层文件系统不支持硬链时自动降级安全流式拷贝
	return copyFileAtomic(ctx, src, dst)
}

func symlinkAtomic(src, dst string) error {
	absSrc, err := filepath.Abs(src)
	if err != nil {
		absSrc = src
	}
	tmp := tempSiblingPath(dst)
	if err := os.Symlink(absSrc, tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func copyFileAtomic(ctx context.Context, src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("打开源文件失败: %w", err)
	}
	defer in.Close()

	tmp := tempSiblingPath(dst)
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("创建目标临时文件失败: %w", err)
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmp)
		}
	}()

	buf := make([]byte, 1024*1024)
	for {
		if err := ctx.Err(); err != nil {
			_ = out.Close()
			return err
		}
		n, rerr := in.Read(buf)
		if n > 0 {
			if _, werr := out.Write(buf[:n]); werr != nil {
				_ = out.Close()
				return fmt.Errorf("写入目标文件失败: %w", werr)
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			_ = out.Close()
			return fmt.Errorf("读取源文件失败: %w", rerr)
		}
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		return fmt.Errorf("原子替换目标文件失败: %w", err)
	}
	cleanup = false
	return nil
}

// ==================== 2. 本地 MediaInfo 探测器适配器 ====================

type localProberAdapter struct {
	prober *metainfo.LocalProber
}

var _ chain.LocalMediaProber = (*localProberAdapter)(nil)

func (p *localProberAdapter) ProbeLocal(ctx context.Context, localPath string) (*domain.StrmMediaInfo, error) {
	if p == nil || p.prober == nil {
		return nil, errors.New("LocalProber 未初始化")
	}
	target := strings.TrimSpace(localPath)
	if st, err := os.Stat(target); err == nil && st.IsDir() {
		mainStream := chain.FindBlurayMainStreamFile(target)
		if mainStream == "" {
			return nil, errors.New("BDMV 目录内未找到可探测的主正片流文件")
		}
		target = mainStream
	}
	return p.prober.ProbeFile(ctx, target)
}

// ==================== 3. STRM 原子写入器适配器 ====================

type strmWriterAdapter struct {
	writer *strm.Writer
}

var (
	_ chain.StrmWriter      = (*strmWriterAdapter)(nil)
	_ chain.StrmForceWriter = (*strmWriterAdapter)(nil)
	_ chain.StrmDeleter     = (*strmWriterAdapter)(nil)
)

func (w *strmWriterAdapter) WriteAtomicStrm(ctx context.Context, targetStrmPath string, rec *domain.StrmRecord) error {
	return w.WriteAtomicStrmForce(ctx, targetStrmPath, rec, false)
}

func (w *strmWriterAdapter) WriteAtomicStrmForce(ctx context.Context, targetStrmPath string, rec *domain.StrmRecord, forceOverwrite bool) error {
	if w == nil || w.writer == nil {
		return errors.New("strm.Writer 未初始化")
	}
	if rec == nil {
		return errors.New("StrmRecord 不能为空")
	}
	rel, err := domain.NewMediaRelPath(rec.MediaRelPath)
	if err != nil {
		return err
	}
	_, err = w.writer.WriteAtomic(ctx, strm.WriteInput{
		MediaRelPath:     rel,
		TargetStrmPath:   strings.TrimSpace(targetStrmPath),
		StorageSlug:      rec.StorageSlug,
		RemoteFileID:     rec.RemoteFileID,
		PickCode:         rec.PickCode,
		ShareCode:        rec.ShareCode,
		ShareReceiveCode: rec.ShareReceiveCode,
		CloudPath:        rec.CloudPath,
		FileSize:         rec.FileSize,
		SHA1:             rec.SHA1,
		Source:           rec.Source,
		TransferID:       rec.TransferID,
		CloudUploaded:    rec.CloudUploaded,
		ForceOverwrite:   forceOverwrite,
	})
	return err
}

func (w *strmWriterAdapter) SafeDeleteStrm(ctx context.Context, strmPath string) error {
	if w == nil || w.writer == nil {
		return errors.New("strm.Writer 未初始化")
	}
	return w.writer.SafeDeleteStrm(ctx, strmPath)
}

// ==================== 4. 115 云端整理执行器适配器 ====================

type cloudExecAdapter struct {
	client *cloud115.Client
}

var (
	_ chain.CloudProgressTransferExecutor = (*cloudExecAdapter)(nil)
	_ chain.CloudFolderEnsurer            = (*cloudExecAdapter)(nil)
)

func (a *cloudExecAdapter) EnsureCloudFolder(ctx context.Context, _ string, cloudDir string) error {
	if a == nil || a.client == nil {
		return errors.New("cloud115.Client 未初始化")
	}
	if err := domain.AssertNotHTTPURL(cloudDir); err != nil {
		return err
	}
	norm := path.Clean("/" + strings.TrimLeft(strings.TrimSpace(cloudDir), "/"))
	_, err := a.client.EnsureFolder(ctx, norm)
	return err
}

func (a *cloudExecAdapter) UploadToCloud(ctx context.Context, storageSlug, localPath, targetCloudPath string) (*chain.CloudUploadResult, error) {
	return a.UploadToCloudWithOptions(ctx, storageSlug, localPath, targetCloudPath, chain.CloudUploadOptions{})
}

func (a *cloudExecAdapter) UploadToCloudWithOptions(ctx context.Context, _ string, localPath, targetCloudPath string, opts chain.CloudUploadOptions) (*chain.CloudUploadResult, error) {
	if a == nil || a.client == nil {
		return nil, errors.New("cloud115.Client 未初始化")
	}
	if err := domain.AssertNotHTTPURL(targetCloudPath); err != nil {
		return nil, err
	}
	norm := path.Clean("/" + strings.TrimLeft(strings.TrimSpace(targetCloudPath), "/"))
	cloudDir := path.Dir(norm)
	baseName := path.Base(norm)
	dirItem, err := a.client.EnsureFolder(ctx, cloudDir)
	if err != nil {
		return nil, err
	}
	var cb func(cloud115.UploadProgress)
	if opts.OnProgress != nil {
		cb = func(ev cloud115.UploadProgress) {
			opts.OnProgress(chain.UploadProgressSnapshot{
				Stage:            ev.Stage,
				UploadedBytes:    ev.UploadedBytes,
				TotalBytes:       ev.TotalBytes,
				Percent:          ev.Percent,
				SpeedBytesPerSec: ev.SpeedBytesPerSec,
				ETASeconds:       ev.ETASeconds,
				PartNumber:       ev.PartNumber,
				TotalParts:       ev.TotalParts,
			})
		}
	}
	res, err := a.client.UploadWithOptions(ctx, *dirItem, localPath, baseName, cloud115.UploadOptions{
		RapidOnly:       opts.RapidOnly,
		OnProgressEvent: cb,
	})
	if err != nil {
		return nil, err
	}
	if res.NeedUpload {
		return &chain.CloudUploadResult{
			CloudPath:  norm,
			FileSize:   res.FileSize,
			SHA1:       res.FileSHA1,
			Rapid:      false,
			NeedUpload: true,
		}, nil
	}
	item := res.Item
	if item == nil {
		return nil, errors.New("cloud115 上传未返回文件元数据")
	}
	finalPath := strings.TrimSpace(item.Path)
	if finalPath == "" {
		finalPath = norm
	}
	return &chain.CloudUploadResult{
		RemoteFileID: item.FileID,
		PickCode:     item.PickCode,
		CloudPath:    finalPath,
		FileSize:     item.Size,
		SHA1:         item.SHA1,
		Rapid:        res.Rapid,
	}, nil
}

func (a *cloudExecAdapter) RenameCloudFile(ctx context.Context, _ string, remoteFileID, newFileName string) error {
	if a == nil || a.client == nil {
		return errors.New("cloud115.Client 未初始化")
	}
	return a.client.Rename(ctx, remoteFileID, newFileName)
}

func (a *cloudExecAdapter) MoveCloudFile(ctx context.Context, _ string, remoteFileID, targetCloudDir string) (*chain.CloudUploadResult, error) {
	if a == nil || a.client == nil {
		return nil, errors.New("cloud115.Client 未初始化")
	}
	if err := domain.AssertNotHTTPURL(targetCloudDir); err != nil {
		return nil, err
	}
	normDir := path.Clean("/" + strings.TrimLeft(strings.TrimSpace(targetCloudDir), "/"))
	dirItem, err := a.client.EnsureFolder(ctx, normDir)
	if err != nil {
		return nil, err
	}
	if err := a.client.Move(ctx, []string{remoteFileID}, dirItem.FileID); err != nil {
		return nil, err
	}
	res := &chain.CloudUploadResult{
		RemoteFileID: remoteFileID,
	}
	if info, ierr := a.client.GetInfoByID(ctx, domain.QoSP1Transfer, remoteFileID); ierr == nil && info != nil {
		res.PickCode = info.PickCode
		res.SHA1 = info.SHA1
		if strings.TrimSpace(info.FileName) != "" {
			res.CloudPath = path.Join(normDir, strings.TrimSpace(info.FileName))
		}
	}
	return res, nil
}

func (a *cloudExecAdapter) StatCloudPath(ctx context.Context, _ string, cloudPath string) (*chain.CloudFileStat, error) {
	if a == nil || a.client == nil {
		return nil, errors.New("cloud115.Client 未初始化")
	}
	if err := domain.AssertNotHTTPURL(cloudPath); err != nil {
		return nil, err
	}
	norm := path.Clean("/" + strings.TrimLeft(strings.TrimSpace(cloudPath), "/"))
	item, err := a.client.GetItemStrict(ctx, norm)
	if err != nil || item == nil {
		return nil, err
	}
	stat := &chain.CloudFileStat{
		RemoteFileID: item.FileID,
		Size:         item.Size,
		ModifyTime:   item.ModifyTime,
		IsDir:        item.IsDir,
	}
	if item.IsDir && item.FileID != "" {
		stat.Size, stat.ModifyTime = a.calcCloudDirStat(ctx, item.FileID, norm, item.ModifyTime)
	}
	return stat, nil
}

func (a *cloudExecAdapter) calcCloudDirStat(ctx context.Context, dirID, dirPath string, fallbackMod int64) (int64, int64) {
	var totalSize int64
	latestMod := fallbackMod
	type dirNode struct {
		cid  string
		path string
	}
	queue := []dirNode{{cid: dirID, path: dirPath}}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		children, err := a.client.ListDir(ctx, domain.QoSP1Transfer, cur.cid, cur.path)
		if err != nil {
			continue
		}
		for _, ch := range children {
			if ch.ModifyTime > latestMod {
				latestMod = ch.ModifyTime
			}
			if ch.IsDir && ch.FileID != "" {
				queue = append(queue, dirNode{cid: ch.FileID, path: ch.Path})
			} else {
				totalSize += ch.Size
			}
		}
	}
	return totalSize, latestMod
}

func (a *cloudExecAdapter) DeleteCloudFile(ctx context.Context, _ string, remoteFileID, cloudPath string, isDir bool) error {
	if a == nil || a.client == nil {
		return errors.New("cloud115.Client 未初始化")
	}
	fid := strings.TrimSpace(remoteFileID)
	if fid == "" && strings.TrimSpace(cloudPath) != "" {
		if item, err := a.client.GetItemStrict(ctx, cloudPath); err == nil && item != nil {
			fid = item.FileID
			isDir = item.IsDir
		}
	}
	if fid == "" {
		return nil
	}
	return a.client.Delete(ctx, cloud115.FileItem{
		Storage: "u115",
		FileID:  fid,
		Path:    cloudPath,
		IsDir:   isDir,
	})
}

var _ chain.CloudOverwriteHelper = (*cloudExecAdapter)(nil)

// ==================== 5. Directories 动态配置解析 ====================

type resolvedDirectoryPolicy struct {
	DestStorage    string
	DestRoot       string
	Mode           chain.TransferMode
	OverwriteMode  string
	UseTypeFolder  bool
	UseCatFolder   bool
	HasFolderFlags bool
}

func parseDirectoryEntryPolicy(entry map[string]any, fallbackRoot string) resolvedDirectoryPolicy {
	destStorage := strings.ToLower(strings.TrimSpace(firstMapString(entry, "library_storage", "dir_dest_storage")))
	if destStorage == "" {
		destStorage = "local"
	} else if destStorage == "115" {
		destStorage = "u115"
	}
	destRoot := strings.TrimSpace(firstMapString(entry, "library_path", "dir_dest_path"))
	if destRoot == "" && destStorage == "local" {
		destRoot = fallbackRoot
	}
	transferType := strings.ToLower(strings.TrimSpace(firstMapString(entry, "transfer_type", "dir_transfer_type")))
	overwriteMode := strings.ToLower(strings.TrimSpace(firstMapString(entry, "overwrite_mode")))

	var mode chain.TransferMode
	if destStorage == "u115" {
		mode = chain.TransferModeLocalUpload115
	} else {
		switch transferType {
		case "copy":
			mode = chain.TransferModeLocalCopy
		case "move":
			mode = chain.TransferModeLocalMove
		case "softlink", "symlink":
			mode = chain.TransferModeLocalSoftlink
		default:
			mode = chain.TransferModeLocalLink
		}
	}

	useType := false
	useCat := true
	hasFlags := false
	if v, exists := entry["library_type_folder"]; exists {
		if b, isB := v.(bool); isB {
			useType = b
			hasFlags = true
		}
	}
	if v, exists := entry["library_category_folder"]; exists {
		if b, isB := v.(bool); isB {
			useCat = b
			hasFlags = true
		}
	}
	return resolvedDirectoryPolicy{
		DestStorage:    destStorage,
		DestRoot:       destRoot,
		Mode:           mode,
		OverwriteMode:  overwriteMode,
		UseTypeFolder:  useType,
		UseCatFolder:   useCat,
		HasFolderFlags: hasFlags,
	}
}

func toIntDirectoryPriority(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case int64:
		return int(x)
	case float64:
		return int(x)
	case string:
		n, _ := strconv.Atoi(strings.TrimSpace(x))
		return n
	}
	return 0
}

// resolveDirectoryRuleForSource 根据下载源路径按最长 download_path 前缀优先匹配 Directories 规则（精确子目录优先于父目录）。
func resolveDirectoryRuleForSource(ctx context.Context, database *db.DB, srcPath, fallbackLocalRoot string) resolvedDirectoryPolicy {
	return resolveDirectoryRuleForMediaSource(ctx, database, srcPath, "", "", fallbackLocalRoot)
}

func directoryRuleMatchesMedia(m map[string]any, mediaType domain.MediaType, mediaCategory string) (ok bool, specScore int) {
	ruleType := strings.TrimSpace(firstMapString(m, "media_type"))
	ruleCat := strings.TrimSpace(firstMapString(m, "media_category"))
	mt := strings.TrimSpace(string(mediaType))
	mc := strings.TrimSpace(mediaCategory)

	if ruleType != "" {
		if mt != "" && !strings.EqualFold(ruleType, mt) {
			return false, 0
		}
		if mt != "" {
			specScore += 2
		}
	}
	if ruleCat != "" {
		if mc != "" && !strings.EqualFold(ruleCat, mc) {
			return false, 0
		}
		if mc != "" {
			specScore += 4
		}
	}
	return true, specScore
}

// resolveDirectoryRuleForMediaSource 综合 download_path 最长前缀与 media_type / media_category 精确匹配 Directories 规则。
// 当多条规则共享同一 download_path（如日番/国漫/欧美漫共用 /media/Raw/Anime，或 BT-Anime/BT-Movie 共用 /Seed/BT）时，
// 优先命中媒体类型与二级分类匹配的规则，杜绝全落入 priority=0 第一条目录。
func resolveDirectoryRuleForMediaSource(ctx context.Context, database *db.DB, srcPath string, mediaType domain.MediaType, mediaCategory, fallbackLocalRoot string) resolvedDirectoryPolicy {
	defaultMode, defaultStorage, defaultOverwrite := resolveTransferPolicyForDest(ctx, database, fallbackLocalRoot)
	useType, useCat := resolveDirFolderFlagsFromDB(ctx, database)
	fallback := resolvedDirectoryPolicy{
		DestStorage:    defaultStorage,
		DestRoot:       fallbackLocalRoot,
		Mode:           defaultMode,
		OverwriteMode:  defaultOverwrite,
		UseTypeFolder:  useType,
		UseCatFolder:   useCat,
		HasFolderFlags: true,
	}
	if database == nil {
		return fallback
	}
	raw, ok, err := database.GetConfig(ctx, "Directories")
	if err != nil || !ok || raw == nil {
		return fallback
	}
	arr, ok := raw.([]any)
	if !ok {
		return fallback
	}
	cleanSrc := filepath.Clean(strings.TrimSpace(srcPath))
	if cleanSrc == "" || cleanSrc == "." {
		return fallback
	}

	var (
		bestEntry map[string]any
		bestLen   = -1
		bestSpec  = -1
		bestPrio  = 0

		mediaFallbackEntry map[string]any
		mediaFallbackSpec  = -1
		mediaFallbackPrio  = 0
	)
	for _, item := range arr {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if en, exists := m["enabled"]; exists {
			if b, isB := en.(bool); isB && !b {
				continue
			}
		}
		monType := strings.ToLower(strings.TrimSpace(firstMapString(m, "monitor_type")))
		if monType != "" && monType != "downloader" && monType != "all" {
			continue
		}
		mediaOK, spec := directoryRuleMatchesMedia(m, mediaType, mediaCategory)
		if !mediaOK {
			continue
		}
		prio := toIntDirectoryPriority(m["priority"])
		if spec > 0 {
			if mediaFallbackEntry == nil || spec > mediaFallbackSpec || (spec == mediaFallbackSpec && prio < mediaFallbackPrio) {
				mediaFallbackEntry = m
				mediaFallbackSpec = spec
				mediaFallbackPrio = prio
			}
		}

		dlRaw := strings.TrimSpace(firstMapString(m, "download_path", "dir_src_path"))
		if dlRaw == "" {
			continue
		}
		cleanDL := filepath.Clean(dlRaw)
		if cleanDL == "" || cleanDL == "." {
			continue
		}
		matched := cleanSrc == cleanDL || (cleanDL == "/" && strings.HasPrefix(cleanSrc, "/")) || strings.HasPrefix(cleanSrc, cleanDL+string(filepath.Separator))
		if !matched {
			continue
		}
		if len(cleanDL) > bestLen ||
			(len(cleanDL) == bestLen && spec > bestSpec) ||
			(len(cleanDL) == bestLen && spec == bestSpec && prio < bestPrio) {
			bestEntry = m
			bestLen = len(cleanDL)
			bestSpec = spec
			bestPrio = prio
		}
	}
	if bestEntry == nil {
		bestEntry = mediaFallbackEntry
	}
	if bestEntry == nil {
		return fallback
	}
	pol := parseDirectoryEntryPolicy(bestEntry, fallbackLocalRoot)
	if !pol.HasFolderFlags {
		pol.UseTypeFolder = useType
		pol.UseCatFolder = useCat
		pol.HasFolderFlags = true
	}
	return pol
}

// resolveDownloadDirForMedia 按媒体类型与二级分类从 Directories 中解析最匹配的 download_path（供订阅/搜索未指定 save_path 时回填）。
func resolveDownloadDirForMedia(ctx context.Context, database *db.DB, mediaType domain.MediaType, mediaCategory string) string {
	if database == nil {
		return ""
	}
	raw, ok, err := database.GetConfig(ctx, "Directories")
	if err != nil || !ok || raw == nil {
		return ""
	}
	arr, ok := raw.([]any)
	if !ok {
		return ""
	}
	var (
		bestPath string
		bestSpec = -1
		bestPrio = 0
	)
	for _, item := range arr {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if en, exists := m["enabled"]; exists {
			if b, isB := en.(bool); isB && !b {
				continue
			}
		}
		monType := strings.ToLower(strings.TrimSpace(firstMapString(m, "monitor_type")))
		if monType == "manual" {
			continue
		}
		dlPath := strings.TrimSpace(firstMapString(m, "download_path", "dir_src_path"))
		if dlPath == "" {
			continue
		}
		mediaOK, spec := directoryRuleMatchesMedia(m, mediaType, mediaCategory)
		if !mediaOK {
			continue
		}
		prio := toIntDirectoryPriority(m["priority"])
		if bestPath == "" || spec > bestSpec || (spec == bestSpec && prio < bestPrio) {
			bestPath = dlPath
			bestSpec = spec
			bestPrio = prio
		}
	}
	return bestPath
}

// resolveLocalLibraryRoot 动态读取 systemconfig("Directories") 解析默认本地媒体库 LocalRoot，
// 优先采用 library_path（首选本地存储条目），无配置回退 fallbackRoot（如 <CONFIG_DIR>/media）。
func resolveLocalLibraryRoot(ctx context.Context, database *db.DB, fallbackRoot string) string {
	if database != nil {
		if raw, ok, err := database.GetConfig(ctx, "Directories"); err == nil && ok && raw != nil {
			if p := extractLibraryPathFromDirectories(raw); p != "" {
				return p
			}
		}
	}
	return fallbackRoot
}

func extractLibraryPathFromDirectories(raw any) string {
	switch v := raw.(type) {
	case []any:
		var firstAny string
		for _, item := range v {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			lp := strings.TrimSpace(firstMapString(m, "library_path", "dir_dest_path"))
			if lp == "" {
				continue
			}
			if firstAny == "" {
				firstAny = lp
			}
			storage := strings.ToLower(strings.TrimSpace(firstMapString(m, "library_storage", "dir_dest_storage")))
			if storage == "" || storage == "local" {
				return lp
			}
		}
		return firstAny
	case map[string]any:
		return strings.TrimSpace(firstMapString(v, "library_path", "dir_dest_path"))
	}
	return ""
}

func resolveDefaultTransferPolicy(ctx context.Context, database *db.DB) (chain.TransferMode, string) {
	mode, destStorage, _ := resolveTransferPolicyForDest(ctx, database, "")
	return mode, destStorage
}

func resolveTransferPolicyForDest(ctx context.Context, database *db.DB, destRoot string) (chain.TransferMode, string, string) {
	if database == nil {
		return chain.TransferModeLocalLink, "local", ""
	}
	raw, ok, err := database.GetConfig(ctx, "Directories")
	if err != nil || !ok || raw == nil {
		return chain.TransferModeLocalLink, "local", ""
	}
	var entry map[string]any
	normDest := strings.TrimRight(strings.TrimSpace(destRoot), "/")
	switch v := raw.(type) {
	case []any:
		var first map[string]any
		for _, item := range v {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if first == nil {
				first = m
			}
			lp := strings.TrimRight(strings.TrimSpace(firstMapString(m, "library_path", "dir_dest_path")), "/")
			if normDest != "" && lp == normDest {
				entry = m
				break
			}
		}
		if entry == nil {
			entry = first
		}
	case map[string]any:
		entry = v
	}
	if entry == nil {
		return chain.TransferModeLocalLink, "local", ""
	}
	destStorage := strings.ToLower(strings.TrimSpace(firstMapString(entry, "library_storage", "dir_dest_storage")))
	transferType := strings.ToLower(strings.TrimSpace(firstMapString(entry, "transfer_type", "dir_transfer_type")))
	overwriteMode := strings.ToLower(strings.TrimSpace(firstMapString(entry, "overwrite_mode")))
	if destStorage == "u115" || destStorage == "115" {
		return chain.TransferModeLocalUpload115, "u115", overwriteMode
	}
	switch transferType {
	case "copy":
		return chain.TransferModeLocalCopy, "local", overwriteMode
	case "move":
		return chain.TransferModeLocalMove, "local", overwriteMode
	case "link", "hardlink":
		return chain.TransferModeLocalLink, "local", overwriteMode
	default:
		return chain.TransferModeLocalLink, "local", overwriteMode
	}
}

// ==================== 6. JobTransfer 下载自动整理闭环 ====================

type transferJobDeps struct {
	DB               *db.DB
	Config           *config.Manager
	Downloader       *downloader.MultiManager
	MediaChain       *chain.MediaChain
	Recognizer       domain.MediaRecognizer
	CategoryMatcher  *metainfo.CategoryMatcher
	TransferChain    *chain.TransferChain
	SubscribeChain   *chain.SubscribeChain
	SubscribeRepo    *chain.DBSubscribeRepository
	EventBus         interface{ WaitIdle(context.Context) error }
	DefaultMediaRoot string
	Logger           interface {
		DebugContext(context.Context, string, ...any)
		InfoContext(context.Context, string, ...any)
		WarnContext(context.Context, string, ...any)
	}
}

// runTransferJob 执行完整的 JobTransfer 下载自动整理闭环：
// 1. 清理 6h 死种并记入 downloadfailure；
// 2. 扫描各下载器已完成待整理种子，按 transferhistory.download_hash 查重跳过已整理种子；
// 3. MapToLocal 定位单文件或文件夹内全部视频文件；
// 4. MediaChain.Recognize + CategoryMatcher 二级分类 + RenderRenamePath 算出规范 MediaRelPath；
// 5. 从 ActiveLeasesSnapshot 按 download_hash 反查订阅上下文（未命中则按识别出的 TMDBID/Season/Episodes 回填）；
// 6. 调用 TransferChain.Execute 真实执行整理、探头落库、写历史并广播 EventTransferComplete 触发订阅回消。
func runTransferJob(ctx context.Context, deps transferJobDeps, report scheduler.ProgressReporter) error {
	// Step 1: 清理 6h 停滞死种并拉黑至 downloadfailure
	reapedCount := 0
	if deps.SubscribeChain != nil {
		if reaped, err := deps.SubscribeChain.ReapStalledDownloads(ctx); err != nil && deps.Logger != nil {
			deps.Logger.WarnContext(ctx, "自动整理巡检清理死种告警", "error", err.Error())
		} else if len(reaped) > 0 {
			reapedCount = len(reaped)
			if deps.Logger != nil {
				deps.Logger.InfoContext(ctx, fmt.Sprintf("自动整理巡检已清理 %d 个停滞死种", reapedCount), "count", reapedCount)
			}
		}
	}

	if deps.Downloader == nil || deps.TransferChain == nil {
		scheduler.SetJobOutcome(ctx, scheduler.JobOutcome{
			Changed: reapedCount > 0,
			Summary: "未配置可用下载器，跳过自动整理",
			Metrics: map[string]any{"reaped": reapedCount, "count": 0},
		})
		if report != nil {
			report(100, "下载文件整理巡检完成", nil)
		}
		return nil
	}

	// 动态刷新本地媒体库根目录、默认整理策略与下载器标签过滤策略（确保修改 Directories / TORRENT_TAG / TransferExcludeTags 后零重启生效）
	localRoot := deps.DefaultMediaRoot
	if deps.DB != nil {
		loadDownloaderTagPoliciesFromDB(ctx, deps.DB, deps.Config, deps.Downloader, deps.Logger)
		curProj := deps.TransferChain.Projector()
		localRoot = resolveLocalLibraryRoot(ctx, deps.DB, deps.DefaultMediaRoot)
		if localRoot != "" && localRoot != curProj.LocalRoot {
			curProj.LocalRoot = localRoot
			deps.TransferChain.SetProjector(curProj)
		}
	}

	// 快照当前活跃在途租约，按 download_hash 建索引供精准反查 SubscribeID / Season / Episodes / VersionID
	leasesByHash := make(map[string][]chain.InFlightEpisodeLease)
	if deps.SubscribeChain != nil {
		for _, l := range deps.SubscribeChain.ActiveLeasesSnapshot() {
			h := strings.ToLower(strings.TrimSpace(l.DownloadHash))
			if h != "" {
				leasesByHash[h] = append(leasesByHash[h], l)
			}
		}
	}

	type pendingTorrent struct {
		dlName string
		tor    downloader.TorrentItem
	}
	var queue []pendingTorrent
	for _, dlName := range deps.Downloader.ListNames() {
		items, err := deps.Downloader.ListTransferableTorrents(ctx, dlName)
		if err != nil {
			if deps.Logger != nil {
				deps.Logger.WarnContext(ctx, "扫描下载器待整理种子失败", "downloader", dlName, "error", err.Error())
			}
			continue
		}
		for _, tor := range items {
			queue = append(queue, pendingTorrent{dlName: dlName, tor: tor})
		}
	}

	if len(queue) > 0 && deps.Logger != nil {
		deps.Logger.DebugContext(ctx, fmt.Sprintf("自动整理巡检扫描到 %d 个待整理种子", len(queue)),
			"pending_torrents", len(queue),
			"required_tags", deps.Downloader.RequiredTags(),
			"global_exclude_tags", deps.Downloader.GlobalExcludeTags(),
		)
	}

	var (
		transferredFilesAtomic atomic.Int64
		queuedFilesAtomic      atomic.Int64
		failedFilesAtomic      atomic.Int64
		completedTorrents      atomic.Int64
	)
	// 批量预加载全部待整理种子的 transferhistory 查重状态与 downloadhistory 映射（2N 次全表扫 -> 2 次批量索引查）
	var (
		batchTransferStates map[string]db.TransferHashState
		batchDownloadHist   map[string]db.DownloadHistoryRow
	)
	if len(queue) > 0 && deps.DB != nil {
		allHashes := make([]string, 0, len(queue))
		for _, it := range queue {
			if h := strings.ToLower(strings.TrimSpace(it.tor.Hash)); h != "" {
				allHashes = append(allHashes, h)
			}
		}
		if len(allHashes) > 0 {
			if stMap, err := deps.DB.BatchGetTransferHashStates(ctx, allHashes); err == nil {
				batchTransferStates = stMap
			}
			if hm, err := deps.DB.GetDownloadHistoryByHashes(ctx, allHashes); err == nil {
				batchDownloadHist = hm
			}
		}
	}
	// 跨种子内存正缓存：同批次相同 (type, tmdbid) 复用已刮削完整的 MediaInfo（绝不缓存 nil 失败结果）
	var boundMediaMu sync.RWMutex
	boundMediaCache := make(map[string]*domain.MediaInfo)
	transferThreads := resolveTransferThreads(ctx, deps.Config)

	processTorrent := func(item pendingTorrent) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		torHash := strings.ToLower(strings.TrimSpace(item.tor.Hash))

		// 若该种子当前仍有文件在 115 延迟秒传或后台分片上传队列中，跳过防定时巡检重复入队
		if torHash != "" && deps.TransferChain.HasActiveDownloadHash(torHash) {
			return nil
		}

		// Step 3: 按 download_hash 查重跳过已成功或已处理失败的种子（防已整理或已失败种子每 5 分钟死循环自动重试；仅上下文取消允许重新整理）
		// 若历史上已整理成功，同时给下载器种子补打「已整理」标签、释放残余在途租约并同步回填订阅已完成集，彻底阻断状态脱节死循环。
		if torHash != "" && deps.DB != nil {
			var handled, succeeded bool
			if batchTransferStates != nil {
				st := batchTransferStates[torHash]
				handled = st.Handled
				succeeded = st.Succeeded
			} else {
				handled, _ = deps.DB.HasHandledTransferByHash(ctx, torHash)
				if handled {
					succeeded, _ = deps.DB.HasSuccessfulTransferByHash(ctx, torHash)
				}
			}
			if handled {
				if succeeded {
					if drv, derr := deps.Downloader.Get(item.dlName); derr == nil && drv != nil {
						_ = drv.SetTorrentTags(ctx, []string{torHash}, []string{"已整理"}, true)
					}
					if deps.SubscribeChain != nil {
						if matched := leasesByHash[torHash]; len(matched) > 0 {
							type subVerKey struct {
								subID     int64
								season    int
								versionID string
							}
							grouped := make(map[subVerKey][]int)
							for _, ml := range matched {
								k := subVerKey{subID: ml.Key.SubscribeID, season: ml.Key.Season, versionID: ml.Key.VersionID}
								if ml.Key.Episode > 0 {
									grouped[k] = append(grouped[k], ml.Key.Episode)
								}
							}
							for k, eps := range grouped {
								_ = deps.SubscribeChain.HandleIngestEvent(ctx, chain.TransferCompleteEventPayload{
									SubscribeID: k.subID,
									Season:      k.season,
									Episodes:    eps,
									VersionID:   k.versionID,
								})
							}
						}
						deps.SubscribeChain.ReleaseLeasesByHash(torHash)
					}
					if deps.Logger != nil {
						deps.Logger.InfoContext(ctx, "种子已存在成功整理历史，已补打「已整理」标签并跳过重复整理",
							"downloader", item.dlName,
							"hash", torHash,
							"name", item.tor.Name,
						)
					}
				} else if deps.SubscribeChain != nil {
					deps.SubscribeChain.ReleaseLeasesByHash(torHash)
				}
				return nil
			}
		}

		// 若 downloadhistory 存在该种子的历史记录，先读取副标题与已绑定的 TMDBID/类型/SubscribeID，协助 BDMV/DVD 多集与多碟精确识别
		var dlHistRow *db.DownloadHistoryRow
		if torHash != "" && deps.DB != nil {
			if batchDownloadHist != nil {
				if row, ok := batchDownloadHist[torHash]; ok {
					rCopy := row
					dlHistRow = &rCopy
				}
			} else if hm, herr := deps.DB.GetDownloadHistoryByHashes(ctx, []string{torHash}); herr == nil {
				if row, ok := hm[torHash]; ok {
					rCopy := row
					dlHistRow = &rCopy
				}
			}
		}

		matchedLeases := leasesByHash[torHash]
		var leaseSub *chain.SubscribeRecord
		if deps.SubscribeRepo != nil {
			var targetSubID int64
			if dlHistRow != nil && dlHistRow.SubscribeID != nil && *dlHistRow.SubscribeID > 0 {
				targetSubID = *dlHistRow.SubscribeID
			} else if len(matchedLeases) > 0 {
				targetSubID = matchedLeases[0].Key.SubscribeID
			}
			if targetSubID > 0 {
				leaseSub, _ = deps.SubscribeRepo.GetSubscribe(ctx, targetSubID)
			}
		}

		// 计算种子级绑定 TMDBID（优先订阅记录，次选下载历史）与媒体类型
		var (
			boundTMDBID int
			boundType   domain.MediaType
		)
		if leaseSub != nil && leaseSub.TMDBID > 0 {
			boundTMDBID = leaseSub.TMDBID
			boundType = leaseSub.Type
		} else if dlHistRow != nil && dlHistRow.TMDBID > 0 {
			boundTMDBID = dlHistRow.TMDBID
			boundType = domain.NormalizeMediaType(dlHistRow.Type)
		}
		if boundType == "" || boundType == domain.MediaTypeUnknown {
			if leaseSub != nil && leaseSub.Type != "" && leaseSub.Type != domain.MediaTypeUnknown {
				boundType = leaseSub.Type
			} else if dlHistRow != nil {
				boundType = domain.NormalizeMediaType(dlHistRow.Type)
			}
		}

		// Step 4: 通过 MapToLocal 定位本地文件或目录，提取全部合法视频文件（含 .iso 光盘镜像、剧集多集 BDMV，过滤菜单/NCOP/NCED/Sample 噪音）
		rawPath := strings.TrimSpace(item.tor.ContentPath)
		if rawPath == "" {
			rawPath = filepath.Join(strings.TrimSpace(item.tor.SavePath), strings.TrimSpace(item.tor.Name))
		}
		localTarget := deps.Downloader.MapToLocal(item.dlName, rawPath)
		videoFiles := chain.CollectLocalVideoFilesForMedia(localTarget, boundType)
		if len(videoFiles) == 0 {
			if torHash != "" && deps.DB != nil && ctx.Err() == nil {
				_, _ = chain.NewDBTransferHistoryStore(deps.DB).InsertTransferHistory(ctx, &chain.TransferHistoryRecord{
					Src:          localTarget,
					SrcStorage:   "local",
					DestStorage:  "local",
					Mode:         "organize",
					DownloadHash: torHash,
					Status:       false,
					ErrMsg:       "下载目录未发现可整理视频文件",
					Date:         time.Now().Format("2006-01-02 15:04:05"),
				})
			}
			// 完成队列中若无任何合法视频文件且持有活跃在途租约，严禁静默锁死，立即记录失败并释放租约换源
			if len(matchedLeases) > 0 && deps.SubscribeChain != nil {
				seenSub := make(map[int64]bool)
				for _, ml := range matchedLeases {
					if seenSub[ml.Key.SubscribeID] {
						continue
					}
					seenSub[ml.Key.SubscribeID] = true
					_ = deps.SubscribeChain.HandleTransferFailed(ctx, chain.TransferFailedEventPayload{
						SubscribeID:  ml.Key.SubscribeID,
						Title:        item.tor.Name,
						Season:       ml.Key.Season,
						VersionID:    ml.Key.VersionID,
						DownloadHash: torHash,
						SrcPath:      localTarget,
						Reason:       "下载目录未发现可整理视频文件",
					})
				}
				deps.SubscribeChain.ReleaseLeasesByHash(torHash)
				if deps.Logger != nil {
					deps.Logger.WarnContext(ctx, "已完成种子缺少可整理视频文件，已释放租约", "hash", torHash, "name", item.tor.Name, "target", localTarget)
				}
			}
			return nil
		}

		// 信任绑定 TMDBID：覆盖「电视剧」「单文件电影」以及「多碟单电影原盘（DVD1..4/Disc1..3）」；
		// 仅保留「多电影合集包（如无间道三部曲）」的逐文件独立识别分拆能力。
		isMultiMoviePack := isMultiMovieCollectionPackage(videoFiles, localTarget, dlHistRow)
		trustBoundTMDB := boundTMDBID > 0 && (boundType == domain.MediaTypeTV || (boundType == domain.MediaTypeMovie && (len(videoFiles) == 1 || (!isMultiMoviePack && isMultiDiscSingleMoviePackage(videoFiles, localTarget)))))

		var (
			cachedTorParsed   *domain.ParsedMedia
			torNameParsedDone bool
		)
		boundCacheKey := ""
		if boundTMDBID > 0 {
			bt := string(boundType)
			if bt == "" {
				bt = "unknown"
			}
			boundCacheKey = bt + ":" + strconv.Itoa(boundTMDBID)
		}
		fetchBoundMedia := func() *domain.MediaInfo {
			if boundTMDBID <= 0 || deps.MediaChain == nil {
				return nil
			}
			boundMediaMu.RLock()
			cached, ok := boundMediaCache[boundCacheKey]
			boundMediaMu.RUnlock()
			if ok && cached != nil {
				cp := *cached
				return &cp
			}
			var det *domain.MediaInfo
			for attempt := 0; attempt < 2; attempt++ {
				if got, derr := deps.MediaChain.GetDetail(ctx, "tmdb", strconv.Itoa(boundTMDBID), boundType); derr == nil && got != nil {
					det = got
					break
				}
			}
			if det == nil {
				// 失败绝不负缓存，留待下次重试或交由受信任本地兜底锁定 TMDBID
				return nil
			}
			if boundTMDBID > 0 && det.TMDBID <= 0 {
				det.TMDBID = boundTMDBID
			}
			if boundType != "" && boundType != domain.MediaTypeUnknown {
				det.Type = boundType
			}
			boundMediaMu.Lock()
			boundMediaCache[boundCacheKey] = det
			boundMediaMu.Unlock()
			cp := *det
			return &cp
		}
		parseBoundTorrentName := func(subHint string) *domain.ParsedMedia {
			if dlHistRow == nil || strings.TrimSpace(dlHistRow.TorrentName) == "" {
				return nil
			}
			if !torNameParsedDone {
				torNameParsedDone = true
				if deps.Recognizer != nil {
					cachedTorParsed, _ = deps.Recognizer.Parse(ctx, dlHistRow.TorrentName, subHint, nil, false)
				} else {
					cachedTorParsed = metainfo.ParseTitle(dlHistRow.TorrentName, subHint)
				}
			}
			return cachedTorParsed
		}

		discTotal := countDiscVideoEntities(videoFiles)
		discSeq := 0
		usedBatchRelPaths := make(map[string]int, len(videoFiles))
		usedBatchCompanions := make(map[string]bool, len(videoFiles)*2)
		var (
			torrentSucceeded atomic.Int64
			torrentPending   atomic.Int64
			finalizeTagOnce  sync.Once
		)
		// 初始引用计数为 1，代表主循环尚未扫完该种子；每有异步排队项 +1，每完成一项或扫完循环 -1，归零且有真实入库时统一贴「已整理」标签并释放租约
		torrentPending.Store(1)
		finalizeTorrentIfReady := func(cbCtx context.Context) {
			if torrentPending.Add(-1) != 0 {
				return
			}
			if torrentSucceeded.Load() <= 0 || torHash == "" {
				return
			}
			if deps.TransferChain != nil && deps.TransferChain.HasActiveDownloadHash(torHash) {
				return
			}
			finalizeTagOnce.Do(func() {
				if drv, derr := deps.Downloader.Get(item.dlName); derr == nil && drv != nil {
					_ = drv.SetTorrentTags(cbCtx, []string{torHash}, []string{"已整理"}, true)
				}
				if deps.SubscribeChain != nil {
					deps.SubscribeChain.ReleaseLeasesByHash(torHash)
				}
			})
		}
		torrentQueued := false
		torrentFailed := 0
		skippedReason := ""
		var endBatchScope func()
		if len(videoFiles) > 1 && deps.TransferChain != nil {
			endBatchScope = deps.TransferChain.BeginBatchScope()
		}
		for _, vf := range videoFiles {
			if err := ctx.Err(); err != nil {
				if endBatchScope != nil {
					endBatchScope()
				}
				return err
			}
			dirChain := buildDirChainForFile(vf, localTarget)
			subHint := ""
			if dlHistRow != nil && strings.TrimSpace(dlHistRow.TorrentDescription) != "" {
				subHint = strings.TrimSpace(dlHistRow.TorrentDescription)
			}
			var (
				parsed *domain.ParsedMedia
				media  *domain.MediaInfo
			)
			// Step 5: 识别 + 二级分类 + 重命名路径渲染
			if trustBoundTMDB {
				if deps.Recognizer != nil {
					parsed, _ = deps.Recognizer.Parse(ctx, filepath.Base(vf), subHint, dirChain, true)
				}
				media = fetchBoundMedia()
				// 严禁在 boundTMDBID 锁定模式下退回裸 MediaChain.Recognize(filepath.Base(vf)) 覆写 TMDBID 与媒体类型
			} else if deps.MediaChain != nil {
				parsed, media, _ = deps.MediaChain.Recognize(ctx, filepath.Base(vf), subHint, dirChain, true)
			} else if deps.Recognizer != nil {
				parsed, _ = deps.Recognizer.Parse(ctx, filepath.Base(vf), subHint, dirChain, true)
			}
			if parsed == nil {
				parsed = metainfo.ParsePath(vf)
			}
			if parsed == nil {
				skippedReason = "无法解析视频文件名"
				continue
			}

			isBlurayDir := chain.IsLocalBlurayDir(vf)
			isDiscFile := isDiscVideoFilePath(vf)
			if isDiscFile {
				discSeq++
				if strings.TrimSpace(parsed.Part) == "" {
					if part := extractDiscPartFromRelPath(vf, localTarget); part != "" {
						parsed.Part = part
					} else if discTotal > 1 {
						parsed.Part = fmt.Sprintf("Disc%d", discSeq)
					}
				}
			}
			isSpecialExtra := !isBlurayDir && isBonusOrSpecialRelFile(vf, localTarget, parsed)
			if boundType == domain.MediaTypeTV && isSpecialExtra {
				// 明确位于 SPs/OVA/特典 目录下且无标准正片季集号时，归一到 Season 00 防误顶正片缺集
				if parsed.BeginSeason == nil || *parsed.BeginSeason == 0 {
					z := 0
					parsed.BeginSeason = &z
				}
			}

			// 若文件裸解析缺少分辨率/来源/制作组，或文件名像 sim_xxx / BDMV 纯分卷名（Vol1/Disc1）无作品信息，使用 downloadhistory.torrent_name 补充
			baseName := filepath.Base(vf)
			isBareDiscDirName := isBlurayDir && chain.NormalizeBlurayDiscFolder(baseName) != "" && len(baseName) <= 16
			isSimOrBare := strings.HasPrefix(strings.ToLower(baseName), "sim_") || strings.TrimSpace(parsed.Title) == "" || isBareDiscDirName
			if dlHistRow != nil && strings.TrimSpace(dlHistRow.TorrentName) != "" &&
				(isSimOrBare || parsed.ResourcePix == "" || parsed.ResourceType == "" || parsed.ResourceTeam == "") {
				if torParsed := parseBoundTorrentName(subHint); torParsed != nil {
					enrichParsedFromTorrentName(parsed, torParsed, isSimOrBare, len(videoFiles) == 1)
				}
			}
			if media == nil && boundTMDBID > 0 && (trustBoundTMDB || !isMultiMoviePack) && deps.MediaChain != nil {
				media = fetchBoundMedia()
			}
			if media == nil {
				media = buildFallbackMediaInfo(parsed, leaseSub, dlHistRow, boundTMDBID, boundType)
			} else {
				if trustBoundTMDB && boundTMDBID > 0 {
					media.TMDBID = boundTMDBID
					if boundType != "" && boundType != domain.MediaTypeUnknown {
						media.Type = boundType
					}
				}
				if strings.TrimSpace(media.Title) == "" {
					media.Title = strings.TrimSpace(parsed.Title)
				}
				if media.Type == "" || media.Type == domain.MediaTypeUnknown {
					media.Type = parsed.Type
				}
				if media.Year == "" {
					media.Year = parsed.Year
				}
				if media.Category == "" && leaseSub != nil && strings.TrimSpace(leaseSub.MediaCategory) != "" {
					media.Category = strings.TrimSpace(leaseSub.MediaCategory)
				}
				if leaseSub != nil && media.TMDBID <= 0 && leaseSub.TMDBID > 0 {
					media.TMDBID = leaseSub.TMDBID
				}
			}

			// 绑定剧集模式下，裸数字集文件名（如 62.mp4）若漏提集号且非特典，直接提取纯数字集号
			if boundType == domain.MediaTypeTV && !isDiscFile && !isSpecialExtra && parsed.BeginEpisode == nil {
				stemNoExt := strings.TrimSpace(strings.TrimSuffix(baseName, filepath.Ext(baseName)))
				if len(stemNoExt) >= 1 && len(stemNoExt) <= 4 && isAllDigitsStr(stemNoExt) {
					if epNum, convErr := strconv.Atoi(stemNoExt); convErr == nil && epNum >= 1 && epNum < 1900 && !isPixInt(epNum) {
						parsed.BeginEpisode = &epNum
						parsed.TotalEpisode = 1
					}
				}
			}

			// Step 6: 合并租约或识别结果构造订阅回消上下文
			var (
				subID     int64
				season    int
				episodes  []int
				versionID string
			)
			if parsed.BeginSeason != nil {
				season = *parsed.BeginSeason
			} else if boundType == domain.MediaTypeTV && !isSpecialExtra {
				if leaseSub != nil && leaseSub.Season > 0 {
					season = leaseSub.Season
				} else if dlHistRow != nil {
					season = parseSeasonNumFromHistStr(dlHistRow.Seasons)
				}
			}
			episodes = extractEpisodesFromParsed(parsed)

			// 若该种子绑定了配置「集数偏移（EpisodeOffset）」的剧集订阅（典型如 S02+ 番剧延续绝对集数 - 11 / - 25），
			// 在渲染标准入库路径与回消订阅前自动应用偏移，避免落盘成 S02E11 导致命名错位与缺集无法回消。
			if boundType == domain.MediaTypeTV && !isSpecialExtra && leaseSub != nil &&
				strings.TrimSpace(leaseSub.EpisodeOffset) != "" && len(episodes) > 0 {
				alreadySeasonLocal := parsed.BeginSeason != nil &&
					leaseSub.Season > 0 &&
					*parsed.BeginSeason == leaseSub.Season &&
					leaseSub.TotalEpisode > 0 &&
					episodes[len(episodes)-1] <= leaseSub.TotalEpisode
				if !alreadySeasonLocal {
					if mapped := chain.ApplyEpisodeOffset(leaseSub.EpisodeOffset, episodes); len(mapped) > 0 {
						episodes = mapped
						bEp := mapped[0]
						parsed.BeginEpisode = &bEp
						if len(mapped) > 1 {
							eEp := mapped[len(mapped)-1]
							parsed.EndEpisode = &eEp
						} else {
							parsed.EndEpisode = nil
						}
						parsed.EpisodeList = append([]int(nil), mapped...)
						parsed.TotalEpisode = len(mapped)
						if leaseSub.Season > 0 {
							season = leaseSub.Season
							sn := season
							parsed.BeginSeason = &sn
						}
					}
				}
			}

			if len(matchedLeases) > 0 {
				subID = matchedLeases[0].Key.SubscribeID
				versionID = matchedLeases[0].Key.VersionID
				if season <= 0 && !isSpecialExtra {
					season = matchedLeases[0].Key.Season
				}
				if len(episodes) == 0 && !isSpecialExtra {
					if media.Type == domain.MediaTypeMovie {
						episodes = []int{0}
					} else {
						for _, ml := range matchedLeases {
							if ml.Key.Episode > 0 {
								episodes = appendUniqueIntVal(episodes, ml.Key.Episode)
							}
						}
						sort.Ints(episodes)
					}
				}
			} else if media.Type == domain.MediaTypeMovie && len(episodes) == 0 {
				episodes = []int{0}
			}

			if season > 0 && parsed.BeginSeason == nil {
				sn := season
				parsed.BeginSeason = &sn
			}

			mediaCat := ""
			if media != nil {
				mediaCat = strings.TrimSpace(media.Category)
				if mediaCat == "" && deps.CategoryMatcher != nil {
					mediaCat = strings.TrimSpace(deps.CategoryMatcher.MatchMediaInfo(media))
				}
			}
			dirRule := resolveDirectoryRuleForMediaSource(ctx, deps.DB, vf, media.Type, mediaCat, localRoot)
			relPath, rerr := buildStandardMediaRelPathWithFlags(ctx, deps.DB, deps.CategoryMatcher, parsed, media, vf, dirRule.HasFolderFlags, dirRule.UseTypeFolder, dirRule.UseCatFolder)
			if rerr != nil {
				skippedReason = fmt.Sprintf("渲染标准整理路径失败: %v", rerr)
				if deps.Logger != nil {
					deps.Logger.WarnContext(ctx, "渲染标准整理路径失败，跳过文件", "file", filepath.Base(vf), "error", rerr.Error())
				}
				continue
			}
			if isBlurayDir {
				bdRel, berr := chain.BuildBlurayTargetRelPath(relPath, media.Type, parsed.Part, discTotal, vf)
				if berr != nil {
					skippedReason = fmt.Sprintf("构建 BDMV 原盘目标目录失败: %v", berr)
					if deps.Logger != nil {
						deps.Logger.WarnContext(ctx, "构建 BDMV 原盘目标目录失败，跳过", "dir", filepath.Base(vf), "error", berr.Error())
					}
					continue
				}
				relPath = bdRel
			}
			relPath = ensureUniqueBatchRelPath(relPath, usedBatchRelPaths, vf, localTarget)

			var fileSize int64
			if isBlurayDir {
				fileSize = chain.CalcBlurayDirSize(vf)
			} else if st, serr := os.Stat(vf); serr == nil {
				fileSize = st.Size()
			}
			var companions []chain.CompanionFile
			if !isBlurayDir {
				companions = chain.CollectLocalCompanionFiles(vf, localTarget, relPath.Base(), usedBatchCompanions)
			}

			if deps.TransferChain.HasActiveSrcPath(vf) {
				torrentQueued = true
				continue
			}

			// Step 7: 调用 TransferChain.Execute 执行整理 + MediaInfo 落库 + transferhistory + EventTransferComplete
			// 注意：先预增 torrentPending 以防异步协程在 Execute 返回前瞬间完成导致计数错位；若未走异步则立即减回
			torrentPending.Add(1)
			out, terr := deps.TransferChain.Execute(ctx, chain.TransferTask{
				SrcStorage:     "local",
				SrcPath:        vf,
				DestStorage:    dirRule.DestStorage,
				DestRoot:       dirRule.DestRoot,
				StorageSlug:    "u115",
				MediaRelPath:   relPath,
				Mode:           dirRule.Mode,
				OverwriteMode:  dirRule.OverwriteMode,
				CompanionFiles: companions,
				Media:          media,
				Parsed:         parsed,
				DownloadHash:   torHash,
				SubscribeID:    subID,
				Season:         season,
				Episodes:       episodes,
				VersionID:      versionID,
				FileSize:       fileSize,
				TransferSource: "organize",
				OnAsyncComplete: func(cbCtx context.Context, asyncOut *chain.TransferOutcome, asyncErr error) {
					if asyncErr == nil && asyncOut != nil && asyncOut.Status {
						torrentSucceeded.Add(1)
					}
					finalizeTorrentIfReady(cbCtx)
				},
			})
			if terr != nil {
				torrentPending.Add(-1)
				torrentFailed++
				failedFilesAtomic.Add(1)
				if deps.Logger != nil {
					deps.Logger.WarnContext(ctx, "自动整理文件失败", "file", filepath.Base(vf), "hash", torHash, "error", terr.Error())
				}
				continue
			}
			if out != nil && out.Queued {
				// 延迟秒传或后台分片上传任务尚未真正入库：严禁提前贴「已整理」标签，交由 OnAsyncComplete 在真实落盘后打标
				queuedFilesAtomic.Add(1)
				torrentQueued = true
				continue
			}
			torrentPending.Add(-1)
			transferredFilesAtomic.Add(1)
			torrentSucceeded.Add(1)
		}
		if endBatchScope != nil {
			endBatchScope()
		}

		// 若整个种子未成功、未入队且仅在解析/路径阶段全部跳过（未走 Execute 落失败历史），补充失败历史防下轮巡检重复重试
		if torrentSucceeded.Load() == 0 && !torrentQueued && torrentFailed == 0 && skippedReason != "" && torHash != "" && deps.DB != nil && ctx.Err() == nil {
			failedFilesAtomic.Add(1)
			_, _ = chain.NewDBTransferHistoryStore(deps.DB).InsertTransferHistory(ctx, &chain.TransferHistoryRecord{
				Src:          localTarget,
				SrcStorage:   "local",
				DestStorage:  "local",
				Mode:         "organize",
				DownloadHash: torHash,
				Status:       false,
				ErrMsg:       skippedReason,
				Date:         time.Now().Format("2006-01-02 15:04:05"),
			})
			if deps.SubscribeChain != nil {
				deps.SubscribeChain.ReleaseLeasesByHash(torHash)
			}
		}

		// 释放主循环引用计数：仅当本种子全部同步完成（无未完结的延迟秒传/后台上传项）且至少有 1 项真实入库时才贴「已整理」标签并释放租约
		finalizeTorrentIfReady(ctx)

		done := completedTorrents.Add(1)
		if report != nil && len(queue) > 0 {
			report(float64(done)*100/float64(len(queue)), fmt.Sprintf("自动整理巡检中（已入库 %d 个文件）", transferredFilesAtomic.Load()), nil)
		}
		return nil
	}

	if transferThreads <= 1 || len(queue) <= 1 {
		for _, item := range queue {
			if err := processTorrent(item); err != nil {
				return err
			}
		}
	} else {
		workers := transferThreads
		if workers > len(queue) {
			workers = len(queue)
		}
		taskCh := make(chan pendingTorrent, len(queue))
		for _, item := range queue {
			taskCh <- item
		}
		close(taskCh)

		var (
			wg       sync.WaitGroup
			firstErr atomic.Pointer[error]
		)
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for item := range taskCh {
					if ctx.Err() != nil {
						return
					}
					if err := processTorrent(item); err != nil {
						e := err
						firstErr.CompareAndSwap(nil, &e)
						return
					}
				}
			}()
		}
		wg.Wait()
		if ep := firstErr.Load(); ep != nil {
			return *ep
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}

	transferredFiles := int(transferredFilesAtomic.Load())
	queuedFiles := int(queuedFilesAtomic.Load())
	failedFiles := int(failedFilesAtomic.Load())

	// 等待异步 EventTransferComplete 触发的订阅回消与归档全部落盘完成，杜绝紧随其后的订阅状态读到未收敛窗口
	if deps.EventBus != nil && transferredFiles > 0 {
		waitCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		_ = deps.EventBus.WaitIdle(waitCtx)
		cancel()
	}

	var summaryParts []string
	if reapedCount > 0 {
		summaryParts = append(summaryParts, fmt.Sprintf("清理 %d 个死种", reapedCount))
	}
	if transferredFiles > 0 {
		summaryParts = append(summaryParts, fmt.Sprintf("入库 %d 个文件", transferredFiles))
	}
	if queuedFiles > 0 {
		summaryParts = append(summaryParts, fmt.Sprintf("进入延迟秒传/后台上传队列 %d 个文件", queuedFiles))
	}
	if failedFiles > 0 {
		summaryParts = append(summaryParts, fmt.Sprintf("失败 %d 个文件", failedFiles))
	}
	changed := reapedCount > 0 || transferredFiles > 0 || queuedFiles > 0 || failedFiles > 0
	summary := fmt.Sprintf("扫描 %d 个已完成种子，无新增待整理文件", len(queue))
	if len(summaryParts) > 0 {
		summary = strings.Join(summaryParts, "，")
	}
	scheduler.SetJobOutcome(ctx, scheduler.JobOutcome{
		Changed: changed,
		Summary: summary,
		Metrics: map[string]any{
			"scanned":   len(queue),
			"succeeded": transferredFiles,
			"queued":    queuedFiles,
			"failed":    failedFiles,
			"reaped":    reapedCount,
		},
	})

	if report != nil {
		report(100, summary, nil)
	}
	return nil
}

// resolveTransferThreads 读取运行期 TRANSFER_THREADS 并发整理协程数（范围 1-16，默认 2）。
func resolveTransferThreads(ctx context.Context, cfgMgr *config.Manager) int {
	const defaultThreads = 2
	if cfgMgr == nil {
		return defaultThreads
	}
	raw, ok := cfgMgr.GetRuntimeEnv(ctx, "TRANSFER_THREADS")
	if !ok || raw == nil {
		return defaultThreads
	}
	var n int
	switch v := raw.(type) {
	case int:
		n = v
	case int64:
		n = int(v)
	case float64:
		n = int(v)
	case string:
		if parsed, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
			n = parsed
		}
	}
	if n < 1 {
		return 1
	}
	if n > 16 {
		return 16
	}
	return n
}

func collectLocalVideoFiles(localPath string) []string {
	return chain.CollectLocalVideoFilesForMedia(localPath, domain.MediaTypeUnknown)
}

var (
	reDiscPartInPath        = regexp.MustCompile(`(?i)(?:^|[/\\._\-\s\[【(（])(Disc|Disk|Vol(?:ume)?|CD|DVD|BD[\s._\-]?Box|BD|Part|Pt)[\s._\-]*0*(\d{1,3}|[IVX]{1,4})(?:$|[/\\._\-\s\]】)）])`)
	reSpecialStemHint       = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(【（])(SP|OVA|OAD|OAV|Tokuten|特典|Bonus|Special|Extra)[\s._\-]*0*(\d{0,3})(?:$|[\s._\-\]\)】）])`)
	reStandardSECheck       = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])S\d{1,4}[\s._\-]*EP?\d{1,4}`)
	reMultiMoviePackKeyword = regexp.MustCompile(`(?i)(?:trilogy|tetralogy|collection|anthology|complete[\s._\-]*(?:series|collection)|合集|三部曲|四部曲|五部曲|系列|\d+[\s._\-]*movies)`)
)

func isMultiMovieCollectionPackage(videoFiles []string, rootPath string, dlHist *db.DownloadHistoryRow) bool {
	if len(videoFiles) <= 1 {
		return false
	}
	if reMultiMoviePackKeyword.MatchString(rootPath) {
		return true
	}
	if dlHist != nil && reMultiMoviePackKeyword.MatchString(dlHist.TorrentName) {
		return true
	}
	// 非光盘镜像的普通电影多文件（如 3 个不同年份/片名 .mkv），通常是合集包而非多碟单片
	if countDiscVideoEntities(videoFiles) < len(videoFiles) {
		return true
	}
	return false
}

func isMultiDiscSingleMoviePackage(videoFiles []string, rootPath string) bool {
	if len(videoFiles) <= 1 || countDiscVideoEntities(videoFiles) != len(videoFiles) {
		return false
	}
	for _, vf := range videoFiles {
		if extractDiscPartFromRelPath(vf, rootPath) != "" {
			return true
		}
	}
	return false
}

func isDiscVideoFilePath(p string) bool {
	if chain.IsLocalBlurayDir(p) {
		return true
	}
	ext := strings.ToLower(filepath.Ext(p))
	if ext == ".iso" || ext == ".m2ts" || ext == ".vob" {
		return true
	}
	up := strings.ToUpper(filepath.ToSlash(p))
	return strings.Contains(up, "/BDMV/") || strings.Contains(up, "/VIDEO_TS/")
}

func countDiscVideoEntities(files []string) int {
	n := 0
	for _, f := range files {
		if isDiscVideoFilePath(f) {
			n++
		}
	}
	return n
}

func extractDiscPartFromRelPath(filePath, rootPath string) string {
	rel := filepath.Base(filePath)
	if rootPath != "" {
		if r, err := filepath.Rel(rootPath, filePath); err == nil && r != "" && !strings.HasPrefix(r, "..") {
			rel = r
		}
	}
	relSlash := filepath.ToSlash(rel)
	// 从左往右检查子目录段 + 文件名主干（跳过 STREAM/BDMV/VIDEO_TS）
	parts := strings.Split(relSlash, "/")
	for idx, seg := range parts {
		if strings.EqualFold(seg, "STREAM") || strings.EqualFold(seg, "BDMV") || strings.EqualFold(seg, "VIDEO_TS") {
			continue
		}
		target := seg
		if idx == len(parts)-1 {
			target = strings.TrimSuffix(seg, filepath.Ext(seg))
		}
		if m := reDiscPartInPath.FindStringSubmatch(target); m != nil {
			kind := strings.ToLower(strings.TrimSpace(m[1]))
			num := strings.TrimSpace(m[2])
			switch {
			case strings.HasPrefix(kind, "vol"):
				return "Vol" + num
			case strings.HasPrefix(kind, "disc"), strings.HasPrefix(kind, "disk"):
				return "Disc" + num
			case strings.HasPrefix(kind, "cd"):
				return "CD" + num
			case strings.HasPrefix(kind, "dvd"):
				return "DVD" + num
			case strings.HasPrefix(kind, "part"), strings.HasPrefix(kind, "pt"):
				return "Part" + num
			case strings.HasPrefix(kind, "bd"):
				return "BD" + num
			}
		}
	}
	return ""
}

func isBonusOrSpecialRelFile(filePath, rootPath string, parsed *domain.ParsedMedia) bool {
	if parsed != nil && parsed.BeginSeason != nil && *parsed.BeginSeason == 0 {
		return true
	}
	rel := filepath.Base(filePath)
	if rootPath != "" {
		if r, err := filepath.Rel(rootPath, filePath); err == nil && r != "" && !strings.HasPrefix(r, "..") {
			rel = r
		}
	}
	if reStandardSECheck.MatchString(filepath.Base(filePath)) {
		return false
	}
	for _, seg := range strings.Split(filepath.ToSlash(rel), "/") {
		low := strings.ToLower(strings.TrimSpace(seg))
		switch low {
		case "sps", "sp", "ova", "oad", "oav", "extras", "extra", "bonus", "specials", "special", "tokuten", "特典":
			return true
		}
	}
	stem := strings.TrimSuffix(filepath.Base(filePath), filepath.Ext(filePath))
	return reSpecialStemHint.MatchString(stem)
}

func isAllDigitsStr(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isPixInt(n int) bool {
	switch n {
	case 480, 576, 720, 1080, 1440, 2160, 4320:
		return true
	default:
		return false
	}
}

func parseSeasonNumFromHistStr(seasons string) int {
	s := strings.TrimSpace(strings.ToUpper(seasons))
	s = strings.TrimPrefix(s, "S")
	if idx := strings.IndexAny(s, "-, "); idx > 0 {
		s = s[:idx]
	}
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err == nil && n > 0 {
		return n
	}
	return 0
}

// ensureUniqueBatchRelPath 保证同一种子内多个无集号特典/多碟/衍生文件绝不因渲染路径重名相互覆盖。
func ensureUniqueBatchRelPath(rel domain.MediaRelPath, used map[string]int, vf, rootPath string) domain.MediaRelPath {
	raw := rel.String()
	key := strings.ToLower(raw)
	if used[key] == 0 {
		used[key] = 1
		return rel
	}
	// 先尝试提取相对路径里的特典/碟号标记（如 SP01 / OVA02 / Menu01 / Extra01 / Disc2）插在扩展名前；
	// 注意 BDMV 原盘目标目录无视频扩展名，避免 path.Ext 误把含点号的目录名（如 S.H.I.E.L.D. / Vol.1）截断。
	ext := path.Ext(raw)
	if !chain.IsSupportedLocalVideoExt(ext) {
		ext = ""
	}
	stem := strings.TrimSuffix(raw, ext)
	suffixTag := ""
	baseStem := strings.TrimSuffix(filepath.Base(vf), filepath.Ext(vf))
	if m := reSpecialStemHint.FindStringSubmatch(baseStem); m != nil {
		label := strings.TrimSpace(m[1])
		num := strings.TrimSpace(m[2])
		if num != "" {
			suffixTag = "-" + label + num
		} else {
			suffixTag = "-" + label
		}
	} else if part := extractDiscPartFromRelPath(vf, rootPath); part != "" && !strings.Contains(strings.ToLower(stem), strings.ToLower(part)) {
		suffixTag = "-" + part
	}

	if suffixTag != "" {
		cand := stem + suffixTag + ext
		if used[strings.ToLower(cand)] == 0 {
			if nextRel, err := domain.NewMediaRelPath(cand); err == nil {
				used[strings.ToLower(cand)] = 1
				return nextRel
			}
		}
	}
	for n := 2; n < 1000; n++ {
		cand := fmt.Sprintf("%s%s-part%d%s", stem, suffixTag, n, ext)
		if used[strings.ToLower(cand)] == 0 {
			if nextRel, err := domain.NewMediaRelPath(cand); err == nil {
				used[strings.ToLower(cand)] = 1
				return nextRel
			}
		}
	}
	return rel
}

func enrichParsedFromTorrentName(dst, src *domain.ParsedMedia, isSimOrBare, isSingleFile bool) {
	if dst == nil || src == nil {
		return
	}
	if isSimOrBare {
		if src.Title != "" {
			dst.Title = src.Title
		}
		if dst.CNName == "" && src.CNName != "" {
			dst.CNName = src.CNName
		}
		if dst.ENName == "" && src.ENName != "" {
			dst.ENName = src.ENName
		}
		if dst.SubtitleCNName == "" && src.SubtitleCNName != "" {
			dst.SubtitleCNName = src.SubtitleCNName
		}
	}
	if dst.Type == "" || dst.Type == domain.MediaTypeUnknown {
		dst.Type = src.Type
	}
	if dst.Year == "" {
		dst.Year = src.Year
	}
	if dst.BeginSeason == nil && src.BeginSeason != nil {
		s := *src.BeginSeason
		dst.BeginSeason = &s
	}
	if isSingleFile && dst.BeginEpisode == nil && src.BeginEpisode != nil {
		e := *src.BeginEpisode
		dst.BeginEpisode = &e
		if dst.EndEpisode == nil && src.EndEpisode != nil {
			e2 := *src.EndEpisode
			dst.EndEpisode = &e2
		}
	}
	if dst.ResourcePix == "" {
		dst.ResourcePix = src.ResourcePix
	}
	if dst.ResourceType == "" {
		dst.ResourceType = src.ResourceType
	}
	if dst.ResourceEffect == "" {
		dst.ResourceEffect = src.ResourceEffect
	}
	if dst.DynamicRange == "" {
		dst.DynamicRange = src.DynamicRange
	}
	if dst.DVProfile == "" {
		dst.DVProfile = src.DVProfile
	}
	if dst.VideoEncode == "" {
		dst.VideoEncode = src.VideoEncode
	}
	if dst.VideoBit == "" {
		dst.VideoBit = src.VideoBit
	}
	if dst.AudioEncode == "" {
		dst.AudioEncode = src.AudioEncode
	}
	if dst.AudioChannels == "" {
		dst.AudioChannels = src.AudioChannels
	}
	if dst.WebSource == "" {
		dst.WebSource = src.WebSource
	}
	if dst.Edition == "" {
		dst.Edition = src.Edition
	}
	if dst.ResourceTeam == "" {
		dst.ResourceTeam = src.ResourceTeam
	}
	if dst.ReleaseGroupSource == "" {
		dst.ReleaseGroupSource = src.ReleaseGroupSource
	}
	if len(dst.SubtitleTags) == 0 && len(src.SubtitleTags) > 0 {
		dst.SubtitleTags = append([]string(nil), src.SubtitleTags...)
	}
	if len(dst.AudioTags) == 0 && len(src.AudioTags) > 0 {
		dst.AudioTags = append([]string(nil), src.AudioTags...)
	}
}

func isSupportedVideoFile(p string) bool {
	base := filepath.Base(p)
	if strings.HasPrefix(base, ".") {
		return false
	}
	return chain.IsSupportedLocalVideoExt(filepath.Ext(base))
}

func buildDirChainForFile(filePath, rootPath string) []string {
	slash := strings.ToUpper(filepath.ToSlash(filePath))
	rBase := ""
	if rootPath != "" {
		if rb := strings.TrimSpace(filepath.Base(rootPath)); rb != "" && rb != "." && rb != "/" {
			rBase = rb
		}
	}
	if chain.IsLocalBlurayDir(filePath) {
		cleanFile := filepath.Clean(filePath)
		cleanRoot := filepath.Clean(rootPath)
		var chainDirs []string
		if rootPath != "" && cleanFile != cleanRoot {
			dir := filepath.Dir(cleanFile)
			if base := strings.TrimSpace(filepath.Base(dir)); base != "" && base != "." && base != "/" {
				chainDirs = append(chainDirs, base)
			}
			if rBase != "" && (len(chainDirs) == 0 || chainDirs[0] != rBase) {
				chainDirs = append(chainDirs, rBase)
			}
		}
		return chainDirs
	}
	if strings.Contains(slash, "/BDMV/") || strings.HasSuffix(slash, "/BDMV") {
		if rBase != "" {
			return []string{"BDMV", rBase}
		}
		return []string{"BDMV"}
	}
	if strings.Contains(slash, "/VIDEO_TS/") || strings.HasSuffix(slash, "/VIDEO_TS") {
		if rBase != "" {
			return []string{"VIDEO_TS", rBase}
		}
		return []string{"VIDEO_TS"}
	}
	dir := filepath.Dir(filePath)
	var chainDirs []string
	if base := strings.TrimSpace(filepath.Base(dir)); base != "" && base != "." && base != "/" {
		chainDirs = append(chainDirs, base)
	}
	if rBase != "" && (len(chainDirs) == 0 || chainDirs[0] != rBase) {
		chainDirs = append(chainDirs, rBase)
	}
	return chainDirs
}

func buildFallbackMediaInfo(
	parsed *domain.ParsedMedia,
	sub *chain.SubscribeRecord,
	dlHist *db.DownloadHistoryRow,
	boundTMDBID int,
	boundType domain.MediaType,
) *domain.MediaInfo {
	mType := boundType
	if mType == "" || mType == domain.MediaTypeUnknown {
		mType = parsed.Type
	}
	if mType == "" || mType == domain.MediaTypeUnknown {
		if sub != nil && sub.Type != "" {
			mType = sub.Type
		} else if dlHist != nil && domain.NormalizeMediaType(dlHist.Type) != domain.MediaTypeUnknown {
			mType = domain.NormalizeMediaType(dlHist.Type)
		} else if parsed.BeginSeason != nil || parsed.BeginEpisode != nil || len(parsed.EpisodeList) > 0 {
			mType = domain.MediaTypeTV
		} else {
			mType = domain.MediaTypeMovie
		}
	}
	title := ""
	year := ""
	tmdbID := boundTMDBID
	imdbID := ""
	cat := ""
	if sub != nil {
		title = strings.TrimSpace(sub.Name)
		year = strings.TrimSpace(sub.Year)
		if tmdbID <= 0 {
			tmdbID = sub.TMDBID
		}
		imdbID = strings.TrimSpace(sub.IMDBID)
		cat = strings.TrimSpace(sub.MediaCategory)
	}
	if dlHist != nil {
		if title == "" {
			title = strings.TrimSpace(dlHist.Title)
		}
		if year == "" {
			year = strings.TrimSpace(dlHist.Year)
		}
		if tmdbID <= 0 {
			tmdbID = dlHist.TMDBID
		}
	}
	if title == "" {
		title = strings.TrimSpace(parsed.Title)
	}
	if year == "" {
		year = strings.TrimSpace(parsed.Year)
	}
	if tmdbID <= 0 && parsed.ExplicitTMDBID != nil && *parsed.ExplicitTMDBID > 0 {
		tmdbID = *parsed.ExplicitTMDBID
	}
	if title == "" {
		title = strings.TrimSuffix(filepath.Base(parsed.OrgString), filepath.Ext(parsed.OrgString))
	}
	if year != "" {
		for _, suffix := range []string{" (" + year + ")", "（" + year + "）", " [" + year + "]", " " + year} {
			if strings.HasSuffix(title, suffix) {
				title = strings.TrimSpace(strings.TrimSuffix(title, suffix))
				break
			}
		}
	}
	info := &domain.MediaInfo{
		Type:     mType,
		Title:    title,
		Year:     year,
		TMDBID:   tmdbID,
		IMDBID:   imdbID,
		Category: cat,
	}
	// 当离线或元数据源临时不可用且订阅无预设二级分类时，利用词法/假名特征安全兜底日番，防止错落欧美剧
	if info.Category == "" && (parsed.Dialect == domain.DialectAnime || parsed.JPName != "") {
		info.GenreIDs = []int{16}
		info.OriginCountry = []string{"JP"}
		info.OriginalLanguage = "ja"
	}
	return info
}

func extractEpisodesFromParsed(parsed *domain.ParsedMedia) []int {
	if parsed == nil {
		return nil
	}
	if len(parsed.EpisodeList) > 0 {
		out := append([]int(nil), parsed.EpisodeList...)
		sort.Ints(out)
		return out
	}
	if parsed.BeginEpisode != nil {
		start := *parsed.BeginEpisode
		end := start
		if parsed.EndEpisode != nil && *parsed.EndEpisode >= start {
			end = *parsed.EndEpisode
		}
		out := make([]int, 0, end-start+1)
		for ep := start; ep <= end; ep++ {
			out = append(out, ep)
		}
		return out
	}
	return nil
}

func buildStandardMediaRelPath(
	ctx context.Context,
	database *db.DB,
	catMatcher *metainfo.CategoryMatcher,
	parsed *domain.ParsedMedia,
	media *domain.MediaInfo,
	filePath string,
) (domain.MediaRelPath, error) {
	return buildStandardMediaRelPathWithFlags(ctx, database, catMatcher, parsed, media, filePath, false, false, true)
}

func buildStandardMediaRelPathWithFlags(
	ctx context.Context,
	database *db.DB,
	catMatcher *metainfo.CategoryMatcher,
	parsed *domain.ParsedMedia,
	media *domain.MediaInfo,
	filePath string,
	overrideFlags bool,
	overrideTypeFolder bool,
	overrideCatFolder bool,
) (domain.MediaRelPath, error) {
	ext := filepath.Ext(filePath)
	if ext == "" {
		ext = ".mkv"
	}
	mType := domain.MediaTypeMovie
	if media != nil && media.Type != "" && media.Type != domain.MediaTypeUnknown {
		mType = media.Type
	} else if parsed != nil && parsed.Type != "" && parsed.Type != domain.MediaTypeUnknown {
		mType = parsed.Type
	}

	tpl := ""
	if database != nil {
		key := "MOVIE_RENAME_FORMAT"
		if mType == domain.MediaTypeTV {
			key = "TV_RENAME_FORMAT"
		}
		for _, dbKey := range []string{"Env:" + key, key} {
			if v, ok, _ := database.GetConfig(ctx, dbKey); ok {
				if str, isStr := v.(string); isStr && strings.TrimSpace(str) != "" {
					tpl = strings.TrimSpace(str)
					break
				}
			}
		}
	}
	if tpl == "" {
		if mType == domain.MediaTypeTV {
			tpl = metainfo.TVLibraryFormat
		} else {
			tpl = metainfo.MovieLibraryFormat
		}
	}

	ctxMap := metainfo.BuildRenameContext(parsed, media, ext)
	rendered, err := metainfo.RenderRenamePath(tpl, ctxMap, "")
	if err != nil || strings.TrimSpace(rendered) == "" {
		// 渲染异常时回退默认库格式再试一次
		fallbackTpl := metainfo.MovieLibraryFormat
		if mType == domain.MediaTypeTV {
			fallbackTpl = metainfo.TVLibraryFormat
		}
		if fallbackTpl != tpl {
			rendered, err = metainfo.RenderRenamePath(fallbackTpl, ctxMap, "")
		}
		if err != nil || strings.TrimSpace(rendered) == "" {
			return domain.NewMediaRelPath(filepath.Base(filePath))
		}
	}

	cat := ""
	if catMatcher != nil && media != nil {
		cat = strings.TrimSpace(media.Category)
		if cat == "" {
			cat = strings.TrimSpace(catMatcher.MatchMediaInfo(media))
			if cat != "" {
				media.Category = cat
			}
		}
	}
	useTypeFolder, useCatFolder := overrideTypeFolder, overrideCatFolder
	if !overrideFlags {
		useTypeFolder, useCatFolder = resolveDirFolderFlagsFromDB(ctx, database)
	}
	var prefixes []string
	if useTypeFolder {
		if mType == domain.MediaTypeTV {
			prefixes = append(prefixes, "电视剧")
		} else {
			prefixes = append(prefixes, "电影")
		}
	}
	if useCatFolder && cat != "" {
		prefixes = append(prefixes, cat)
	}
	if len(prefixes) > 0 {
		return domain.NewMediaRelPath(strings.Join(prefixes, "/") + "/" + strings.TrimLeft(rendered, "/"))
	}
	return domain.NewMediaRelPath(rendered)
}

func resolveDirFolderFlagsFromDB(ctx context.Context, database *db.DB) (useTypeFolder bool, useCatFolder bool) {
	useTypeFolder = false
	useCatFolder = true
	if database == nil {
		return useTypeFolder, useCatFolder
	}
	if raw, ok, _ := database.GetConfig(ctx, "Directories"); ok {
		if arr, ok := raw.([]any); ok {
			for _, item := range arr {
				m, ok := item.(map[string]any)
				if !ok {
					continue
				}
				if v, exists := m["library_type_folder"]; exists {
					if b, isB := v.(bool); isB {
						useTypeFolder = b
					}
				}
				if v, exists := m["library_category_folder"]; exists {
					if b, isB := v.(bool); isB {
						useCatFolder = b
					}
				}
				break
			}
		}
	}
	return useTypeFolder, useCatFolder
}

func firstMapString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			switch x := v.(type) {
			case string:
				if s := strings.TrimSpace(x); s != "" {
					return s
				}
			case float64:
				if x != 0 {
					return fmt.Sprintf("%.0f", x)
				}
			case int:
				if x != 0 {
					return fmt.Sprintf("%d", x)
				}
			case int64:
				if x != 0 {
					return fmt.Sprintf("%d", x)
				}
			}
		}
	}
	return ""
}

func appendUniqueIntVal(slice []int, v int) []int {
	for _, x := range slice {
		if x == v {
			return slice
		}
	}
	return append(slice, v)
}
