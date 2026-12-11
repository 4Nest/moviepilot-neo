package pluginsdk

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ErrForbidden 表示宿主拒绝了未在 manifest.yaml 中声明权限的能力调用。
var ErrForbidden = errors.New("宿主拒绝访问：插件未声明所需权限或令牌无效")

// HostClient 封装插件通过 Unix Domain Socket + Scoped Token 访问宿主受权能力的客户端。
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
			Timeout:   30 * time.Second,
		},
	}
}

func (c *HostClient) doJSON(ctx context.Context, method, path string, reqBody any, respOut any) error {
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
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("调用宿主 %s %s 失败: %w", method, path, err)
	}
	defer resp.Body.Close()

	rawResp, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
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
	if err := c.doJSON(ctx, http.MethodGet, "/host/kv/"+url.PathEscape(key), nil, &raw); err != nil {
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
	return c.doJSON(ctx, http.MethodPut, "/host/kv/"+url.PathEscape(key), map[string]any{"value": value}, nil)
}

// KVDelete 删除自身 plugindata 命名空间下的指定 key。
func (c *HostClient) KVDelete(ctx context.Context, key string) error {
	return c.doJSON(ctx, http.MethodDelete, "/host/kv/"+url.PathEscape(key), nil, nil)
}

// ---------------- 插件自身配置 ----------------

// ConfigGet 读取宿主保存的插件配置字典。
func (c *HostClient) ConfigGet(ctx context.Context) (map[string]any, error) {
	var out map[string]any
	if err := c.doJSON(ctx, http.MethodGet, "/host/config", nil, &out); err != nil {
		return nil, err
	}
	if out == nil {
		out = map[string]any{}
	}
	return out, nil
}

// ConfigSave 保存插件配置到宿主持久化存储。
func (c *HostClient) ConfigSave(ctx context.Context, cfg map[string]any) error {
	return c.doJSON(ctx, http.MethodPut, "/host/config", cfg, nil)
}

// ---------------- 下载器受权能力 ----------------

// ListDownloaders 采集所有 qBittorrent / Transmission 下载器快照。
func (c *HostClient) ListDownloaders(ctx context.Context) ([]DownloaderSnapshot, error) {
	var out struct {
		Downloaders []DownloaderSnapshot `json:"downloaders"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/host/downloaders", nil, &out); err != nil {
		return nil, err
	}
	return out.Downloaders, nil
}

// DeleteTorrent 请求宿主删除指定下载器的指定种子。
func (c *HostClient) DeleteTorrent(ctx context.Context, req DeleteTorrentRequest) (bool, string, error) {
	var out DeleteTorrentResponse
	if err := c.doJSON(ctx, http.MethodPost, "/host/downloaders/delete", req, &out); err != nil {
		return false, "", err
	}
	return out.Deleted, out.Message, nil
}

// ---------------- 整理与上云安全锁 ----------------

// ListTransferSafetyItems 通过宿主单次 SQL 查询获取已整理且已上云安全记录列表。
func (c *HostClient) ListTransferSafetyItems(ctx context.Context) ([]TransferSafetyItem, error) {
	var out struct {
		Items []TransferSafetyItem `json:"items"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/host/transfer/safety-index", nil, &out); err != nil {
		return nil, err
	}
	return out.Items, nil
}

// ---------------- Emby 媒体服用户受权能力 ----------------

// ListEmbyServers 获取全部已配置 Emby 实例的用户与媒体库文件夹列表。
func (c *HostClient) ListEmbyServers(ctx context.Context) ([]EmbyServerInfo, error) {
	var out struct {
		Servers []EmbyServerInfo `json:"servers"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/host/mediaserver/emby/servers", nil, &out); err != nil {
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
	if err := c.doJSON(ctx, http.MethodGet, "/host/mediaserver/emby/user?"+q.Encode(), nil, &out); err != nil {
		return "", nil, nil, err
	}
	return out.Server, out.User, out.Folders, nil
}

// CreateEmbyUser 在 Emby 服务器新建账号。
func (c *HostClient) CreateEmbyUser(ctx context.Context, req CreateEmbyUserRequest) (*CreateEmbyUserResponse, error) {
	var out CreateEmbyUserResponse
	if err := c.doJSON(ctx, http.MethodPost, "/host/mediaserver/emby/user/create", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// UpdateEmbyUser 更新 Emby 用户（改名/改密/改 Policy）。
func (c *HostClient) UpdateEmbyUser(ctx context.Context, req UpdateEmbyUserRequest) (*APIResponse, error) {
	var out APIResponse
	if err := c.doJSON(ctx, http.MethodPost, "/host/mediaserver/emby/user/update", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteEmbyUser 从指定 Emby 服务器删除账号。
func (c *HostClient) DeleteEmbyUser(ctx context.Context, server, userID string) (*APIResponse, error) {
	var out APIResponse
	if err := c.doJSON(ctx, http.MethodPost, "/host/mediaserver/emby/user/delete", DeleteEmbyUserRequest{
		Server: server,
		UserID: userID,
	}, &out); err != nil {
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
	if err := c.doJSON(ctx, http.MethodGet, "/host/users", nil, &out); err != nil {
		return nil, err
	}
	return out.Users, nil
}

// SetMPUserStatus 启用或禁用本地非超管用户。
func (c *HostClient) SetMPUserStatus(ctx context.Context, username string, isActive bool) error {
	return c.doJSON(ctx, http.MethodPost, "/host/users/status", SetMPUserStatusRequest{
		Username: username,
		IsActive: isActive,
	}, nil)
}

// RenameMPUserCascade 全表级联迁移本地用户名（user / subscribe / subscribehistory / userconfig）。
func (c *HostClient) RenameMPUserCascade(ctx context.Context, oldUsername, newUsername string) error {
	return c.doJSON(ctx, http.MethodPost, "/host/users/rename", RenameMPUserRequest{
		OldUsername: oldUsername,
		NewUsername: newUsername,
	}, nil)
}

// DeleteMPUser 删除本地非超管用户及其 userconfig。
func (c *HostClient) DeleteMPUser(ctx context.Context, username string) error {
	return c.doJSON(ctx, http.MethodPost, "/host/users/delete", DeleteMPUserRequest{
		Username: username,
	}, nil)
}

// ---------------- 订阅受权能力 ----------------

// ListSubscribes 查询全部或指定用户的订阅列表。
func (c *HostClient) ListSubscribes(ctx context.Context, username string) ([]SubscribeItem, error) {
	path := "/host/subscribes"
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
	if err := c.doJSON(ctx, http.MethodPost, "/host/subscribes/exists", req, &out); err != nil {
		return false, err
	}
	return out.Exists, nil
}

// AddSubscribe 请求宿主提交正式订阅（带 skip_intercept 避免二次拦截）。
func (c *HostClient) AddSubscribe(ctx context.Context, req AddSubscribeRequest) (*AddSubscribeResponse, error) {
	var out AddSubscribeResponse
	if err := c.doJSON(ctx, http.MethodPost, "/host/subscribes/add", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// AddSubscribeHistory 将手动入库的求片归档至订阅历史。
func (c *HostClient) AddSubscribeHistory(ctx context.Context, req AddSubscribeRequest) error {
	return c.doJSON(ctx, http.MethodPost, "/host/subscribes/history", req, nil)
}

// DeleteUserSubscribes 加锁清理指定用户的全部订阅（宿主同时负责广播 SubscribeDeleted）。
func (c *HostClient) DeleteUserSubscribes(ctx context.Context, username string) (*DeleteUserSubscribesResponse, error) {
	var out DeleteUserSubscribesResponse
	if err := c.doJSON(ctx, http.MethodPost, "/host/subscribes/delete", DeleteUserSubscribesRequest{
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
	if err := c.doJSON(ctx, http.MethodPost, "/host/notify/send", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// EditMessage 经由宿主原地编辑通知（如审批按钮点击后刷新状态并移除按钮）。
func (c *HostClient) EditMessage(ctx context.Context, req NotifyMessageRequest) error {
	return c.doJSON(ctx, http.MethodPost, "/host/notify/edit", req, nil)
}

// CheckTGApprover 校验 Telegram 操作人是否具备管理员审批权限。
func (c *HostClient) CheckTGApprover(ctx context.Context, req CheckTGApproverRequest) (bool, error) {
	var out CheckTGApproverResponse
	if err := c.doJSON(ctx, http.MethodPost, "/host/notify/tg-approvers", req, &out); err != nil {
		return false, err
	}
	return out.Authorized, nil
}

// EmitEvent 向宿主事件总线广播标准事件（如 subscribe.deleted）。
func (c *HostClient) EmitEvent(ctx context.Context, eventType string, payload map[string]any) error {
	return c.doJSON(ctx, http.MethodPost, "/host/events/emit", PluginEvent{
		Type:    eventType,
		Payload: payload,
	}, nil)
}
