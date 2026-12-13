package downloader

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"
)

const transmissionSessionHeader = "X-Transmission-Session-Id"

var transmissionTorrentFields = []string{
	"id", "name", "status", "labels", "hashString", "totalSize", "percentDone",
	"addedDate", "leftUntilDone", "rateDownload", "rateUpload", "uploadRatio",
	"uploadedEver", "downloadedEver", "downloadDir", "error", "errorString",
	"doneDate", "activityDate", "peersGettingFromUs", "peersSendingToUs",
}

// TransmissionClient 实现 Transmission JSON-RPC 完整原生驱动。
type TransmissionClient struct {
	cfg      InstanceConfig
	endpoint string
	client   *http.Client

	mu                sync.RWMutex
	sessionID         string
	rpcVersion        int
	rpcVersionKnown   bool
	freeSpaceCached   int64
	freeSpaceKnown    bool
	freeSpaceCachedAt time.Time
}

// NewTransmissionClient 构造 Transmission JSON-RPC 客户端。
func NewTransmissionClient(cfg InstanceConfig, httpClient *http.Client) (*TransmissionClient, error) {
	baseURL, err := resolveBaseURL(cfg, "/transmission/rpc")
	if err != nil {
		return nil, err
	}
	endpoint := baseURL
	// 如果仅给了 host:port 且没有自定义路径，补齐 /transmission/rpc
	if strings.TrimSpace(cfg.Path) == "" && !strings.Contains(strings.TrimPrefix(strings.TrimPrefix(endpoint, "http://"), "https://"), "/") {
		endpoint += "/transmission/rpc"
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 30 * time.Second
	}
	client := httpClient
	if client == nil {
		client = &http.Client{Timeout: cfg.Timeout}
	}
	return &TransmissionClient{
		cfg:      cfg,
		endpoint: endpoint,
		client:   client,
	}, nil
}

func (t *TransmissionClient) Name() string { return t.cfg.Name }
func (t *TransmissionClient) Type() string { return TypeTransmission }

type trRPCRequest struct {
	Method    string         `json:"method"`
	Arguments map[string]any `json:"arguments,omitempty"`
}

type trRPCResponse struct {
	Result    string          `json:"result"`
	Arguments json.RawMessage `json:"arguments"`
}

func (t *TransmissionClient) callRPC(ctx context.Context, method string, args map[string]any, out any) error {
	payload, err := json.Marshal(trRPCRequest{
		Method:    method,
		Arguments: args,
	})
	if err != nil {
		return &DriverError{Driver: TypeTransmission, Message: fmt.Sprintf("序列化 RPC 请求失败: %v", err)}
	}

	const maxAttempts = 3
	for attempt := 0; attempt < maxAttempts; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.endpoint, bytes.NewReader(payload))
		if err != nil {
			return &DriverError{Driver: TypeTransmission, Message: "构造 RPC 请求失败"}
		}
		req.Header.Set("Content-Type", "application/json")
		if t.cfg.Username != "" || t.cfg.Password != "" {
			req.SetBasicAuth(t.cfg.Username, t.cfg.Password)
		}

		t.mu.RLock()
		sid := t.sessionID
		t.mu.RUnlock()
		if sid != "" {
			req.Header.Set(transmissionSessionHeader, sid)
		}

		resp, err := t.client.Do(req)
		if err != nil {
			return &DriverError{Driver: TypeTransmission, Message: "Transmission 连接失败"}
		}
		rawBody, rerr := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
		_ = resp.Body.Close()
		if rerr != nil {
			return &DriverError{Driver: TypeTransmission, Message: "读取 Transmission 响应失败"}
		}

		if resp.StatusCode == http.StatusConflict {
			newSID := strings.TrimSpace(resp.Header.Get(transmissionSessionHeader))
			if newSID == "" {
				return &DriverError{
					Driver:     TypeTransmission,
					Message:    "HTTP 409 缺少 X-Transmission-Session-Id 响应头",
					StatusCode: resp.StatusCode,
				}
			}
			t.mu.Lock()
			t.sessionID = newSID
			t.mu.Unlock()
			continue
		}

		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return &DriverError{
				Driver:     TypeTransmission,
				Message:    fmt.Sprintf("Transmission 认证失败: HTTP %d", resp.StatusCode),
				StatusCode: resp.StatusCode,
			}
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return &DriverError{
				Driver:     TypeTransmission,
				Message:    fmt.Sprintf("Transmission HTTP %d", resp.StatusCode),
				StatusCode: resp.StatusCode,
			}
		}

		var rpcResp trRPCResponse
		if err := json.Unmarshal(rawBody, &rpcResp); err != nil {
			return &DriverError{Driver: TypeTransmission, Message: fmt.Sprintf("解析 RPC 响应失败: %v", err)}
		}
		if rpcResp.Result != "success" {
			return &DriverError{
				Driver:  TypeTransmission,
				Message: fmt.Sprintf("RPC %s 返回失败: %s", method, rpcResp.Result),
			}
		}
		if out != nil && len(rpcResp.Arguments) > 0 {
			if err := json.Unmarshal(rpcResp.Arguments, out); err != nil {
				return &DriverError{Driver: TypeTransmission, Message: fmt.Sprintf("解码 RPC %s 参数失败: %v", method, err)}
			}
		}
		return nil
	}

	return &DriverError{
		Driver:     TypeTransmission,
		Message:    "Transmission 409 Session 握手重试耗尽",
		StatusCode: http.StatusConflict,
	}
}

// Ping 通过 session-get 获取版本号与 RPC 协议版本，并按配置同步 rename-partial-files。
func (t *TransmissionClient) Ping(ctx context.Context) (string, error) {
	var resp struct {
		Version            string `json:"version"`
		RPCVersion         int    `json:"rpc-version"`
		RenamePartialFiles *bool  `json:"rename-partial-files"`
	}
	if err := t.callRPC(ctx, "session-get", nil, &resp); err != nil {
		return "", err
	}
	if resp.RPCVersion > 0 {
		t.mu.Lock()
		t.rpcVersion = resp.RPCVersion
		t.rpcVersionKnown = true
		t.mu.Unlock()
	}
	if t.cfg.RenamePartialFiles && resp.RenamePartialFiles != nil && !*resp.RenamePartialFiles {
		_ = t.callRPC(ctx, "session-set", map[string]any{"rename-partial-files": true}, nil)
	}
	return strings.TrimSpace(resp.Version), nil
}

func (t *TransmissionClient) getRPCVersion(ctx context.Context) (int, bool) {
	t.mu.RLock()
	ver, known := t.rpcVersion, t.rpcVersionKnown
	t.mu.RUnlock()
	if known {
		return ver, true
	}

	var resp struct {
		RPCVersion int `json:"rpc-version"`
	}
	if err := t.callRPC(ctx, "session-get", map[string]any{"fields": []string{"rpc-version"}}, &resp); err != nil || resp.RPCVersion <= 0 {
		return 0, false
	}
	t.mu.Lock()
	t.rpcVersion = resp.RPCVersion
	t.rpcVersionKnown = true
	t.mu.Unlock()
	return resp.RPCVersion, true
}

type trRawTorrent struct {
	ID                 int      `json:"id"`
	Name               string   `json:"name"`
	Status             int      `json:"status"` // 0=stopped,1=check_wait,2=checking,3=dl_wait,4=downloading,5=seed_wait,6=seeding
	Labels             []string `json:"labels"`
	HashString         string   `json:"hashString"`
	TotalSize          int64    `json:"totalSize"`
	LeftUntilDone      int64    `json:"leftUntilDone"`
	PercentDone        float64  `json:"percentDone"`
	AddedDate          int64    `json:"addedDate"`
	DoneDate           int64    `json:"doneDate"`
	ActivityDate       int64    `json:"activityDate"`
	RateDownload       int64    `json:"rateDownload"`
	RateUpload         int64    `json:"rateUpload"`
	UploadRatio        float64  `json:"uploadRatio"`
	DownloadDir        string   `json:"downloadDir"`
	Error              int      `json:"error"`
	ErrorString        string   `json:"errorString"`
	PeersGettingFromUs int      `json:"peersGettingFromUs"`
	PeersSendingToUs   int      `json:"peersSendingToUs"`
}

func trStatusName(code int) string {
	switch code {
	case 0:
		return "stopped"
	case 1:
		return "check_pending"
	case 2:
		return "checking"
	case 3:
		return "download_pending"
	case 4:
		return "downloading"
	case 5:
		return "seed_pending"
	case 6:
		return "seeding"
	default:
		return "unknown"
	}
}

func (t *TransmissionClient) rawToItem(r trRawTorrent) TorrentItem {
	rawState := trStatusName(r.Status)
	pct := math.Round(r.PercentDone*10000.0) / 100.0
	if pct < 0 {
		pct = 0
	} else if pct > 100 {
		pct = 100
	}
	completedBytes := max(int64(0), r.TotalSize-r.LeftUntilDone)
	isPaused := r.Status == 0
	isCompleted := r.Status == 5 || r.Status == 6 || (r.Status == 0 && r.PercentDone >= 1.0)
	isStalled := !isCompleted && !isPaused && (r.Error != 0 || (r.Status == 4 && r.RateDownload == 0))

	normState := rawState
	switch {
	case isPaused:
		normState = "paused"
	case isCompleted:
		normState = "seeding"
	case isStalled:
		normState = "stalled"
	default:
		normState = "downloading"
	}

	contentPath := strings.TrimRight(r.DownloadDir, "/")
	if contentPath != "" && strings.TrimSpace(r.Name) != "" {
		contentPath = path.Join(contentPath, r.Name)
	}

	return TorrentItem{
		Downloader:    t.cfg.Name,
		Hash:          NormalizeHash(r.HashString),
		Name:          r.Name,
		Size:          r.TotalSize,
		Completed:     completedBytes,
		Progress:      pct,
		State:         normState,
		RawState:      rawState,
		SavePath:      r.DownloadDir,
		ContentPath:   contentPath,
		Tags:          NormalizeTags(r.Labels),
		Ratio:         r.UploadRatio,
		DownloadSpeed: max(int64(0), r.RateDownload),
		UploadSpeed:   max(int64(0), r.RateUpload),
		AddedOn:       r.AddedDate,
		CompletionOn:  r.DoneDate,
		LastActivity:  r.ActivityDate,
		NumSeeds:      r.PeersSendingToUs,
		NumLeechs:     r.PeersGettingFromUs,
		IsCompleted:   isCompleted,
		IsPaused:      isPaused,
		IsStalled:     isStalled,
		ErrorString:   strings.TrimSpace(r.ErrorString),
	}
}

// ListTorrents 调用 torrent-get 获取种子列表并按条件过滤。
func (t *TransmissionClient) ListTorrents(ctx context.Context, filter ListFilter) ([]TorrentItem, error) {
	args := map[string]any{
		"fields": transmissionTorrentFields,
	}
	if clean := normalizeHashes(filter.Hashes); len(clean) > 0 {
		args["ids"] = clean
	}
	var resp struct {
		Torrents []trRawTorrent `json:"torrents"`
	}
	if err := t.callRPC(ctx, "torrent-get", args, &resp); err != nil {
		return nil, err
	}

	reqTags := NormalizeTags(filter.Tags)
	statusFilter := strings.ToLower(strings.TrimSpace(filter.Status))
	out := make([]TorrentItem, 0, len(resp.Torrents))
	for _, r := range resp.Torrents {
		item := t.rawToItem(r)
		if len(reqTags) > 0 && !containsAllTags(item.Tags, reqTags) {
			continue
		}
		switch statusFilter {
		case "completed":
			if !item.IsCompleted {
				continue
			}
		case "seeding":
			if r.Status != 5 && r.Status != 6 {
				continue
			}
		case "downloading":
			if r.Status != 3 && r.Status != 4 {
				continue
			}
		case "paused", "stopped":
			if !item.IsPaused {
				continue
			}
		case "stalled":
			if !item.IsStalled {
				continue
			}
		}
		out = append(out, item)
	}
	return out, nil
}

// AddTorrent 调用 torrent-add 添加 .torrent (base64 metainfo) 或磁力/URL (filename)，准确识别 torrent-added 与 torrent-duplicate。
func (t *TransmissionClient) AddTorrent(ctx context.Context, opts AddOptions) (*AddResult, error) {
	args := map[string]any{}
	if savePath := firstNonEmpty(opts.SavePath, t.cfg.SavePath); savePath != "" {
		args["download-dir"] = savePath
	}
	if opts.Paused {
		args["paused"] = true
	}
	tags := NormalizeTags(opts.Tags)
	if len(tags) > 0 {
		args["labels"] = tags
	}
	if opts.Cookie != "" {
		args["cookies"] = opts.Cookie
	}

	switch {
	case len(opts.TorrentBytes) > 0 && !bytes.HasPrefix(bytes.ToLower(bytes.TrimSpace(opts.TorrentBytes)), []byte("magnet:")):
		args["metainfo"] = base64.StdEncoding.EncodeToString(opts.TorrentBytes)
	case len(opts.TorrentBytes) > 0:
		args["filename"] = strings.TrimSpace(string(opts.TorrentBytes))
	case strings.TrimSpace(opts.Magnet) != "" || strings.TrimSpace(opts.URL) != "":
		args["filename"] = firstNonEmpty(opts.Magnet, opts.URL)
	default:
		return nil, &DriverError{Driver: TypeTransmission, Message: "缺少 torrent 字节、磁力或下载 URL"}
	}

	var resp struct {
		TorrentAdded     *trAddRecord `json:"torrent-added"`
		TorrentDuplicate *trAddRecord `json:"torrent-duplicate"`
	}
	if err := t.callRPC(ctx, "torrent-add", args, &resp); err != nil {
		return nil, err
	}
	if resp.TorrentAdded != nil {
		hash := NormalizeHash(resp.TorrentAdded.HashString)
		// Transmission 3.x (RPC < 17) 的 torrent-add 会忽略 labels 参数，需显式补调 SetTorrentTags 写入标签
		if hash != "" && len(tags) > 0 {
			ver, known := t.getRPCVersion(ctx)
			if !known || ver < 17 {
				if err := t.SetTorrentTags(ctx, []string{hash}, tags, true); err != nil {
					return nil, err
				}
			}
		}
		return &AddResult{
			Hash:          hash,
			Name:          resp.TorrentAdded.Name,
			AlreadyExists: false,
		}, nil
	}
	if resp.TorrentDuplicate != nil {
		return &AddResult{
			Hash:          NormalizeHash(resp.TorrentDuplicate.HashString),
			Name:          resp.TorrentDuplicate.Name,
			AlreadyExists: true,
		}, nil
	}
	return nil, &DriverError{Driver: TypeTransmission, Message: "torrent-add 响应缺少任务信息"}
}

type trAddRecord struct {
	ID         int    `json:"id"`
	Name       string `json:"name"`
	HashString string `json:"hashString"`
}

// StartTorrents 启动指定种子。
func (t *TransmissionClient) StartTorrents(ctx context.Context, hashes []string) error {
	clean := normalizeHashes(hashes)
	if len(clean) == 0 {
		return nil
	}
	return t.callRPC(ctx, "torrent-start", map[string]any{"ids": clean}, nil)
}

// StopTorrents 停止指定种子。
func (t *TransmissionClient) StopTorrents(ctx context.Context, hashes []string) error {
	clean := normalizeHashes(hashes)
	if len(clean) == 0 {
		return nil
	}
	return t.callRPC(ctx, "torrent-stop", map[string]any{"ids": clean}, nil)
}

// RemoveTorrents 移除指定种子（支持 delete-local-data 与 DownloadRoot 边界内的空目录清理）。
func (t *TransmissionClient) RemoveTorrents(ctx context.Context, hashes []string, deleteFiles bool) (*DeleteResult, error) {
	clean := normalizeHashes(hashes)
	if len(clean) == 0 {
		return &DeleteResult{}, nil
	}
	var cleanupDirs []string
	if deleteFiles && strings.TrimSpace(t.cfg.DownloadRoot) != "" {
		if items, err := t.ListTorrents(ctx, ListFilter{Hashes: clean}); err == nil {
			for _, it := range items {
				cleanupDirs = append(cleanupDirs, collectCleanupCandidates(it.ContentPath, it.SavePath, t.cfg.PathMappings)...)
			}
		}
	}
	if err := t.callRPC(ctx, "torrent-remove", map[string]any{
		"ids":               clean,
		"delete-local-data": deleteFiles,
	}, nil); err != nil {
		return nil, err
	}
	removedDirs := 0
	if deleteFiles && len(cleanupDirs) > 0 && strings.TrimSpace(t.cfg.DownloadRoot) != "" {
		removedDirs = CleanupEmptyDirTree(cleanupDirs, t.cfg.DownloadRoot)
	}
	return &DeleteResult{
		DeletedCount: len(clean),
		RemovedDirs:  removedDirs,
	}, nil
}

// SetTorrentTags 设置种子标签（appendMode=true 自动保留已有标签合并，false 覆盖设置）。
func (t *TransmissionClient) SetTorrentTags(ctx context.Context, hashes []string, tags []string, appendMode bool) error {
	clean := normalizeHashes(hashes)
	if len(clean) == 0 {
		return nil
	}
	newTags := NormalizeTags(tags)
	if newTags == nil {
		newTags = []string{}
	}
	if !appendMode {
		return t.callRPC(ctx, "torrent-set", map[string]any{
			"ids":    clean,
			"labels": newTags,
		}, nil)
	}

	existing, err := t.ListTorrents(ctx, ListFilter{Hashes: clean})
	if err != nil {
		return err
	}
	existingByHash := make(map[string][]string, len(existing))
	for _, it := range existing {
		existingByHash[it.Hash] = it.Tags
	}
	for _, h := range clean {
		merged := NormalizeTags(append(append([]string{}, existingByHash[h]...), newTags...))
		if merged == nil {
			merged = []string{}
		}
		if err := t.callRPC(ctx, "torrent-set", map[string]any{
			"ids":    []string{h},
			"labels": merged,
		}, nil); err != nil {
			return err
		}
	}
	return nil
}

// SetTorrentCategory Transmission 无独立分类概念，以追加标签的方式实现兼容语义。
func (t *TransmissionClient) SetTorrentCategory(ctx context.Context, hashes []string, category string) error {
	cat := strings.TrimSpace(category)
	if cat == "" {
		return nil
	}
	return t.SetTorrentTags(ctx, hashes, []string{cat}, true)
}

// SetSpeedLimit 调用 session-set 设置全局下载/上传限速（KB/s；0 表示取消限速）。
func (t *TransmissionClient) SetSpeedLimit(ctx context.Context, limit SpeedLimit) error {
	args := map[string]any{}
	if limit.DownloadKBps != nil {
		if *limit.DownloadKBps <= 0 {
			args["speed-limit-down-enabled"] = false
		} else {
			args["speed-limit-down-enabled"] = true
			args["speed-limit-down"] = *limit.DownloadKBps
		}
	}
	if limit.UploadKBps != nil {
		if *limit.UploadKBps <= 0 {
			args["speed-limit-up-enabled"] = false
		} else {
			args["speed-limit-up-enabled"] = true
			args["speed-limit-up"] = *limit.UploadKBps
		}
	}
	if len(args) == 0 {
		return nil
	}
	return t.callRPC(ctx, "session-set", args, nil)
}

// GetTransferStats 调用 session-stats 获取全局传输速率与累计统计，并附加 15s 缓存的 free-space 探测。
func (t *TransmissionClient) GetTransferStats(ctx context.Context) (*TransferStats, error) {
	var resp struct {
		DownloadSpeed   int64 `json:"downloadSpeed"`
		UploadSpeed     int64 `json:"uploadSpeed"`
		CumulativeStats struct {
			DownloadedBytes int64 `json:"downloadedBytes"`
			UploadedBytes   int64 `json:"uploadedBytes"`
		} `json:"cumulative-stats"`
	}
	if err := t.callRPC(ctx, "session-stats", nil, &resp); err != nil {
		return nil, err
	}
	freeSpace, hasFreeSpace := t.fetchFreeSpace(ctx)
	return &TransferStats{
		DownloadSpeed: resp.DownloadSpeed,
		UploadSpeed:   resp.UploadSpeed,
		DownloadData:  resp.CumulativeStats.DownloadedBytes,
		UploadData:    resp.CumulativeStats.UploadedBytes,
		FreeSpace:     freeSpace,
		HasFreeSpace:  hasFreeSpace,
	}, nil
}

const transmissionFreeSpaceCacheTTL = 15 * time.Second

func (t *TransmissionClient) fetchFreeSpace(ctx context.Context) (int64, bool) {
	t.mu.RLock()
	cached, known, cachedAt := t.freeSpaceCached, t.freeSpaceKnown, t.freeSpaceCachedAt
	t.mu.RUnlock()
	if known && time.Since(cachedAt) < transmissionFreeSpaceCacheTTL {
		return cached, true
	}

	var sess struct {
		DownloadDir string `json:"download-dir"`
	}
	if err := t.callRPC(ctx, "session-get", map[string]any{"fields": []string{"download-dir"}}, &sess); err != nil || strings.TrimSpace(sess.DownloadDir) == "" {
		if known {
			return cached, true
		}
		return 0, false
	}
	var fs struct {
		SizeBytes *int64 `json:"size-bytes"`
	}
	if err := t.callRPC(ctx, "free-space", map[string]any{"path": strings.TrimSpace(sess.DownloadDir)}, &fs); err != nil || fs.SizeBytes == nil || *fs.SizeBytes < 0 {
		if known {
			return cached, true
		}
		return 0, false
	}
	t.mu.Lock()
	t.freeSpaceCached = *fs.SizeBytes
	t.freeSpaceKnown = true
	t.freeSpaceCachedAt = time.Now()
	t.mu.Unlock()
	return *fs.SizeBytes, true
}

// GetTorrentFiles 获取指定种子文件列表。
func (t *TransmissionClient) GetTorrentFiles(ctx context.Context, hash string) ([]TorrentFile, error) {
	nh := NormalizeHash(hash)
	if nh == "" {
		return nil, &DriverError{Driver: TypeTransmission, Message: "缺少种子 hash"}
	}
	var resp struct {
		Torrents []struct {
			Files []struct {
				Name           string `json:"name"`
				Length         int64  `json:"length"`
				BytesCompleted int64  `json:"bytesCompleted"`
			} `json:"files"`
			FileStats []struct {
				Wanted   bool `json:"wanted"`
				Priority int  `json:"priority"`
			} `json:"fileStats"`
		} `json:"torrents"`
	}
	if err := t.callRPC(ctx, "torrent-get", map[string]any{
		"ids":    []string{nh},
		"fields": []string{"files", "fileStats"},
	}, &resp); err != nil {
		return nil, err
	}
	if len(resp.Torrents) == 0 {
		return nil, &DriverError{Driver: TypeTransmission, Message: "种子不存在: " + nh}
	}
	tr := resp.Torrents[0]
	out := make([]TorrentFile, 0, len(tr.Files))
	for i, f := range tr.Files {
		var pct float64
		if f.Length > 0 {
			pct = math.Round(float64(f.BytesCompleted)/float64(f.Length)*10000.0) / 100.0
		}
		wanted := true
		prio := 0
		if i < len(tr.FileStats) {
			wanted = tr.FileStats[i].Wanted
			prio = tr.FileStats[i].Priority
		}
		out = append(out, TorrentFile{
			Index:    i,
			Name:     f.Name,
			Size:     f.Length,
			Progress: pct,
			Priority: prio,
			Wanted:   wanted,
		})
	}
	return out, nil
}

// SetWantedFiles 设置要下载与不下载的文件索引（空数组绝不传给 Transmission，避免触发全选/全不选语义）。
func (t *TransmissionClient) SetWantedFiles(ctx context.Context, hash string, wantedIDs []int, unwantedIDs []int) error {
	nh := NormalizeHash(hash)
	if nh == "" {
		return &DriverError{Driver: TypeTransmission, Message: "缺少种子 hash"}
	}
	args := map[string]any{"ids": []string{nh}}
	if len(wantedIDs) > 0 {
		args["files-wanted"] = wantedIDs
	}
	if len(unwantedIDs) > 0 {
		args["files-unwanted"] = unwantedIDs
	}
	if len(args) == 1 {
		return nil
	}
	return t.callRPC(ctx, "torrent-set", args, nil)
}

// Reannounce 触发种子 Tracker 强制汇报。
func (t *TransmissionClient) Reannounce(ctx context.Context, hashes []string) error {
	clean := normalizeHashes(hashes)
	if len(clean) == 0 {
		return nil
	}
	return t.callRPC(ctx, "torrent-reannounce", map[string]any{"ids": clean}, nil)
}
