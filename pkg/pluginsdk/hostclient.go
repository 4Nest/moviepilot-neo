package pluginsdk

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// ErrForbidden 表示宿主拒绝了未声明或未获用户授权的能力调用。
var ErrForbidden = errors.New("宿主拒绝访问：插件未声明所需权限、尚未获用户授权或令牌无效")

// HostClient 封装插件通过 Unix Domain Socket + Scoped Token 访问宿主 /host/v1/* 受权能力的客户端。
// 插件进程严禁直接连接 SQLite / PostgreSQL，必须经由本客户端调用受权 API。
type HostClient struct {
	socketPath string
	token      string
	httpClient *http.Client
}

// NewHostClient 构造基于 Unix Domain Socket 的受权宿主客户端。
func NewHostClient(socketPath, token string) *HostClient {
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", socketPath)
		},
		MaxIdleConns:        16,
		MaxIdleConnsPerHost: 16,
		IdleConnTimeout:     60 * time.Second,
	}
	return &HostClient{
		socketPath: socketPath,
		token:      token,
		httpClient: &http.Client{
			Transport: transport,
			Timeout:   35 * time.Second,
		},
	}
}

func (c *HostClient) doJSON(ctx context.Context, method, path string, reqBody any, respOut any) error {
	return c.doJSONWithHeaders(ctx, method, path, nil, reqBody, respOut)
}

func (c *HostClient) doJSONWithHeaders(ctx context.Context, method, path string, headers map[string]string, reqBody any, respOut any) error {
	if c == nil || c.socketPath == "" {
		return errors.New("宿主客户端未初始化")
	}
	var bodyReader io.Reader
	if reqBody != nil {
		raw, err := json.Marshal(reqBody)
		if err != nil {
			return fmt.Errorf("编码请求体失败: %w", err)
		}
		bodyReader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://plugin-host"+path, bodyReader)
	if err != nil {
		return err
	}
	req.Header.Set(HeaderPluginToken, c.token)
	req.Header.Set(HeaderMPPluginToken, c.token)
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		if v != "" {
			req.Header.Set(k, v)
		}
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("调用宿主 %s %s 失败: %w", method, path, err)
	}
	defer resp.Body.Close()

	rawResp, err := io.ReadAll(io.LimitReader(resp.Body, 24<<20))
	if err != nil {
		return fmt.Errorf("读取宿主响应失败: %w", err)
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return fmt.Errorf("%w: %s", ErrForbidden, strings.TrimSpace(string(rawResp)))
	}
	if resp.StatusCode >= 400 {
		var apiErr APIResponse
		if json.Unmarshal(rawResp, &apiErr) == nil && apiErr.Message != "" {
			return fmt.Errorf("宿主返回错误 (%d): %s", resp.StatusCode, apiErr.Message)
		}
		return fmt.Errorf("宿主返回错误 (%d): %s", resp.StatusCode, strings.TrimSpace(string(rawResp)))
	}
	if respOut == nil || len(rawResp) == 0 {
		return nil
	}
	if err := json.Unmarshal(rawResp, respOut); err != nil {
		return fmt.Errorf("解码宿主响应 %s 失败: %w", path, err)
	}
	return nil
}

// ---------------- KV（强制绑定插件自身 storage_namespace） ----------------

// KVGet 读取自身 plugindata 命名空间下指定 key 的值并反序列化到 dst；不存在返回 found=false。
func (c *HostClient) KVGet(ctx context.Context, key string, dst any) (bool, error) {
	var raw struct {
		Found bool            `json:"found"`
		Value json.RawMessage `json:"value"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/host/v1/kv/"+url.PathEscape(key), nil, &raw); err != nil {
		return false, err
	}
	if !raw.Found || len(raw.Value) == 0 || string(raw.Value) == "null" {
		return raw.Found, nil
	}
	if dst != nil {
		if err := json.Unmarshal(raw.Value, dst); err != nil {
			return true, fmt.Errorf("反序列化 KV(%s) 失败: %w", key, err)
		}
	}
	return true, nil
}

// KVSet 写入自身 plugindata 命名空间下的键值。
func (c *HostClient) KVSet(ctx context.Context, key string, value any) error {
	return c.doJSON(ctx, http.MethodPut, "/host/v1/kv/"+url.PathEscape(key), map[string]any{"value": value}, nil)
}

// KVDelete 删除自身 plugindata 命名空间下的指定 key。
func (c *HostClient) KVDelete(ctx context.Context, key string) error {
	return c.doJSON(ctx, http.MethodDelete, "/host/v1/kv/"+url.PathEscape(key), nil, nil)
}

// ---------------- 插件自身配置 ----------------

// ConfigGet 读取宿主保存的插件配置字典。
func (c *HostClient) ConfigGet(ctx context.Context) (map[string]any, error) {
	var out map[string]any
	if err := c.doJSON(ctx, http.MethodGet, "/host/v1/config", nil, &out); err != nil {
		return nil, err
	}
	if out == nil {
		out = map[string]any{}
	}
	return out, nil
}

// ConfigSave 保存插件配置到宿主持久化存储。
func (c *HostClient) ConfigSave(ctx context.Context, cfg map[string]any) error {
	return c.doJSON(ctx, http.MethodPut, "/host/v1/config", cfg, nil)
}

// ---------------- 下载器受权能力 ----------------

// ListDownloaders 采集所有 qBittorrent / Transmission 下载器快照。
func (c *HostClient) ListDownloaders(ctx context.Context) ([]DownloaderSnapshot, error) {
	var out struct {
		Downloaders []DownloaderSnapshot `json:"downloaders"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/host/v1/downloaders", nil, &out); err != nil {
		return nil, err
	}
	return out.Downloaders, nil
}

// DeleteTorrent 请求宿主删除指定下载器的指定种子。
func (c *HostClient) DeleteTorrent(ctx context.Context, req DeleteTorrentRequest) (bool, string, error) {
	var out DeleteTorrentResponse
	if err := c.doJSON(ctx, http.MethodPost, "/host/v1/downloaders/delete", req, &out); err != nil {
		return false, "", err
	}
	return out.Deleted, out.Message, nil
}

// ---------------- 整理与上云安全锁 / 游标历史 ----------------

// ListTransferSafetyItems 通过宿主单次 SQL 查询获取已整理且已上云安全记录列表。
func (c *HostClient) ListTransferSafetyItems(ctx context.Context) ([]TransferSafetyItem, error) {
	var out struct {
		Items []TransferSafetyItem `json:"items"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/host/v1/transfer/safety-index", nil, &out); err != nil {
		return nil, err
	}
	return out.Items, nil
}

// ListTransferHistorySince 按 since_id 游标增量拉取整理历史（用于重启后补拉丢弃的 transfer.complete 事件）。
func (c *HostClient) ListTransferHistorySince(ctx context.Context, sinceID int64, limit int) (*TransferHistoryPage, error) {
	q := url.Values{}
	if sinceID > 0 {
		q.Set("since_id", strconv.FormatInt(sinceID, 10))
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	path := "/host/v1/transfer/history"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	var out TransferHistoryPage
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ---------------- Emby 媒体服用户与刷新受权能力 ----------------

// ListEmbyServers 获取全部已配置 Emby 实例的用户与媒体库文件夹列表。
func (c *HostClient) ListEmbyServers(ctx context.Context) ([]EmbyServerInfo, error) {
	var out struct {
		Servers []EmbyServerInfo `json:"servers"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/host/v1/mediaserver/emby/servers", nil, &out); err != nil {
		return nil, err
	}
	return out.Servers, nil
}

// GetEmbyUser 查询指定 Emby 用户的完整详情与服务器媒体库列表。
func (c *HostClient) GetEmbyUser(ctx context.Context, server, userID string) (string, *EmbyUserSummary, []EmbyFolder, error) {
	q := url.Values{}
	q.Set("user_id", userID)
	if server != "" {
		q.Set("server", server)
	}
	var out struct {
		Server  string           `json:"server"`
		User    *EmbyUserSummary `json:"user"`
		Folders []EmbyFolder     `json:"folders"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/host/v1/mediaserver/emby/user?"+q.Encode(), nil, &out); err != nil {
		return "", nil, nil, err
	}
	return out.Server, out.User, out.Folders, nil
}

// CreateEmbyUser 在 Emby 服务器新建账号。
func (c *HostClient) CreateEmbyUser(ctx context.Context, req CreateEmbyUserRequest) (*CreateEmbyUserResponse, error) {
	var out CreateEmbyUserResponse
	if err := c.doJSON(ctx, http.MethodPost, "/host/v1/mediaserver/emby/user/create", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// UpdateEmbyUser 更新 Emby 用户（改名/改密/改 Policy）。
func (c *HostClient) UpdateEmbyUser(ctx context.Context, req UpdateEmbyUserRequest) (*APIResponse, error) {
	var out APIResponse
	if err := c.doJSON(ctx, http.MethodPost, "/host/v1/mediaserver/emby/user/update", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteEmbyUser 从指定 Emby 服务器删除账号。
func (c *HostClient) DeleteEmbyUser(ctx context.Context, server, userID string) (*APIResponse, error) {
	var out APIResponse
	if err := c.doJSON(ctx, http.MethodPost, "/host/v1/mediaserver/emby/user/delete", DeleteEmbyUserRequest{
		Server: server,
		UserID: userID,
	}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RefreshMediaServer 请求宿主刷新媒体服（by_path | item | library | scheduled_task）。
func (c *HostClient) RefreshMediaServer(ctx context.Context, req MediaServerRefreshRequest) (*MediaServerRefreshResponse, error) {
	var out MediaServerRefreshResponse
	if err := c.doJSON(ctx, http.MethodPost, "/host/v1/mediaserver/refresh", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ---------------- 本地 MP 用户受权能力 ----------------

// ListMPUsers 获取本地 MoviePilot 用户摘要列表。
func (c *HostClient) ListMPUsers(ctx context.Context) ([]MPUserSummary, error) {
	var out struct {
		Users []MPUserSummary `json:"users"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/host/v1/users", nil, &out); err != nil {
		return nil, err
	}
	return out.Users, nil
}

// SetMPUserStatus 启用或禁用本地非超管用户。
func (c *HostClient) SetMPUserStatus(ctx context.Context, username string, isActive bool) error {
	return c.doJSON(ctx, http.MethodPost, "/host/v1/users/status", SetMPUserStatusRequest{
		Username: username,
		IsActive: isActive,
	}, nil)
}

// RenameMPUserCascade 全表级联迁移本地用户名（user / subscribe / subscribehistory / userconfig）。
func (c *HostClient) RenameMPUserCascade(ctx context.Context, oldUsername, newUsername string) error {
	return c.doJSON(ctx, http.MethodPost, "/host/v1/users/rename", RenameMPUserRequest{
		OldUsername: oldUsername,
		NewUsername: newUsername,
	}, nil)
}

// DeleteMPUser 删除本地非超管用户及其 userconfig。
func (c *HostClient) DeleteMPUser(ctx context.Context, username string) error {
	return c.doJSON(ctx, http.MethodPost, "/host/v1/users/delete", DeleteMPUserRequest{
		Username: username,
	}, nil)
}

// ---------------- 订阅受权能力 ----------------

// ListSubscribes 查询全部或指定用户的订阅列表。
func (c *HostClient) ListSubscribes(ctx context.Context, username string) ([]SubscribeItem, error) {
	path := "/host/v1/subscribes"
	if username != "" {
		path += "?username=" + url.QueryEscape(username)
	}
	var out struct {
		Items []SubscribeItem `json:"items"`
	}
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return out.Items, nil
}

// UserHasSubscribe 检查指定用户是否已拥有同媒体/同季活跃订阅。
func (c *HostClient) UserHasSubscribe(ctx context.Context, req SubscribeExistsRequest) (bool, error) {
	var out struct {
		Exists bool `json:"exists"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/host/v1/subscribes/exists", req, &out); err != nil {
		return false, err
	}
	return out.Exists, nil
}

// AddSubscribe 请求宿主提交正式订阅（带 skip_intercept 避免二次拦截）。
func (c *HostClient) AddSubscribe(ctx context.Context, req AddSubscribeRequest) (*AddSubscribeResponse, error) {
	var out AddSubscribeResponse
	if err := c.doJSON(ctx, http.MethodPost, "/host/v1/subscribes/add", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// AddSubscribeHistory 将手动入库的求片归档至订阅历史。
func (c *HostClient) AddSubscribeHistory(ctx context.Context, req AddSubscribeRequest) error {
	return c.doJSON(ctx, http.MethodPost, "/host/v1/subscribes/history", req, nil)
}

// DeleteUserSubscribes 加锁清理指定用户的全部订阅（宿主同时负责广播 SubscribeDeleted）。
func (c *HostClient) DeleteUserSubscribes(ctx context.Context, username string) (*DeleteUserSubscribesResponse, error) {
	var out DeleteUserSubscribesResponse
	if err := c.doJSON(ctx, http.MethodPost, "/host/v1/subscribes/delete", DeleteUserSubscribesRequest{
		Username: username,
	}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ---------------- 通知与事件 ----------------

// SendMessage 经由宿主发送通知（支持 Telegram 海报 + 内联按钮并返回 message_id）。
func (c *HostClient) SendMessage(ctx context.Context, req NotifyMessageRequest) (*NotifySendResponse, error) {
	var out NotifySendResponse
	if err := c.doJSON(ctx, http.MethodPost, "/host/v1/notify/send", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// EditMessage 经由宿主原地编辑通知（如审批按钮点击后刷新状态并移除按钮）。
func (c *HostClient) EditMessage(ctx context.Context, req NotifyMessageRequest) error {
	return c.doJSON(ctx, http.MethodPost, "/host/v1/notify/edit", req, nil)
}

// CheckTGApprover 校验 Telegram 操作人是否具备管理员审批权限。
func (c *HostClient) CheckTGApprover(ctx context.Context, req CheckTGApproverRequest) (bool, error) {
	var out CheckTGApproverResponse
	if err := c.doJSON(ctx, http.MethodPost, "/host/v1/notify/tg-approvers", req, &out); err != nil {
		return false, err
	}
	return out.Authorized, nil
}

// EmitEvent 向宿主事件总线广播标准事件（如 subscribe.deleted）。
func (c *HostClient) EmitEvent(ctx context.Context, eventType string, payload map[string]any) error {
	return c.doJSON(ctx, http.MethodPost, "/host/v1/events/emit", PluginEvent{
		Type:    eventType,
		Payload: payload,
	}, nil)
}

// ---------------- 阶段 B：海拉鲁级能力桥客户端 ----------------

// ListDirectories 获取宿主已配置的下载/媒体库/STRM 目录映射。
func (c *HostClient) ListDirectories(ctx context.Context) ([]DirectoryMapping, error) {
	var out struct {
		Directories []DirectoryMapping `json:"directories"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/host/v1/directories", nil, &out); err != nil {
		return nil, err
	}
	return out.Directories, nil
}

// ListStorageFiles 列出已配置媒体库根目录下的文件（支持 local / u115 等存储）。
func (c *HostClient) ListStorageFiles(ctx context.Context, storage, dirPath string) ([]StorageEntry, error) {
	q := url.Values{}
	if storage != "" {
		q.Set("storage", storage)
	}
	if dirPath != "" {
		q.Set("path", dirPath)
	}
	var out struct {
		Entries []StorageEntry `json:"entries"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/host/v1/storage/list?"+q.Encode(), nil, &out); err != nil {
		return nil, err
	}
	return out.Entries, nil
}

// ReadStorageStream 流式读取媒体库文件（支持 Range 头）；调用方须负责关闭返回的 ReadCloser。
func (c *HostClient) ReadStorageStream(ctx context.Context, storage, filePath, pickCode, rangeHeader string) (*http.Response, error) {
	if c == nil || c.socketPath == "" {
		return nil, errors.New("宿主客户端未初始化")
	}
	q := url.Values{}
	if storage != "" {
		q.Set("storage", storage)
	}
	if filePath != "" {
		q.Set("path", filePath)
	}
	if pickCode != "" {
		q.Set("pick_code", pickCode)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://plugin-host/host/v1/storage/read?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set(HeaderPluginToken, c.token)
	req.Header.Set(HeaderMPPluginToken, c.token)
	if rangeHeader != "" {
		req.Header.Set("Range", rangeHeader)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("读取存储流失败: %w", err)
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		return nil, fmt.Errorf("%w: %s", ErrForbidden, strings.TrimSpace(string(raw)))
	}
	if resp.StatusCode >= 400 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		resp.Body.Close()
		return nil, fmt.Errorf("宿主返回错误 (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return resp, nil
}

// GetStorageReadURL 请求宿主为 115 等云端文件签发 5 分钟短时 Range 流 URL（经 Neo-Warp 转发，不含 115 Cookie）。
func (c *HostClient) GetStorageReadURL(ctx context.Context, storage, filePath, pickCode string) (*StorageReadURLResponse, error) {
	q := url.Values{}
	q.Set("mode", "url")
	if storage != "" {
		q.Set("storage", storage)
	}
	if filePath != "" {
		q.Set("path", filePath)
	}
	if pickCode != "" {
		q.Set("pick_code", pickCode)
	}
	var out StorageReadURLResponse
	if err := c.doJSON(ctx, http.MethodGet, "/host/v1/storage/read?"+q.Encode(), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// WriteStorageFile 向已配置媒体库根目录写回字幕、封面或 NFO（使用流式 Multipart 上传，避免 base64 膨胀；宿主强校验扩展名白名单、≤20MB 与根内路径）。
func (c *HostClient) WriteStorageFile(ctx context.Context, target, storage, destPath string, content []byte, overwrite bool) (*StorageWriteResponse, error) {
	if c == nil || c.socketPath == "" {
		return nil, errors.New("宿主客户端未初始化")
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("target", target)
	if storage != "" {
		_ = mw.WriteField("storage", storage)
	}
	_ = mw.WriteField("path", destPath)
	if overwrite {
		_ = mw.WriteField("overwrite", "true")
	}
	fw, err := mw.CreateFormFile("file", filepath.Base(destPath))
	if err != nil {
		return nil, err
	}
	if _, err := fw.Write(content); err != nil {
		return nil, err
	}
	if err := mw.Close(); err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://plugin-host/host/v1/storage/write", bytes.NewReader(buf.Bytes()))
	if err != nil {
		return nil, err
	}
	req.Header.Set(HeaderPluginToken, c.token)
	req.Header.Set(HeaderMPPluginToken, c.token)
	req.Header.Set("Content-Type", mw.FormDataContentType())

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("调用宿主 POST /host/v1/storage/write 失败: %w", err)
	}
	defer resp.Body.Close()

	rawResp, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("读取宿主响应失败: %w", err)
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, fmt.Errorf("%w: %s", ErrForbidden, strings.TrimSpace(string(rawResp)))
	}
	if resp.StatusCode >= 400 {
		var apiErr APIResponse
		if json.Unmarshal(rawResp, &apiErr) == nil && apiErr.Message != "" {
			return nil, fmt.Errorf("宿主返回错误 (%d): %s", resp.StatusCode, apiErr.Message)
		}
		return nil, fmt.Errorf("宿主返回错误 (%d): %s", resp.StatusCode, strings.TrimSpace(string(rawResp)))
	}
	var out StorageWriteResponse
	if err := json.Unmarshal(rawResp, &out); err != nil {
		return nil, fmt.Errorf("解码 storage/write 响应失败: %w", err)
	}
	return &out, nil
}

// RecognizeMedia 调用宿主 NeoLex v2 媒体识别引擎。
func (c *HostClient) RecognizeMedia(ctx context.Context, req MediaRecognizeRequest) (*MediaRecognizeResponse, error) {
	var out MediaRecognizeResponse
	if err := c.doJSON(ctx, http.MethodPost, "/host/v1/media/recognize", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetTMDBMetadata 查询复用宿主缓存与代理的 TMDB 元数据（mediaType 为 "movie" 或 "tv"）。
func (c *HostClient) GetTMDBMetadata(ctx context.Context, mediaType string, tmdbID int, language string) (*TMDBMetadataResponse, error) {
	path := fmt.Sprintf("/host/v1/metadata/tmdb/%s/%d", url.PathEscape(strings.TrimSpace(mediaType)), tmdbID)
	if strings.TrimSpace(language) != "" {
		path += "?language=" + url.QueryEscape(strings.TrimSpace(language))
	}
	var out TMDBMetadataResponse
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListSites 获取宿主脱敏站点列表（不含 Cookie、UA、Token、代理凭据）。
func (c *HostClient) ListSites(ctx context.Context) ([]SiteSummary, error) {
	var out struct {
		Sites []SiteSummary `json:"sites"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/host/v1/sites", nil, &out); err != nil {
		return nil, err
	}
	return out.Sites, nil
}

// CallPlugin 发起跨插件 RPC 调用（需声明并获授权 plugin:call:<target>，且目标插件 exports 导出该动作）。
// 若处于嵌套跨插件调用链路中，会自动沿用入站 CallDepth 以便宿主执行深度上限（4）拦截。
func (c *HostClient) CallPlugin(ctx context.Context, targetPluginID, action string, reqBody any, respOut any) error {
	cleanAction := strings.TrimPrefix(strings.TrimSpace(action), "/")
	path := fmt.Sprintf("/host/v1/plugins/%s/call/%s", url.PathEscape(strings.TrimSpace(targetPluginID)), cleanAction)
	headers := map[string]string{}
	if depth := CallDepthFromContext(ctx); depth > 0 {
		headers[HeaderCallDepth] = strconv.Itoa(depth)
	}
	return c.doJSONWithHeaders(ctx, http.MethodPost, path, headers, reqBody, respOut)
}
