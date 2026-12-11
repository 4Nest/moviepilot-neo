package cloud115

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

// OfflineQuota 表示 115 离线下载配额。
type OfflineQuota struct {
	Total   int `json:"total"`
	Used    int `json:"used"`
	Surplus int `json:"surplus"`
}

// ParsedOfflineLink 表示解析后的磁力/ed2k/种子元数据。
type ParsedOfflineLink struct {
	Kind     string `json:"kind"` // magnet | ed2k | torrent
	InfoHash string `json:"info_hash"`
	Name     string `json:"name,omitempty"`
	RawURL   string `json:"raw_url"`
}

var (
	magnetBTIHRe = regexp.MustCompile(`(?i)xt=urn:btih:([0-9a-f]{40}|[a-z2-7]{32})(?:&|$)`)
	ed2kHashRe   = regexp.MustCompile(`(?i)^ed2k://\|file\|([^|]+)\|(\d+)\|([0-9a-f]{32})\|`)
	shareLinkRe  = regexp.MustCompile(`(?i)(?:115\.com|115cdn\.com|anxia\.com)/s/([a-z0-9]+)`)
	shareCodeRe  = regexp.MustCompile(`(?i)(?:password|receive_code|pwd|提取码|访问码)[=:：\s]*([a-z0-9]{4})`)
)

// ParseOfflineURL 解析磁力链接或 ed2k 链接并生成统一防重指纹（magnet 为小写 40 hex InfoHash，ed2k 为 ed2k:<md4>）。
func ParseOfflineURL(raw string) (*ParsedOfflineLink, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, errors.New("离线链接为空")
	}
	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "magnet:?") {
		m := magnetBTIHRe.FindStringSubmatch(s)
		if len(m) < 2 {
			return nil, errors.New("无法从磁力链接提取 btih InfoHash")
		}
		hash := strings.ToLower(m[1])
		if len(hash) == 32 {
			decoded, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.ToUpper(hash))
			if err != nil || len(decoded) != 20 {
				return nil, errors.New("非法的 Base32 磁力 InfoHash")
			}
			hash = hex.EncodeToString(decoded)
		}
		name := ""
		if u, err := url.Parse(s); err == nil {
			name = u.Query().Get("dn")
		}
		return &ParsedOfflineLink{Kind: "magnet", InfoHash: hash, Name: name, RawURL: s}, nil
	}
	if strings.HasPrefix(lower, "ed2k://") {
		m := ed2kHashRe.FindStringSubmatch(s)
		if len(m) < 4 {
			return nil, errors.New("非法的 ed2k 链接格式")
		}
		name, _ := url.QueryUnescape(m[1])
		return &ParsedOfflineLink{
			Kind:     "ed2k",
			InfoHash: "ed2k:" + strings.ToLower(m[3]),
			Name:     name,
			RawURL:   s,
		}, nil
	}
	return nil, errors.New("不支持的离线链接协议（仅支持 magnet / ed2k / torrent）")
}

// ParseTorrentBytes 纯 Go 零依赖解析 .torrent Bencode 原始 info 字典字节，精确计算 40 hex InfoHash 并构造磁力链。
func ParseTorrentBytes(torrentBytes []byte) (*ParsedOfflineLink, error) {
	infoBytes, name, err := extractBencodeInfoBytes(torrentBytes)
	if err != nil {
		return nil, err
	}
	sum := sha1.Sum(infoBytes)
	hash := hex.EncodeToString(sum[:])
	magnet := "magnet:?xt=urn:btih:" + hash
	if name != "" {
		magnet += "&dn=" + url.QueryEscape(name)
	}
	return &ParsedOfflineLink{
		Kind:     "torrent",
		InfoHash: hash,
		Name:     name,
		RawURL:   magnet,
	}, nil
}

// extractBencodeInfoBytes 在零第三方库前提下精准定位顶层字典 "info" 值的原始切片与 "name"。
func extractBencodeInfoBytes(data []byte) ([]byte, string, error) {
	if len(data) < 2 || data[0] != 'd' {
		return nil, "", errors.New("无效的 torrent Bencode 根节点")
	}
	pos := 1
	var infoSlice []byte
	var name string

	for pos < len(data) && data[pos] != 'e' {
		k, nextPos, err := readBencodeBytes(data, pos)
		if err != nil {
			return nil, "", err
		}
		pos = nextPos
		valStart := pos
		valEnd, err := skipBencodeValue(data, pos)
		if err != nil {
			return nil, "", err
		}
		if string(k) == "info" {
			infoSlice = data[valStart:valEnd]
			name = extractInfoName(infoSlice)
			break
		}
		pos = valEnd
	}
	if len(infoSlice) == 0 {
		return nil, "", errors.New("torrent 缺少 info 字典")
	}
	return infoSlice, name, nil
}

func extractInfoName(info []byte) string {
	if len(info) < 2 || info[0] != 'd' {
		return ""
	}
	pos := 1
	for pos < len(info) && info[pos] != 'e' {
		k, nextPos, err := readBencodeBytes(info, pos)
		if err != nil {
			return ""
		}
		pos = nextPos
		if string(k) == "name.utf-8" || string(k) == "name" {
			v, endPos, err := readBencodeBytes(info, pos)
			if err == nil {
				if string(k) == "name.utf-8" {
					return string(v)
				}
				return string(v)
			}
			pos = endPos
			continue
		}
		valEnd, err := skipBencodeValue(info, pos)
		if err != nil {
			return ""
		}
		pos = valEnd
	}
	return ""
}

func readBencodeBytes(data []byte, pos int) ([]byte, int, error) {
	colon := bytes.IndexByte(data[pos:], ':')
	if colon <= 0 {
		return nil, pos, errors.New("无效 Bencode 字符串长度")
	}
	n, err := strconv.Atoi(string(data[pos : pos+colon]))
	if err != nil || n < 0 {
		return nil, pos, errors.New("无效 Bencode 字节长度")
	}
	start := pos + colon + 1
	end := start + n
	if end > len(data) {
		return nil, pos, errors.New("Bencode 字符串越界")
	}
	return data[start:end], end, nil
}

func skipBencodeValue(data []byte, pos int) (int, error) {
	if pos >= len(data) {
		return pos, errors.New("Bencode 意外结束")
	}
	switch data[pos] {
	case 'i':
		end := bytes.IndexByte(data[pos:], 'e')
		if end < 0 {
			return pos, errors.New("Bencode 整数缺少结束符")
		}
		return pos + end + 1, nil
	case 'l':
		p := pos + 1
		for p < len(data) && data[p] != 'e' {
			var err error
			p, err = skipBencodeValue(data, p)
			if err != nil {
				return p, err
			}
		}
		if p >= len(data) {
			return p, errors.New("Bencode 列表未闭合")
		}
		return p + 1, nil
	case 'd':
		p := pos + 1
		for p < len(data) && data[p] != 'e' {
			_, next, err := readBencodeBytes(data, p)
			if err != nil {
				return p, err
			}
			p, err = skipBencodeValue(data, next)
			if err != nil {
				return p, err
			}
		}
		if p >= len(data) {
			return p, errors.New("Bencode 字典未闭合")
		}
		return p + 1, nil
	default:
		if data[pos] >= '0' && data[pos] <= '9' {
			_, end, err := readBencodeBytes(data, pos)
			return end, err
		}
		return pos, fmt.Errorf("未知 Bencode 类型字节: %q", data[pos])
	}
}

// ============================
// 115 /BT 离线任务接口与防重状态机
// ============================

// GetOfflineQuota 查询 115 离线下载月配额。
func (c *Client) GetOfflineQuota(ctx context.Context) (*OfflineQuota, error) {
	raw, err := c.doOpenAPIRequest(ctx, domain.QoSP1Transfer, BucketAPI, http.MethodGet, "/open/offline/get_quota_info", nil, nil, "", defaultAcceptedCodes)
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Data struct {
			Count   int `json:"count"`
			Surplus int `json:"surplus"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, err
	}
	return &OfflineQuota{
		Total:   parsed.Data.Count,
		Surplus: parsed.Data.Surplus,
		Used:    parsed.Data.Count - parsed.Data.Surplus,
	}, nil
}

// AddOfflineTask 提交磁力/ed2k 离线任务：内置配额检查 + offline_task_track 防重状态机。
func (c *Client) AddOfflineTask(ctx context.Context, rawLink string, wpPathID string, targetCID string) (*OfflineTaskRecord, error) {
	parsed, err := ParseOfflineURL(rawLink)
	if err != nil {
		return nil, err
	}
	return c.submitParsedOffline(ctx, parsed, wpPathID, targetCID)
}

// AddOfflineTorrent 解析本地 .torrent 字节并以精确 InfoHash 提交防重离线任务。
func (c *Client) AddOfflineTorrent(ctx context.Context, torrentBytes []byte, wpPathID string, targetCID string) (*OfflineTaskRecord, error) {
	parsed, err := ParseTorrentBytes(torrentBytes)
	if err != nil {
		return nil, err
	}
	return c.submitParsedOffline(ctx, parsed, wpPathID, targetCID)
}

func (c *Client) submitParsedOffline(ctx context.Context, parsed *ParsedOfflineLink, wpPathID, targetCID string) (*OfflineTaskRecord, error) {
	startAt := time.Now()
	logger := c.Logger()
	slug := c.cfg.StorageSlug
	if existing, err := c.offlineStore.GetByInfoHash(ctx, slug, parsed.InfoHash); err == nil && existing != nil {
		if existing.TransferState == "transferred" || existing.TransferState == "pending" {
			if logger != nil {
				logger.DebugContext(ctx, "115 离线任务重复跳过",
					"kind", parsed.Kind, "hash", parsed.InfoHash, "title", parsed.Name, "reason", "duplicated")
			}
			return existing, ErrOfflineDuplicated
		}
	}

	// 检查配额（若接口可用且配额为 0 则拒绝）
	if quota, qerr := c.GetOfflineQuota(ctx); qerr == nil && quota != nil && quota.Total > 0 && quota.Surplus <= 0 {
		if logger != nil {
			logger.WarnContext(ctx, "115 离线下载配额已耗尽，拒绝提交任务",
				"kind", parsed.Kind, "hash", parsed.InfoHash, "title", parsed.Name, "reason", "quota_exhausted")
		}
		return nil, errors.New("cloud115 离线下载配额已耗尽")
	}

	form := url.Values{}
	form.Set("urls", parsed.RawURL)
	if wpPathID != "" {
		form.Set("wp_path_id", wpPathID)
	}
	raw, err := c.doOpenAPIRequest(ctx, domain.QoSP1Transfer, BucketAPI, http.MethodPost, "/open/offline/add_task_urls", nil, form, "", defaultAcceptedCodes)
	if err != nil {
		if logger != nil {
			logger.WarnContext(ctx, "提交 115 离线任务失败",
				"kind", parsed.Kind, "hash", parsed.InfoHash, "title", parsed.Name,
				"span_ms", time.Since(startAt).Milliseconds(), "error", err.Error())
		}
		return nil, err
	}
	var env struct {
		State bool   `json:"state"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, err
	}
	if !env.State {
		if logger != nil {
			logger.WarnContext(ctx, "提交 115 离线任务被远端拒绝",
				"kind", parsed.Kind, "hash", parsed.InfoHash, "title", parsed.Name,
				"span_ms", time.Since(startAt).Milliseconds(), "error", env.Error)
		}
		return nil, fmt.Errorf("cloud115 提交离线任务失败: %s", env.Error)
	}

	rec := OfflineTaskRecord{
		StorageSlug:   slug,
		InfoHash:      parsed.InfoHash,
		Name:          parsed.Name,
		WPPathID:      wpPathID,
		TargetCID:     targetCID,
		Status:        0,
		Percent:       0,
		TransferState: "pending",
		UpdatedAt:     time.Now(),
	}
	_ = c.offlineStore.UpsertTask(ctx, rec)
	if logger != nil {
		logger.InfoContext(ctx, fmt.Sprintf("已提交 115 离线任务：%s", parsed.Name),
			"mode", "offline_add", "kind", parsed.Kind, "hash", parsed.InfoHash, "title", parsed.Name,
			"wp_path_id", wpPathID, "span_ms", time.Since(startAt).Milliseconds())
	}
	return &rec, nil
}

// PollOfflineTasks 同步远端离线任务进度至本地防重状态机，返回已完成但尚未秒移整理的待处理任务。
func (c *Client) PollOfflineTasks(ctx context.Context) ([]OfflineTaskRecord, error) {
	raw, err := c.doOpenAPIRequest(ctx, domain.QoSP1Transfer, BucketAPI, http.MethodGet, "/open/offline/get_task_list", nil, nil, "", defaultAcceptedCodes)
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Data struct {
			Tasks []struct {
				InfoHash string  `json:"info_hash"`
				Name     string  `json:"name"`
				Status   int     `json:"status"` // 2=完成, -1/1=失败
				Percent  float64 `json:"percentDone"`
				FileID   string  `json:"file_id"`
			} `json:"tasks"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, err
	}

	slug := c.cfg.StorageSlug
	var readyToTransfer []OfflineTaskRecord
	for _, t := range parsed.Data.Tasks {
		hash := strings.ToLower(strings.TrimSpace(t.InfoHash))
		if hash == "" {
			continue
		}
		existing, _ := c.offlineStore.GetByInfoHash(ctx, slug, hash)
		rec := OfflineTaskRecord{
			StorageSlug:   slug,
			InfoHash:      hash,
			Name:          t.Name,
			Status:        t.Status,
			Percent:       t.Percent,
			TransferState: "pending",
			UpdatedAt:     time.Now(),
		}
		if existing != nil {
			rec.WPPathID = existing.WPPathID
			rec.TargetCID = existing.TargetCID
			rec.TransferState = existing.TransferState
			rec.Retries = existing.Retries
		}
		if t.Status == -1 || t.Status == 1 {
			rec.TransferState = "failed"
		}
		_ = c.offlineStore.UpsertTask(ctx, rec)
		if t.Status == 2 && rec.TransferState == "pending" {
			readyToTransfer = append(readyToTransfer, rec)
		}
	}
	if logger := c.Logger(); logger != nil {
		if len(readyToTransfer) > 0 {
			logger.InfoContext(ctx, fmt.Sprintf("115 离线巡检发现 %d 个已完成待整理任务", len(readyToTransfer)),
				"mode", "offline_poll", "count", len(readyToTransfer))
		} else {
			logger.DebugContext(ctx, "115 离线巡检无新增已完成任务", "mode", "offline_poll", "count", 0)
		}
	}
	return readyToTransfer, nil
}

// MarkOfflineTransferred 标记离线任务已完成云端秒移整理（防重复触发）。
func (c *Client) MarkOfflineTransferred(ctx context.Context, infoHash string) error {
	slug := c.cfg.StorageSlug
	rec, err := c.offlineStore.GetByInfoHash(ctx, slug, infoHash)
	if err != nil || rec == nil {
		return ErrNotFound
	}
	rec.TransferState = "transferred"
	rec.UpdatedAt = time.Now()
	return c.offlineStore.UpsertTask(ctx, *rec)
}

// ============================
// 115 分享链接目录树解析与勾选转存
// ============================

// ShareLinkInfo 表示解析出的 115 分享码与访问码。
type ShareLinkInfo struct {
	ShareCode   string `json:"share_code"`
	ReceiveCode string `json:"receive_code"`
}

// ShareNode 表示 115 分享目录树中的一个节点。
type ShareNode struct {
	FileID      string      `json:"file_id"`
	ParentCID   string      `json:"parent_cid"`
	Name        string      `json:"name"`
	Path        string      `json:"path"`
	Size        int64       `json:"size"`
	IsDir       bool        `json:"is_dir"`
	ShareCode   string      `json:"share_code"`
	ReceiveCode string      `json:"receive_code"`
	Children    []ShareNode `json:"children,omitempty"`
}

// ParseShareLink 解析 115 分享 URL 与访问码（支持 115.com / 115cdn.com / anxia.com 及中文「提取码：xxxx」）。
func ParseShareLink(raw string) (*ShareLinkInfo, error) {
	m := shareLinkRe.FindStringSubmatch(raw)
	if len(m) < 2 {
		return nil, ErrInvalidShareLink
	}
	info := &ShareLinkInfo{ShareCode: m[1]}
	if cm := shareCodeRe.FindStringSubmatch(raw); len(cm) >= 2 {
		info.ReceiveCode = cm[1]
	}
	return info, nil
}

// SnapShareTree 递归拉取 115 分享目录树（供前端/TG 勾选转存或 ShareMount 不落盘直挂）。
func (c *Client) SnapShareTree(ctx context.Context, shareCode, receiveCode string, maxDepth int) ([]ShareNode, error) {
	if shareCode == "" {
		return nil, ErrInvalidShareLink
	}
	if maxDepth <= 0 {
		maxDepth = 5
	}
	return c.snapShareLevel(ctx, shareCode, receiveCode, "0", "/", 0, maxDepth)
}

func (c *Client) snapShareLevel(ctx context.Context, shareCode, receiveCode, cid, curPath string, depth, maxDepth int) ([]ShareNode, error) {
	if depth > maxDepth {
		return nil, nil
	}
	ck, ok := c.pickCookieHealthy()
	if !ok {
		return nil, ErrChannelUnavailable
	}
	if err := c.qos.Acquire(ctx, domain.QoSP1Transfer, BucketAPI); err != nil {
		return nil, err
	}

	var nodes []ShareNode
	offset := 0
	for {
		u := fmt.Sprintf("%s/share/snap?share_code=%s&receive_code=%s&cid=%s&offset=%d&limit=200",
			strings.TrimRight(c.cfg.WebAPIBaseURL, "/"),
			url.QueryEscape(shareCode), url.QueryEscape(receiveCode), url.QueryEscape(cid), offset)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Cookie", ck.Cookie)
		req.Header.Set("User-Agent", DefaultOpenAPIUA)

		resp, err := c.httpClient.Do(req)
		if err != nil {
			return nil, err
		}
		body, rerr := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		resp.Body.Close()
		if rerr != nil {
			return nil, rerr
		}
		var parsed struct {
			State bool `json:"state"`
			Data  struct {
				Count int `json:"count"`
				List  []struct {
					FID flexString `json:"fid"` // 文件存在 fid
					CID flexString `json:"cid"` // 目录存在 cid 且 fid 为空
					N   string     `json:"n"`
					S   any        `json:"s"`
				} `json:"list"`
			} `json:"data"`
		}
		if err := json.Unmarshal(body, &parsed); err != nil {
			return nil, err
		}
		if !parsed.State {
			return nil, fmt.Errorf("cloud115 读取分享目录失败: share=%s", shareCode)
		}
		if len(parsed.Data.List) == 0 {
			break
		}
		for _, entry := range parsed.Data.List {
			isDir := entry.FID.String() == ""
			id := entry.FID.String()
			if isDir {
				id = entry.CID.String()
			}
			nodePath := normalizeCloudPath(path.Join(curPath, entry.N), isDir)
			node := ShareNode{
				FileID:      id,
				ParentCID:   cid,
				Name:        entry.N,
				Path:        nodePath,
				Size:        parseAnyInt64(entry.S),
				IsDir:       isDir,
				ShareCode:   shareCode,
				ReceiveCode: receiveCode,
			}
			if isDir && depth < maxDepth {
				sub, err := c.snapShareLevel(ctx, shareCode, receiveCode, id, nodePath, depth+1, maxDepth)
				if err == nil {
					node.Children = sub
				}
			}
			nodes = append(nodes, node)
		}
		offset += len(parsed.Data.List)
		if offset >= parsed.Data.Count || len(parsed.Data.List) < 200 {
			break
		}
	}
	return nodes, nil
}

// ReceiveShareFiles 将勾选的分享文件/目录 ID 批量转存至指定目标目录 cid。
func (c *Client) ReceiveShareFiles(ctx context.Context, shareCode, receiveCode string, fileIDs []string, targetCID string) error {
	startAt := time.Now()
	logger := c.Logger()
	if shareCode == "" || len(fileIDs) == 0 || targetCID == "" {
		return ErrInvalidPath
	}
	ck, ok := c.pickCookieHealthy()
	if !ok {
		if logger != nil {
			logger.WarnContext(ctx, "115 分享转存失败：无健康 Cookie 通道",
				"mode", "share_receive", "share_code", shareCode, "count", len(fileIDs), "reason", "no_cookie_channel")
		}
		return ErrChannelUnavailable
	}
	if err := c.qos.Acquire(ctx, domain.QoSP1Transfer, BucketAPI); err != nil {
		return err
	}

	form := url.Values{}
	form.Set("share_code", shareCode)
	form.Set("receive_code", receiveCode)
	form.Set("file_id", strings.Join(fileIDs, ","))
	form.Set("cid", targetCID)

	u := strings.TrimRight(c.cfg.WebAPIBaseURL, "/") + "/share/receive"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Cookie", ck.Cookie)
	req.Header.Set("User-Agent", DefaultOpenAPIUA)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		if logger != nil {
			logger.WarnContext(ctx, "115 分享转存请求失败",
				"mode", "share_receive", "share_code", shareCode, "count", len(fileIDs),
				"span_ms", time.Since(startAt).Milliseconds(), "error", err.Error())
		}
		return err
	}
	defer resp.Body.Close()

	var parsed struct {
		State bool   `json:"state"`
		Error string `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&parsed); err != nil {
		return err
	}
	if !parsed.State {
		if logger != nil {
			logger.WarnContext(ctx, "115 分享转存被远端拒绝",
				"mode", "share_receive", "share_code", shareCode, "count", len(fileIDs),
				"span_ms", time.Since(startAt).Milliseconds(), "error", parsed.Error)
		}
		return fmt.Errorf("cloud115 分享转存失败: %s", parsed.Error)
	}
	if logger != nil {
		logger.InfoContext(ctx, fmt.Sprintf("115 分享转存成功：共转存 %d 项", len(fileIDs)),
			"mode", "share_receive", "share_code", shareCode, "count", len(fileIDs),
			"target_cid", targetCID, "span_ms", time.Since(startAt).Milliseconds())
	}
	return nil
}
