package pluginhost

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

const (
	// MaxStorageWriteBytes 限制插件通过 /host/v1/storage/write 写入的单文件大小上限（20 MB）。
	MaxStorageWriteBytes = 20 << 20
	// MaxCrossPluginCallDepth 限制跨插件 RPC 嵌套调用最大深度。
	MaxCrossPluginCallDepth = 4
	// CrossPluginCallTimeout 限制单次跨插件 RPC 调用超时上限。
	CrossPluginCallTimeout = 30 * time.Second
)

// allowedStorageWriteExts 严格限定 /host/v1/storage/write 允许写入的字幕/封面/NFO 扩展名白名单。
var allowedStorageWriteExts = map[string]struct{}{
	".srt":  {},
	".ass":  {},
	".ssa":  {},
	".vtt":  {},
	".sup":  {},
	".sub":  {},
	".idx":  {},
	".jpg":  {},
	".png":  {},
	".webp": {},
	".nfo":  {},
}

// memoryKVConfigStore 在未注入 DB 存储时提供线程安全的内存回退（便于单测与无状态演练）。
type memoryKVConfigStore struct {
	mu      sync.RWMutex
	kv      map[string]map[string]any
	configs map[string]map[string]any
	sysCfg  map[string]any
}

func newMemoryKVConfigStore() *memoryKVConfigStore {
	return &memoryKVConfigStore{
		kv:      make(map[string]map[string]any),
		configs: make(map[string]map[string]any),
		sysCfg:  make(map[string]any),
	}
}

func (m *memoryKVConfigStore) GetPluginData(pluginID, key string) (any, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	ns, ok := m.kv[pluginID]
	if !ok {
		return nil, false
	}
	v, exists := ns[key]
	return v, exists
}

func (m *memoryKVConfigStore) SetPluginData(pluginID, key string, value any) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.kv[pluginID] == nil {
		m.kv[pluginID] = make(map[string]any)
	}
	m.kv[pluginID][key] = value
}

func (m *memoryKVConfigStore) DeletePluginData(pluginID, key string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if ns, ok := m.kv[pluginID]; ok {
		delete(ns, key)
	}
}

func (m *memoryKVConfigStore) DeleteAllPluginData(pluginID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.kv, pluginID)
}

func (m *memoryKVConfigStore) GetPluginConfig(pluginID string) map[string]any {
	m.mu.RLock()
	defer m.mu.RUnlock()
	raw := m.configs[pluginID]
	if raw == nil {
		return map[string]any{}
	}
	cp := make(map[string]any, len(raw))
	for k, v := range raw {
		cp[k] = v
	}
	return cp
}

func (m *memoryKVConfigStore) SavePluginConfig(pluginID string, cfg map[string]any) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := make(map[string]any, len(cfg))
	for k, v := range cfg {
		cp[k] = v
	}
	m.configs[pluginID] = cp
}

func (m *memoryKVConfigStore) DeletePluginConfig(pluginID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.configs, pluginID)
}

func (m *memoryKVConfigStore) GetSystemConfig(key string) (any, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	v, ok := m.sysCfg[key]
	return v, ok
}

func (m *memoryKVConfigStore) SetSystemConfig(key string, val any) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sysCfg[key] = val
}

func (m *memoryKVConfigStore) DeleteSystemConfig(key string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.sysCfg, key)
}

// buildHostBridgeHandler 构建宿主侧 /host/v1/* 能力桥（A8 干净切换，不保留旧 /host/* 路径）。
func (m *Manager) buildHostBridgeHandler() http.Handler {
	mux := http.NewServeMux()

	// withAuth 严格执行 A4 权限交集校验：manifest.Permissions ∩ PluginGrants:<id>.Granted。
	withAuth := func(requiredPerm string, handler func(w http.ResponseWriter, r *http.Request, mp *managedPlugin)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			token := r.Header.Get(pluginsdk.HeaderPluginToken)
			if token == "" {
				token = r.Header.Get(pluginsdk.HeaderMPPluginToken)
			}
			mp := m.authenticateToken(token)
			if mp == nil {
				writeBridgeJSON(w, http.StatusUnauthorized, pluginsdk.APIResponse{
					Success: false,
					Message: "无效的插件 Scoped Token",
				})
				return
			}
			manifest := mp.getManifest()
			if requiredPerm != "" {
				if !manifest.HasPermission(requiredPerm) {
					m.logHost("WARN", "plugin:"+manifest.ID, "拦截未声明权限的能力调用", map[string]any{
						"required_perm": requiredPerm,
						"path":          r.URL.Path,
					})
					writeBridgeJSON(w, http.StatusForbidden, pluginsdk.APIResponse{
						Success: false,
						Message: "插件 " + manifest.ID + " 未在 manifest.yaml 中声明权限: " + requiredPerm,
					})
					return
				}
				if !m.isPermissionGranted(mp, requiredPerm) {
					m.logHost("WARN", "plugin:"+manifest.ID, "拦截未获用户授权的能力调用（待授权）", map[string]any{
						"required_perm": requiredPerm,
						"path":          r.URL.Path,
					})
					writeBridgeJSON(w, http.StatusForbidden, pluginsdk.APIResponse{
						Success: false,
						Message: "插件 " + manifest.ID + " 的权限 " + requiredPerm + " 尚未获得用户授权（待授权）",
					})
					return
				}
			}
			handler(w, r, mp)
		}
	}

	// ==================== 1. 插件自身命名空间 KV ====================
	mux.HandleFunc("/host/v1/kv/", func(w http.ResponseWriter, r *http.Request) {
		perm := pluginsdk.PermKVRead
		if r.Method == http.MethodPut || r.Method == http.MethodPost || r.Method == http.MethodDelete {
			perm = pluginsdk.PermKVWrite
		}
		withAuth(perm, func(w http.ResponseWriter, r *http.Request, mp *managedPlugin) {
			rawKey := strings.TrimPrefix(r.URL.Path, "/host/v1/kv/")
			key, err := url.PathUnescape(rawKey)
			if err != nil || strings.TrimSpace(key) == "" {
				writeBridgeJSON(w, http.StatusBadRequest, pluginsdk.APIResponse{Success: false, Message: "无效的 KV 键名"})
				return
			}
			ns := mp.getManifest().StorageNamespace
			switch r.Method {
			case http.MethodGet:
				val, found, err := m.getKV(r.Context(), ns, key)
				if err != nil {
					writeBridgeJSON(w, http.StatusInternalServerError, pluginsdk.APIResponse{Success: false, Message: err.Error()})
					return
				}
				writeBridgeJSON(w, http.StatusOK, map[string]any{
					"key":   key,
					"found": found,
					"value": val,
				})
			case http.MethodPut:
				var body struct {
					Value any `json:"value"`
				}
				if err := json.NewDecoder(io.LimitReader(r.Body, 8<<20)).Decode(&body); err != nil {
					writeBridgeJSON(w, http.StatusBadRequest, pluginsdk.APIResponse{Success: false, Message: err.Error()})
					return
				}
				if err := m.setKV(r.Context(), ns, key, body.Value); err != nil {
					writeBridgeJSON(w, http.StatusInternalServerError, pluginsdk.APIResponse{Success: false, Message: err.Error()})
					return
				}
				writeBridgeJSON(w, http.StatusOK, pluginsdk.APIResponse{Success: true})
			case http.MethodDelete:
				if err := m.deleteKV(r.Context(), ns, key); err != nil {
					writeBridgeJSON(w, http.StatusInternalServerError, pluginsdk.APIResponse{Success: false, Message: err.Error()})
					return
				}
				writeBridgeJSON(w, http.StatusOK, pluginsdk.APIResponse{Success: true})
			default:
				writeBridgeJSON(w, http.StatusMethodNotAllowed, pluginsdk.APIResponse{Success: false, Message: "method not allowed"})
			}
		})(w, r)
	})

	// ==================== 2. 插件自身配置读写 ====================
	mux.HandleFunc("/host/v1/config", func(w http.ResponseWriter, r *http.Request) {
		perm := pluginsdk.PermConfigRead
		if r.Method == http.MethodPut || r.Method == http.MethodPost {
			perm = pluginsdk.PermConfigWrite
		}
		withAuth(perm, func(w http.ResponseWriter, r *http.Request, mp *managedPlugin) {
			ns := mp.getManifest().StorageNamespace
			switch r.Method {
			case http.MethodGet:
				cfg, err := m.getConfig(r.Context(), ns)
				if err != nil {
					writeBridgeJSON(w, http.StatusInternalServerError, pluginsdk.APIResponse{Success: false, Message: err.Error()})
					return
				}
				writeBridgeJSON(w, http.StatusOK, cfg)
			case http.MethodPut:
				var cfg map[string]any
				if err := json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&cfg); err != nil {
					writeBridgeJSON(w, http.StatusBadRequest, pluginsdk.APIResponse{Success: false, Message: err.Error()})
					return
				}
				if err := m.saveConfig(r.Context(), ns, cfg); err != nil {
					writeBridgeJSON(w, http.StatusInternalServerError, pluginsdk.APIResponse{Success: false, Message: err.Error()})
					return
				}
				writeBridgeJSON(w, http.StatusOK, pluginsdk.APIResponse{Success: true})
			default:
				writeBridgeJSON(w, http.StatusMethodNotAllowed, pluginsdk.APIResponse{Success: false, Message: "method not allowed"})
			}
		})(w, r)
	})

	// ==================== 3. 下载器快照与删种 ====================
	mux.HandleFunc("/host/v1/downloaders", withAuth(pluginsdk.PermDownloaderRead, func(w http.ResponseWriter, r *http.Request, _ *managedPlugin) {
		if m.caps.Downloader == nil {
			writeBridgeJSON(w, http.StatusOK, map[string]any{"downloaders": []pluginsdk.DownloaderSnapshot{}})
			return
		}
		list, err := m.caps.Downloader.ListDownloaders(r.Context())
		if err != nil {
			writeBridgeJSON(w, http.StatusInternalServerError, pluginsdk.APIResponse{Success: false, Message: err.Error()})
			return
		}
		writeBridgeJSON(w, http.StatusOK, map[string]any{"downloaders": list})
	}))

	mux.HandleFunc("/host/v1/downloaders/delete", withAuth(pluginsdk.PermDownloaderWrite, func(w http.ResponseWriter, r *http.Request, _ *managedPlugin) {
		if m.caps.Downloader == nil {
			writeBridgeJSON(w, http.StatusServiceUnavailable, pluginsdk.APIResponse{Success: false, Message: "下载器网关未配置"})
			return
		}
		var req pluginsdk.DeleteTorrentRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
			writeBridgeJSON(w, http.StatusBadRequest, pluginsdk.APIResponse{Success: false, Message: err.Error()})
			return
		}
		ok, msg, err := m.caps.Downloader.DeleteTorrent(r.Context(), req)
		if err != nil {
			writeBridgeJSON(w, http.StatusInternalServerError, pluginsdk.APIResponse{Success: false, Message: err.Error()})
			return
		}
		writeBridgeJSON(w, http.StatusOK, pluginsdk.DeleteTorrentResponse{Deleted: ok, Message: msg})
	}))

	// ==================== 4. 整理安全索引 & 游标历史补偿 ====================
	mux.HandleFunc("/host/v1/transfer/safety-index", withAuth(pluginsdk.PermTransferRead, func(w http.ResponseWriter, r *http.Request, _ *managedPlugin) {
		if m.caps.TransferSafety == nil {
			writeBridgeJSON(w, http.StatusOK, map[string]any{"items": []pluginsdk.TransferSafetyItem{}})
			return
		}
		rawItems, err := m.caps.TransferSafety.ListSafeTransferredItems(r.Context())
		if err != nil {
			writeBridgeJSON(w, http.StatusInternalServerError, pluginsdk.APIResponse{Success: false, Message: err.Error()})
			return
		}
		safe := make([]pluginsdk.TransferSafetyItem, 0, len(rawItems))
		for _, it := range rawItems {
			if !it.Status {
				continue
			}
			if !strings.EqualFold(strings.TrimSpace(it.DestStorage), "u115") && !it.CloudUploaded {
				continue
			}
			safe = append(safe, it)
		}
		writeBridgeJSON(w, http.StatusOK, map[string]any{"items": safe})
	}))

	mux.HandleFunc("/host/v1/transfer/history", withAuth(pluginsdk.PermTransferRead, func(w http.ResponseWriter, r *http.Request, _ *managedPlugin) {
		if m.caps.TransferHistory == nil {
			writeBridgeJSON(w, http.StatusOK, pluginsdk.TransferHistoryPage{Items: []pluginsdk.TransferHistoryEntry{}})
			return
		}
		var sinceID int64
		if rawSince := strings.TrimSpace(r.URL.Query().Get("since_id")); rawSince != "" {
			v, err := strconv.ParseInt(rawSince, 10, 64)
			if err != nil || v < 0 {
				writeBridgeJSON(w, http.StatusBadRequest, pluginsdk.APIResponse{Success: false, Message: "since_id 必须为非负整数"})
				return
			}
			sinceID = v
		}
		limit := 50
		if rawLimit := strings.TrimSpace(r.URL.Query().Get("limit")); rawLimit != "" {
			v, err := strconv.Atoi(rawLimit)
			if err != nil || v <= 0 {
				writeBridgeJSON(w, http.StatusBadRequest, pluginsdk.APIResponse{Success: false, Message: "limit 必须为正整数"})
				return
			}
			if v > 200 {
				v = 200
			}
			limit = v
		}
		items, hasMore, err := m.caps.TransferHistory.ListTransferHistorySince(r.Context(), sinceID, limit)
		if err != nil {
			writeBridgeJSON(w, http.StatusInternalServerError, pluginsdk.APIResponse{Success: false, Message: err.Error()})
			return
		}
		if items == nil {
			items = []pluginsdk.TransferHistoryEntry{}
		}
		lastID := sinceID
		for _, it := range items {
			if it.ID > lastID {
				lastID = it.ID
			}
		}
		writeBridgeJSON(w, http.StatusOK, pluginsdk.TransferHistoryPage{
			Items:   items,
			LastID:  lastID,
			HasMore: hasMore,
		})
	}))

	// ==================== 5. Emby 媒体服用户 CRUD & 局部/任务刷新 ====================
	mux.HandleFunc("/host/v1/mediaserver/emby/servers", withAuth(pluginsdk.PermMediaServerRead, func(w http.ResponseWriter, r *http.Request, _ *managedPlugin) {
		if m.caps.EmbyUsers == nil {
			writeBridgeJSON(w, http.StatusOK, map[string]any{"servers": []pluginsdk.EmbyServerInfo{}})
			return
		}
		servers, err := m.caps.EmbyUsers.ListEmbyServers(r.Context())
		if err != nil {
			writeBridgeJSON(w, http.StatusInternalServerError, pluginsdk.APIResponse{Success: false, Message: err.Error()})
			return
		}
		writeBridgeJSON(w, http.StatusOK, map[string]any{"servers": servers})
	}))

	mux.HandleFunc("/host/v1/mediaserver/emby/user", withAuth(pluginsdk.PermMediaServerRead, func(w http.ResponseWriter, r *http.Request, _ *managedPlugin) {
		if m.caps.EmbyUsers == nil {
			writeBridgeJSON(w, http.StatusServiceUnavailable, pluginsdk.APIResponse{Success: false, Message: "媒体服网关未配置"})
			return
		}
		userID := strings.TrimSpace(r.URL.Query().Get("user_id"))
		server := strings.TrimSpace(r.URL.Query().Get("server"))
		resolved, user, folders, err := m.caps.EmbyUsers.GetEmbyUser(r.Context(), server, userID)
		if err != nil {
			writeBridgeJSON(w, http.StatusBadRequest, pluginsdk.APIResponse{Success: false, Message: err.Error()})
			return
		}
		writeBridgeJSON(w, http.StatusOK, map[string]any{
			"server":  resolved,
			"user":    user,
			"folders": folders,
		})
	}))

	mux.HandleFunc("/host/v1/mediaserver/emby/user/create", withAuth(pluginsdk.PermMediaServerWrite, func(w http.ResponseWriter, r *http.Request, _ *managedPlugin) {
		if m.caps.EmbyUsers == nil {
			writeBridgeJSON(w, http.StatusServiceUnavailable, pluginsdk.APIResponse{Success: false, Message: "媒体服网关未配置"})
			return
		}
		var req pluginsdk.CreateEmbyUserRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
			writeBridgeJSON(w, http.StatusBadRequest, pluginsdk.APIResponse{Success: false, Message: err.Error()})
			return
		}
		res, err := m.caps.EmbyUsers.CreateEmbyUser(r.Context(), req)
		if err != nil {
			writeBridgeJSON(w, http.StatusInternalServerError, pluginsdk.APIResponse{Success: false, Message: err.Error()})
			return
		}
		writeBridgeJSON(w, http.StatusOK, res)
	}))

	mux.HandleFunc("/host/v1/mediaserver/emby/user/update", withAuth(pluginsdk.PermMediaServerWrite, func(w http.ResponseWriter, r *http.Request, _ *managedPlugin) {
		if m.caps.EmbyUsers == nil {
			writeBridgeJSON(w, http.StatusServiceUnavailable, pluginsdk.APIResponse{Success: false, Message: "媒体服网关未配置"})
			return
		}
		var req pluginsdk.UpdateEmbyUserRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
			writeBridgeJSON(w, http.StatusBadRequest, pluginsdk.APIResponse{Success: false, Message: err.Error()})
			return
		}
		if err := m.caps.EmbyUsers.UpdateEmbyUser(r.Context(), req); err != nil {
			writeBridgeJSON(w, http.StatusOK, pluginsdk.APIResponse{Success: false, Message: err.Error()})
			return
		}
		writeBridgeJSON(w, http.StatusOK, pluginsdk.APIResponse{Success: true})
	}))

	mux.HandleFunc("/host/v1/mediaserver/emby/user/delete", withAuth(pluginsdk.PermMediaServerWrite, func(w http.ResponseWriter, r *http.Request, _ *managedPlugin) {
		if m.caps.EmbyUsers == nil {
			writeBridgeJSON(w, http.StatusServiceUnavailable, pluginsdk.APIResponse{Success: false, Message: "媒体服网关未配置"})
			return
		}
		var req pluginsdk.DeleteEmbyUserRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
			writeBridgeJSON(w, http.StatusBadRequest, pluginsdk.APIResponse{Success: false, Message: err.Error()})
			return
		}
		if err := m.caps.EmbyUsers.DeleteEmbyUser(r.Context(), req.Server, req.UserID); err != nil {
			writeBridgeJSON(w, http.StatusOK, pluginsdk.APIResponse{Success: false, Message: err.Error()})
			return
		}
		writeBridgeJSON(w, http.StatusOK, pluginsdk.APIResponse{Success: true})
	}))

	mux.HandleFunc("/host/v1/mediaserver/refresh", withAuth(pluginsdk.PermMediaServerWrite, func(w http.ResponseWriter, r *http.Request, _ *managedPlugin) {
		if r.Method != http.MethodPost {
			writeBridgeJSON(w, http.StatusMethodNotAllowed, pluginsdk.APIResponse{Success: false, Message: "method not allowed"})
			return
		}
		if m.caps.MediaServerRefresh == nil {
			writeBridgeJSON(w, http.StatusServiceUnavailable, pluginsdk.APIResponse{Success: false, Message: "媒体服刷新网关未配置"})
			return
		}
		var req pluginsdk.MediaServerRefreshRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
			writeBridgeJSON(w, http.StatusBadRequest, pluginsdk.APIResponse{Success: false, Message: err.Error()})
			return
		}
		req.Mode = strings.ToLower(strings.TrimSpace(req.Mode))
		switch req.Mode {
		case pluginsdk.RefreshModeByPath, pluginsdk.RefreshModeItem, pluginsdk.RefreshModeLibrary, pluginsdk.RefreshModeScheduledTask:
		default:
			writeBridgeJSON(w, http.StatusBadRequest, pluginsdk.APIResponse{Success: false, Message: "mode 仅支持 by_path、item、library 或 scheduled_task"})
			return
		}
		res, err := m.caps.MediaServerRefresh.Refresh(r.Context(), req)
		if err != nil {
			writeBridgeJSON(w, http.StatusInternalServerError, pluginsdk.APIResponse{Success: false, Message: err.Error()})
			return
		}
		if res == nil {
			res = &pluginsdk.MediaServerRefreshResponse{Success: true, Server: req.Server, Mode: req.Mode}
		}
		writeBridgeJSON(w, http.StatusOK, res)
	}))

	// ==================== 6. 本地 MP 用户 ====================
	mux.HandleFunc("/host/v1/users", withAuth(pluginsdk.PermUserRead, func(w http.ResponseWriter, r *http.Request, _ *managedPlugin) {
		if m.caps.LocalUsers == nil {
			writeBridgeJSON(w, http.StatusOK, map[string]any{"users": []pluginsdk.MPUserSummary{}})
			return
		}
		users, err := m.caps.LocalUsers.ListMPUsers(r.Context())
		if err != nil {
			writeBridgeJSON(w, http.StatusInternalServerError, pluginsdk.APIResponse{Success: false, Message: err.Error()})
			return
		}
		writeBridgeJSON(w, http.StatusOK, map[string]any{"users": users})
	}))

	mux.HandleFunc("/host/v1/users/status", withAuth(pluginsdk.PermUserWrite, func(w http.ResponseWriter, r *http.Request, _ *managedPlugin) {
		if m.caps.LocalUsers == nil {
			writeBridgeJSON(w, http.StatusServiceUnavailable, pluginsdk.APIResponse{Success: false, Message: "用户网关未配置"})
			return
		}
		var req pluginsdk.SetMPUserStatusRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
			writeBridgeJSON(w, http.StatusBadRequest, pluginsdk.APIResponse{Success: false, Message: err.Error()})
			return
		}
		if strings.TrimSpace(req.Username) == m.cfg.Superuser {
			writeBridgeJSON(w, http.StatusForbidden, pluginsdk.APIResponse{Success: false, Message: "不允许修改超级管理员状态"})
			return
		}
		if err := m.caps.LocalUsers.SetMPUserStatus(r.Context(), req.Username, req.IsActive); err != nil {
			writeBridgeJSON(w, http.StatusBadRequest, pluginsdk.APIResponse{Success: false, Message: err.Error()})
			return
		}
		writeBridgeJSON(w, http.StatusOK, pluginsdk.APIResponse{Success: true})
	}))

	mux.HandleFunc("/host/v1/users/rename", withAuth(pluginsdk.PermUserWrite, func(w http.ResponseWriter, r *http.Request, _ *managedPlugin) {
		if m.caps.LocalUsers == nil {
			writeBridgeJSON(w, http.StatusServiceUnavailable, pluginsdk.APIResponse{Success: false, Message: "用户网关未配置"})
			return
		}
		var req pluginsdk.RenameMPUserRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
			writeBridgeJSON(w, http.StatusBadRequest, pluginsdk.APIResponse{Success: false, Message: err.Error()})
			return
		}
		if req.OldUsername == m.cfg.Superuser || req.NewUsername == m.cfg.Superuser {
			writeBridgeJSON(w, http.StatusForbidden, pluginsdk.APIResponse{Success: false, Message: "不允许对超级管理员执行改名迁移"})
			return
		}
		if err := m.caps.LocalUsers.RenameMPUserCascade(r.Context(), req.OldUsername, req.NewUsername); err != nil {
			writeBridgeJSON(w, http.StatusInternalServerError, pluginsdk.APIResponse{Success: false, Message: err.Error()})
			return
		}
		writeBridgeJSON(w, http.StatusOK, pluginsdk.APIResponse{Success: true})
	}))

	mux.HandleFunc("/host/v1/users/delete", withAuth(pluginsdk.PermUserWrite, func(w http.ResponseWriter, r *http.Request, _ *managedPlugin) {
		if m.caps.LocalUsers == nil {
			writeBridgeJSON(w, http.StatusServiceUnavailable, pluginsdk.APIResponse{Success: false, Message: "用户网关未配置"})
			return
		}
		var req pluginsdk.DeleteMPUserRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
			writeBridgeJSON(w, http.StatusBadRequest, pluginsdk.APIResponse{Success: false, Message: err.Error()})
			return
		}
		if strings.TrimSpace(req.Username) == m.cfg.Superuser {
			writeBridgeJSON(w, http.StatusForbidden, pluginsdk.APIResponse{Success: false, Message: "不允许删除超级管理员"})
			return
		}
		if err := m.caps.LocalUsers.DeleteMPUser(r.Context(), req.Username); err != nil {
			writeBridgeJSON(w, http.StatusInternalServerError, pluginsdk.APIResponse{Success: false, Message: err.Error()})
			return
		}
		writeBridgeJSON(w, http.StatusOK, pluginsdk.APIResponse{Success: true})
	}))

	// ==================== 7. 订阅管理 ====================
	mux.HandleFunc("/host/v1/subscribes", withAuth(pluginsdk.PermSubscribeRead, func(w http.ResponseWriter, r *http.Request, _ *managedPlugin) {
		if m.caps.Subscribes == nil {
			writeBridgeJSON(w, http.StatusOK, map[string]any{"items": []pluginsdk.SubscribeItem{}})
			return
		}
		username := strings.TrimSpace(r.URL.Query().Get("username"))
		items, err := m.caps.Subscribes.ListSubscribes(r.Context(), username)
		if err != nil {
			writeBridgeJSON(w, http.StatusInternalServerError, pluginsdk.APIResponse{Success: false, Message: err.Error()})
			return
		}
		writeBridgeJSON(w, http.StatusOK, map[string]any{"items": items})
	}))

	mux.HandleFunc("/host/v1/subscribes/exists", withAuth(pluginsdk.PermSubscribeRead, func(w http.ResponseWriter, r *http.Request, _ *managedPlugin) {
		if m.caps.Subscribes == nil {
			writeBridgeJSON(w, http.StatusOK, map[string]any{"exists": false})
			return
		}
		var req pluginsdk.SubscribeExistsRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
			writeBridgeJSON(w, http.StatusBadRequest, pluginsdk.APIResponse{Success: false, Message: err.Error()})
			return
		}
		exists, err := m.caps.Subscribes.UserHasSubscribe(r.Context(), req)
		if err != nil {
			writeBridgeJSON(w, http.StatusInternalServerError, pluginsdk.APIResponse{Success: false, Message: err.Error()})
			return
		}
		writeBridgeJSON(w, http.StatusOK, map[string]any{"exists": exists})
	}))

	mux.HandleFunc("/host/v1/subscribes/add", withAuth(pluginsdk.PermSubscribeWrite, func(w http.ResponseWriter, r *http.Request, _ *managedPlugin) {
		if m.caps.Subscribes == nil {
			writeBridgeJSON(w, http.StatusServiceUnavailable, pluginsdk.APIResponse{Success: false, Message: "订阅网关未配置"})
			return
		}
		var req pluginsdk.AddSubscribeRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(&req); err != nil {
			writeBridgeJSON(w, http.StatusBadRequest, pluginsdk.APIResponse{Success: false, Message: err.Error()})
			return
		}
		res, err := m.caps.Subscribes.AddSubscribe(r.Context(), req)
		if err != nil {
			writeBridgeJSON(w, http.StatusOK, pluginsdk.AddSubscribeResponse{Success: false, Message: err.Error()})
			return
		}
		writeBridgeJSON(w, http.StatusOK, res)
	}))

	mux.HandleFunc("/host/v1/subscribes/history", withAuth(pluginsdk.PermSubscribeWrite, func(w http.ResponseWriter, r *http.Request, _ *managedPlugin) {
		if m.caps.Subscribes == nil {
			writeBridgeJSON(w, http.StatusServiceUnavailable, pluginsdk.APIResponse{Success: false, Message: "订阅网关未配置"})
			return
		}
		var req pluginsdk.AddSubscribeRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(&req); err != nil {
			writeBridgeJSON(w, http.StatusBadRequest, pluginsdk.APIResponse{Success: false, Message: err.Error()})
			return
		}
		if err := m.caps.Subscribes.AddSubscribeHistory(r.Context(), req); err != nil {
			writeBridgeJSON(w, http.StatusInternalServerError, pluginsdk.APIResponse{Success: false, Message: err.Error()})
			return
		}
		writeBridgeJSON(w, http.StatusOK, pluginsdk.APIResponse{Success: true})
	}))

	mux.HandleFunc("/host/v1/subscribes/delete", withAuth(pluginsdk.PermSubscribeWrite, func(w http.ResponseWriter, r *http.Request, _ *managedPlugin) {
		if m.caps.Subscribes == nil {
			writeBridgeJSON(w, http.StatusServiceUnavailable, pluginsdk.APIResponse{Success: false, Message: "订阅网关未配置"})
			return
		}
		var req pluginsdk.DeleteUserSubscribesRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
			writeBridgeJSON(w, http.StatusBadRequest, pluginsdk.APIResponse{Success: false, Message: err.Error()})
			return
		}
		res, err := m.caps.Subscribes.DeleteUserSubscribes(r.Context(), req.Username)
		if err != nil {
			writeBridgeJSON(w, http.StatusInternalServerError, pluginsdk.APIResponse{Success: false, Message: err.Error()})
			return
		}
		writeBridgeJSON(w, http.StatusOK, res)
	}))

	// ==================== 8. 通知与事件发布 ====================
	mux.HandleFunc("/host/v1/notify/send", withAuth(pluginsdk.PermNotifySend, func(w http.ResponseWriter, r *http.Request, _ *managedPlugin) {
		if m.caps.Notify == nil {
			writeBridgeJSON(w, http.StatusOK, pluginsdk.NotifySendResponse{Success: false, Message: "通知网关未配置"})
			return
		}
		var req pluginsdk.NotifyMessageRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(&req); err != nil {
			writeBridgeJSON(w, http.StatusBadRequest, pluginsdk.APIResponse{Success: false, Message: err.Error()})
			return
		}
		res, err := m.caps.Notify.SendMessage(r.Context(), req)
		if err != nil {
			writeBridgeJSON(w, http.StatusOK, pluginsdk.NotifySendResponse{Success: false, Message: err.Error()})
			return
		}
		writeBridgeJSON(w, http.StatusOK, res)
	}))

	mux.HandleFunc("/host/v1/notify/edit", withAuth(pluginsdk.PermNotifySend, func(w http.ResponseWriter, r *http.Request, _ *managedPlugin) {
		if m.caps.Notify == nil {
			writeBridgeJSON(w, http.StatusOK, pluginsdk.APIResponse{Success: false, Message: "通知网关未配置"})
			return
		}
		var req pluginsdk.NotifyMessageRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(&req); err != nil {
			writeBridgeJSON(w, http.StatusBadRequest, pluginsdk.APIResponse{Success: false, Message: err.Error()})
			return
		}
		if err := m.caps.Notify.EditMessage(r.Context(), req); err != nil {
			writeBridgeJSON(w, http.StatusOK, pluginsdk.APIResponse{Success: false, Message: err.Error()})
			return
		}
		writeBridgeJSON(w, http.StatusOK, pluginsdk.APIResponse{Success: true})
	}))

	mux.HandleFunc("/host/v1/notify/tg-approvers", withAuth(pluginsdk.PermNotifySend, func(w http.ResponseWriter, r *http.Request, _ *managedPlugin) {
		if m.caps.Notify == nil {
			writeBridgeJSON(w, http.StatusOK, pluginsdk.CheckTGApproverResponse{Authorized: false})
			return
		}
		var req pluginsdk.CheckTGApproverRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
			writeBridgeJSON(w, http.StatusBadRequest, pluginsdk.APIResponse{Success: false, Message: err.Error()})
			return
		}
		ok, err := m.caps.Notify.CheckTGApprover(r.Context(), req)
		if err != nil {
			writeBridgeJSON(w, http.StatusOK, pluginsdk.CheckTGApproverResponse{Authorized: false})
			return
		}
		writeBridgeJSON(w, http.StatusOK, pluginsdk.CheckTGApproverResponse{Authorized: ok})
	}))

	mux.HandleFunc("/host/v1/events/emit", withAuth(pluginsdk.PermEventEmit, func(w http.ResponseWriter, r *http.Request, mp *managedPlugin) {
		var ev pluginsdk.PluginEvent
		if err := json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(&ev); err != nil {
			writeBridgeJSON(w, http.StatusBadRequest, pluginsdk.APIResponse{Success: false, Message: err.Error()})
			return
		}
		if m.caps.Events != nil && strings.TrimSpace(ev.Type) != "" {
			m.caps.Events.Publish(r.Context(), domain.EventType(ev.Type), ev.Payload)
		}
		m.logHost("DEBUG", "plugin:"+mp.getManifest().ID, "插件发布事件", map[string]any{"event_type": ev.Type})
		writeBridgeJSON(w, http.StatusOK, pluginsdk.APIResponse{Success: true})
	}))

	// ==================== 9. 阶段 B：目录与存储受控读写 ====================
	mux.HandleFunc("/host/v1/directories", withAuth(pluginsdk.PermStorageRead, func(w http.ResponseWriter, r *http.Request, _ *managedPlugin) {
		dirs, err := m.listConfiguredDirectories(r.Context())
		if err != nil {
			writeBridgeJSON(w, http.StatusInternalServerError, pluginsdk.APIResponse{Success: false, Message: err.Error()})
			return
		}
		writeBridgeJSON(w, http.StatusOK, map[string]any{"directories": dirs})
	}))

	mux.HandleFunc("/host/v1/storage/list", withAuth(pluginsdk.PermStorageRead, func(w http.ResponseWriter, r *http.Request, _ *managedPlugin) {
		storage := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("storage")))
		if storage == "" {
			storage = "local"
		}
		reqPath := strings.TrimSpace(r.URL.Query().Get("path"))
		if err := rejectUnsafePath(reqPath); err != nil {
			writeBridgeJSON(w, http.StatusForbidden, pluginsdk.APIResponse{Success: false, Message: err.Error()})
			return
		}

		if storage == "local" {
			roots, err := m.collectAllowedRoots(r.Context(), "")
			if err != nil {
				writeBridgeJSON(w, http.StatusInternalServerError, pluginsdk.APIResponse{Success: false, Message: err.Error()})
				return
			}
			realPath, err := validatePathInAllowedRoots(reqPath, roots, true)
			if err != nil {
				writeBridgeJSON(w, http.StatusForbidden, pluginsdk.APIResponse{Success: false, Message: err.Error()})
				return
			}
			if m.caps.Storage != nil {
				entries, sErr := m.caps.Storage.ListFiles(r.Context(), storage, realPath)
				if sErr != nil {
					writeBridgeJSON(w, http.StatusInternalServerError, pluginsdk.APIResponse{Success: false, Message: sErr.Error()})
					return
				}
				writeBridgeJSON(w, http.StatusOK, map[string]any{"entries": entries})
				return
			}
			entries, lErr := listLocalDirectorySafe(realPath)
			if lErr != nil {
				writeBridgeJSON(w, http.StatusBadRequest, pluginsdk.APIResponse{Success: false, Message: lErr.Error()})
				return
			}
			writeBridgeJSON(w, http.StatusOK, map[string]any{"entries": entries})
			return
		}

		if m.caps.Storage == nil {
			writeBridgeJSON(w, http.StatusServiceUnavailable, pluginsdk.APIResponse{Success: false, Message: "存储网关未配置"})
			return
		}
		entries, err := m.caps.Storage.ListFiles(r.Context(), storage, reqPath)
		if err != nil {
			writeBridgeJSON(w, http.StatusInternalServerError, pluginsdk.APIResponse{Success: false, Message: err.Error()})
			return
		}
		writeBridgeJSON(w, http.StatusOK, map[string]any{"entries": entries})
	}))

	mux.HandleFunc("/host/v1/storage/read", withAuth(pluginsdk.PermStorageRead, func(w http.ResponseWriter, r *http.Request, _ *managedPlugin) {
		storage := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("storage")))
		if storage == "" {
			storage = "local"
		}
		reqPath := strings.TrimSpace(r.URL.Query().Get("path"))
		pickCode := strings.TrimSpace(r.URL.Query().Get("pick_code"))
		mode := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("mode")))
		if mode == "" {
			mode = "stream"
		}
		if reqPath != "" {
			if err := rejectUnsafePath(reqPath); err != nil {
				writeBridgeJSON(w, http.StatusForbidden, pluginsdk.APIResponse{Success: false, Message: err.Error()})
				return
			}
		}

		if storage == "local" {
			roots, err := m.collectAllowedRoots(r.Context(), "")
			if err != nil {
				writeBridgeJSON(w, http.StatusInternalServerError, pluginsdk.APIResponse{Success: false, Message: err.Error()})
				return
			}
			realPath, err := validatePathInAllowedRoots(reqPath, roots, true)
			if err != nil {
				writeBridgeJSON(w, http.StatusForbidden, pluginsdk.APIResponse{Success: false, Message: err.Error()})
				return
			}
			if m.caps.Storage == nil {
				f, oErr := os.Open(realPath)
				if oErr != nil {
					writeBridgeJSON(w, http.StatusNotFound, pluginsdk.APIResponse{Success: false, Message: oErr.Error()})
					return
				}
				defer f.Close()
				st, sErr := f.Stat()
				if sErr != nil || st.IsDir() {
					writeBridgeJSON(w, http.StatusBadRequest, pluginsdk.APIResponse{Success: false, Message: "目标不是普通文件"})
					return
				}
				http.ServeContent(w, r, st.Name(), st.ModTime(), f)
				return
			}
			reqPath = realPath
		}

		if m.caps.Storage == nil {
			writeBridgeJSON(w, http.StatusServiceUnavailable, pluginsdk.APIResponse{Success: false, Message: "存储网关未配置"})
			return
		}
		res, err := m.caps.Storage.OpenRead(r.Context(), StorageReadRequest{
			Storage:     storage,
			Path:        reqPath,
			PickCode:    pickCode,
			Mode:        mode,
			RangeHeader: r.Header.Get("Range"),
		})
		if err != nil {
			writeBridgeJSON(w, http.StatusBadRequest, pluginsdk.APIResponse{Success: false, Message: err.Error()})
			return
		}
		if res == nil {
			writeBridgeJSON(w, http.StatusNotFound, pluginsdk.APIResponse{Success: false, Message: "未找到目标文件"})
			return
		}
		if res.ShortURL != nil {
			writeBridgeJSON(w, http.StatusOK, res.ShortURL)
			return
		}
		if res.Stream == nil {
			writeBridgeJSON(w, http.StatusNotFound, pluginsdk.APIResponse{Success: false, Message: "文件流不可用"})
			return
		}
		defer res.Stream.Close()
		if rs, ok := res.Stream.(io.ReadSeeker); ok {
			mod := res.ModTime
			if mod.IsZero() {
				mod = time.Now()
			}
			name := res.Name
			if name == "" {
				name = filepath.Base(reqPath)
			}
			if res.ContentType != "" {
				w.Header().Set("Content-Type", res.ContentType)
			}
			http.ServeContent(w, r, name, mod, rs)
			return
		}
		if res.ContentType != "" {
			w.Header().Set("Content-Type", res.ContentType)
		} else {
			w.Header().Set("Content-Type", "application/octet-stream")
		}
		if res.ContentRange != "" {
			w.Header().Set("Content-Range", res.ContentRange)
		}
		if res.Size > 0 {
			w.Header().Set("Content-Length", strconv.FormatInt(res.Size, 10))
		}
		code := res.StatusCode
		if code == 0 {
			code = http.StatusOK
		}
		w.WriteHeader(code)
		_, _ = io.Copy(w, res.Stream)
	}))

	mux.HandleFunc("/host/v1/storage/write", withAuth(pluginsdk.PermStorageWrite, func(w http.ResponseWriter, r *http.Request, _ *managedPlugin) {
		if r.Method != http.MethodPost {
			writeBridgeJSON(w, http.StatusMethodNotAllowed, pluginsdk.APIResponse{Success: false, Message: "method not allowed"})
			return
		}
		target, storage, destPath, overwrite, data, statusCode, err := parseStorageWritePayload(r)
		if err != nil {
			writeBridgeJSON(w, statusCode, pluginsdk.APIResponse{Success: false, Message: err.Error()})
			return
		}
		if int64(len(data)) > MaxStorageWriteBytes {
			writeBridgeJSON(w, http.StatusRequestEntityTooLarge, pluginsdk.APIResponse{
				Success: false,
				Message: fmt.Sprintf("写入文件超过 20 MB 上限（实际 %d 字节）", len(data)),
			})
			return
		}

		// 安全约束 1：target 必须显式取值 library_local / strm_dir / cloud
		switch target {
		case pluginsdk.StorageWriteTargetLibraryLocal, pluginsdk.StorageWriteTargetStrmDir, pluginsdk.StorageWriteTargetCloud:
		default:
			writeBridgeJSON(w, http.StatusBadRequest, pluginsdk.APIResponse{Success: false, Message: "target 仅允许 library_local、strm_dir 或 cloud"})
			return
		}

		// 安全约束 2：拒绝路径穿越 ".."、NUL 字节与非绝对路径
		if err := rejectUnsafePath(destPath); err != nil {
			writeBridgeJSON(w, http.StatusForbidden, pluginsdk.APIResponse{Success: false, Message: err.Error()})
			return
		}
		if !strings.HasPrefix(destPath, "/") {
			writeBridgeJSON(w, http.StatusForbidden, pluginsdk.APIResponse{Success: false, Message: "写入目标路径必须为绝对路径"})
			return
		}

		// 安全约束 3：严格扩展名白名单校验（仅字幕、封面、NFO）
		ext := strings.ToLower(filepath.Ext(destPath))
		if _, ok := allowedStorageWriteExts[ext]; !ok {
			writeBridgeJSON(w, http.StatusForbidden, pluginsdk.APIResponse{
				Success: false,
				Message: fmt.Sprintf("安全拦截：不允许写入扩展名 %q（仅允许 .srt .ass .ssa .vtt .sup .sub .idx .jpg .png .webp .nfo）", ext),
			})
			return
		}

		// 安全约束 4：本地与 STRM 目录必须在已配置媒体库根目录之内（防符号链接逃逸）
		cleanTargetPath := destPath
		if target == pluginsdk.StorageWriteTargetLibraryLocal || target == pluginsdk.StorageWriteTargetStrmDir {
			roots, rErr := m.collectAllowedRoots(r.Context(), target)
			if rErr != nil {
				writeBridgeJSON(w, http.StatusInternalServerError, pluginsdk.APIResponse{Success: false, Message: rErr.Error()})
				return
			}
			validated, vErr := validatePathInAllowedRoots(destPath, roots, false)
			if vErr != nil {
				writeBridgeJSON(w, http.StatusForbidden, pluginsdk.APIResponse{Success: false, Message: vErr.Error()})
				return
			}
			cleanTargetPath = validated
		}

		writeReq := StorageWriteFileRequest{
			Target:    target,
			Storage:   storage,
			Path:      cleanTargetPath,
			Size:      int64(len(data)),
			Overwrite: overwrite,
		}

		if m.caps.Storage != nil {
			res, wErr := m.caps.Storage.WriteFile(r.Context(), writeReq, bytes.NewReader(data))
			if wErr != nil {
				writeBridgeJSON(w, http.StatusInternalServerError, pluginsdk.APIResponse{Success: false, Message: wErr.Error()})
				return
			}
			writeBridgeJSON(w, http.StatusOK, res)
			return
		}

		// 未注入自定义 StorageGateway 时：cloud 不可用，library_local/strm_dir 由宿主直接安全原子写入
		if target == pluginsdk.StorageWriteTargetCloud {
			writeBridgeJSON(w, http.StatusServiceUnavailable, pluginsdk.APIResponse{Success: false, Message: "云端存储写入网关未配置"})
			return
		}
		if !overwrite {
			if _, statErr := os.Stat(cleanTargetPath); statErr == nil {
				writeBridgeJSON(w, http.StatusConflict, pluginsdk.APIResponse{Success: false, Message: "目标文件已存在且未开启 overwrite"})
				return
			}
		}
		if err := os.MkdirAll(filepath.Dir(cleanTargetPath), 0o755); err != nil {
			writeBridgeJSON(w, http.StatusInternalServerError, pluginsdk.APIResponse{Success: false, Message: err.Error()})
			return
		}
		if err := os.WriteFile(cleanTargetPath, data, 0o644); err != nil {
			writeBridgeJSON(w, http.StatusInternalServerError, pluginsdk.APIResponse{Success: false, Message: err.Error()})
			return
		}
		writeBridgeJSON(w, http.StatusOK, pluginsdk.StorageWriteResponse{
			Success: true,
			Path:    cleanTargetPath,
			Target:  target,
			Size:    int64(len(data)),
		})
	}))

	// ==================== 10. 阶段 B：媒体识别 / TMDB 元数据 / 脱敏站点 ====================
	mux.HandleFunc("/host/v1/media/recognize", withAuth(pluginsdk.PermMediaRecognize, func(w http.ResponseWriter, r *http.Request, _ *managedPlugin) {
		if r.Method != http.MethodPost {
			writeBridgeJSON(w, http.StatusMethodNotAllowed, pluginsdk.APIResponse{Success: false, Message: "method not allowed"})
			return
		}
		if m.caps.MediaRecognize == nil {
			writeBridgeJSON(w, http.StatusServiceUnavailable, pluginsdk.APIResponse{Success: false, Message: "媒体识别网关未配置"})
			return
		}
		var req pluginsdk.MediaRecognizeRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
			writeBridgeJSON(w, http.StatusBadRequest, pluginsdk.APIResponse{Success: false, Message: err.Error()})
			return
		}
		res, err := m.caps.MediaRecognize.Recognize(r.Context(), req)
		if err != nil {
			writeBridgeJSON(w, http.StatusInternalServerError, pluginsdk.APIResponse{Success: false, Message: err.Error()})
			return
		}
		writeBridgeJSON(w, http.StatusOK, res)
	}))

	mux.HandleFunc("/host/v1/metadata/tmdb/", withAuth(pluginsdk.PermMetadataRead, func(w http.ResponseWriter, r *http.Request, _ *managedPlugin) {
		if m.caps.Metadata == nil {
			writeBridgeJSON(w, http.StatusServiceUnavailable, pluginsdk.APIResponse{Success: false, Message: "元数据网关未配置"})
			return
		}
		rest := strings.TrimPrefix(r.URL.Path, "/host/v1/metadata/tmdb/")
		parts := strings.Split(strings.Trim(rest, "/"), "/")
		if len(parts) != 2 {
			writeBridgeJSON(w, http.StatusBadRequest, pluginsdk.APIResponse{Success: false, Message: "路径格式应为 /host/v1/metadata/tmdb/{movie|tv}/{id}"})
			return
		}
		mediaType := strings.ToLower(strings.TrimSpace(parts[0]))
		if mediaType != "movie" && mediaType != "tv" {
			writeBridgeJSON(w, http.StatusBadRequest, pluginsdk.APIResponse{Success: false, Message: "TMDB 类型仅支持 movie 或 tv"})
			return
		}
		tmdbID, err := strconv.Atoi(strings.TrimSpace(parts[1]))
		if err != nil || tmdbID <= 0 {
			writeBridgeJSON(w, http.StatusBadRequest, pluginsdk.APIResponse{Success: false, Message: "无效的 TMDB ID"})
			return
		}
		lang := strings.TrimSpace(r.URL.Query().Get("language"))
		res, err := m.caps.Metadata.GetTMDB(r.Context(), mediaType, tmdbID, lang)
		if err != nil {
			writeBridgeJSON(w, http.StatusInternalServerError, pluginsdk.APIResponse{Success: false, Message: err.Error()})
			return
		}
		writeBridgeJSON(w, http.StatusOK, res)
	}))

	mux.HandleFunc("/host/v1/sites", withAuth(pluginsdk.PermSiteRead, func(w http.ResponseWriter, r *http.Request, _ *managedPlugin) {
		if m.caps.Sites == nil {
			writeBridgeJSON(w, http.StatusOK, map[string]any{"sites": []pluginsdk.SiteSummary{}})
			return
		}
		rawSites, err := m.caps.Sites.ListSites(r.Context())
		if err != nil {
			writeBridgeJSON(w, http.StatusInternalServerError, pluginsdk.APIResponse{Success: false, Message: err.Error()})
			return
		}
		// 强类型白名单投影：仅保留 ID/Name/Domain/Enabled/Public/RSS，确保绝不泄露 Cookie/UA/Token/Proxy
		clean := make([]pluginsdk.SiteSummary, 0, len(rawSites))
		for _, s := range rawSites {
			clean = append(clean, pluginsdk.SiteSummary{
				ID:      s.ID,
				Name:    s.Name,
				Domain:  s.Domain,
				Enabled: s.Enabled,
				Public:  s.Public,
				RSS:     s.RSS,
			})
		}
		writeBridgeJSON(w, http.StatusOK, map[string]any{"sites": clean})
	}))

	// ==================== 11. 阶段 B：跨插件 RPC（exports 白名单 + 深度上限 4 + 30s 超时） ====================
	mux.HandleFunc("/host/v1/plugins/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeBridgeJSON(w, http.StatusMethodNotAllowed, pluginsdk.APIResponse{Success: false, Message: "method not allowed"})
			return
		}
		rest := strings.TrimPrefix(r.URL.Path, "/host/v1/plugins/")
		idx := strings.Index(rest, "/call/")
		if idx <= 0 {
			writeBridgeJSON(w, http.StatusNotFound, pluginsdk.APIResponse{Success: false, Message: "路径格式应为 /host/v1/plugins/{target}/call/{action}"})
			return
		}
		targetRaw := rest[:idx]
		actionRaw := rest[idx+len("/call/"):]
		targetID, err := url.PathUnescape(targetRaw)
		if err != nil || strings.TrimSpace(targetID) == "" || strings.TrimSpace(actionRaw) == "" {
			writeBridgeJSON(w, http.StatusBadRequest, pluginsdk.APIResponse{Success: false, Message: "缺少目标插件 ID 或动作名称"})
			return
		}

		reqPerm := pluginsdk.PluginCallPermission(targetID)
		withAuth(reqPerm, func(w http.ResponseWriter, r *http.Request, caller *managedPlugin) {
			callerID := caller.getManifest().ID

			// 调用深度上限 4 守卫（防循环递归炸毁进程池）
			curDepth := 0
			if rawDepth := strings.TrimSpace(r.Header.Get(pluginsdk.HeaderCallDepth)); rawDepth != "" {
				if d, convErr := strconv.Atoi(rawDepth); convErr == nil && d > 0 {
					curDepth = d
				}
			}
			nextDepth := curDepth + 1
			if nextDepth > MaxCrossPluginCallDepth {
				m.logHost("WARN", "plugin:"+callerID, "拦截超深度跨插件 RPC 调用", map[string]any{
					"target": targetID,
					"action": actionRaw,
					"depth":  nextDepth,
				})
				writeBridgeJSON(w, http.StatusTooManyRequests, pluginsdk.APIResponse{
					Success: false,
					Message: fmt.Sprintf("跨插件调用深度超过上限 (%d)", MaxCrossPluginCallDepth),
				})
				return
			}

			targetMP := m.findPlugin(targetID)
			if targetMP == nil {
				writeBridgeJSON(w, http.StatusNotFound, pluginsdk.APIResponse{Success: false, Message: "目标插件不存在: " + targetID})
				return
			}
			targetManifest := targetMP.getManifest()
			if !targetManifest.HasExport(actionRaw) {
				m.logHost("WARN", "plugin:"+callerID, "拦截未导出的跨插件动作调用", map[string]any{
					"target": targetManifest.ID,
					"action": actionRaw,
				})
				writeBridgeJSON(w, http.StatusForbidden, pluginsdk.APIResponse{
					Success: false,
					Message: fmt.Sprintf("目标插件 %s 未在 exports 中导出动作: %s", targetManifest.ID, actionRaw),
				})
				return
			}

			body, err := io.ReadAll(io.LimitReader(r.Body, 8<<20))
			if err != nil {
				writeBridgeJSON(w, http.StatusBadRequest, pluginsdk.APIResponse{Success: false, Message: err.Error()})
				return
			}

			callCtx, cancel := context.WithTimeout(r.Context(), CrossPluginCallTimeout)
			defer cancel()
			callCtx = WithActionContext(callCtx, ActionContext{
				Actor:        "plugin:" + callerID,
				Role:         "plugin",
				CallerPlugin: callerID,
				CallDepth:    nextDepth,
				TraceID:      r.Header.Get(pluginsdk.HeaderTraceID),
			})

			status, respBody, ct, callErr := m.InvokeAction(callCtx, targetManifest.ID, "/"+strings.TrimPrefix(actionRaw, "/"), http.MethodPost, body, nil)
			if callErr != nil {
				writeBridgeJSON(w, status, pluginsdk.APIResponse{Success: false, Message: callErr.Error()})
				return
			}
			if ct == "" {
				ct = "application/json; charset=utf-8"
			}
			w.Header().Set("Content-Type", ct)
			w.WriteHeader(status)
			_, _ = w.Write(respBody)
		})(w, r)
	})

	return mux
}

// ---------------- 存储路径安全防线辅助 ----------------

func (m *Manager) listConfiguredDirectories(ctx context.Context) ([]pluginsdk.DirectoryMapping, error) {
	if m.caps.Directories == nil {
		return []pluginsdk.DirectoryMapping{}, nil
	}
	dirs, err := m.caps.Directories.ListDirectories(ctx)
	if err != nil {
		return nil, err
	}
	if dirs == nil {
		return []pluginsdk.DirectoryMapping{}, nil
	}
	return dirs, nil
}

// collectAllowedRoots 按用途收集宿主已配置的本地根目录白名单（target="" 表示所有本地可读目录；library_local/strm_dir 严格限定对应根）。
func (m *Manager) collectAllowedRoots(ctx context.Context, target string) ([]string, error) {
	dirs, err := m.listConfiguredDirectories(ctx)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]struct{})
	var roots []string
	addRoot := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		clean := filepath.Clean(p)
		if !filepath.IsAbs(clean) {
			return
		}
		if _, dup := seen[clean]; !dup {
			seen[clean] = struct{}{}
			roots = append(roots, clean)
		}
	}

	for _, d := range dirs {
		switch target {
		case pluginsdk.StorageWriteTargetLibraryLocal:
			if d.LibraryStorage == "" || strings.EqualFold(d.LibraryStorage, "local") {
				addRoot(d.LibraryPath)
			}
		case pluginsdk.StorageWriteTargetStrmDir:
			addRoot(d.StrmPath)
		default:
			if d.Storage == "" || strings.EqualFold(d.Storage, "local") {
				addRoot(d.DownloadPath)
			}
			if d.LibraryStorage == "" || strings.EqualFold(d.LibraryStorage, "local") {
				addRoot(d.LibraryPath)
			}
			addRoot(d.StrmPath)
		}
	}
	return roots, nil
}

func rejectUnsafePath(p string) error {
	if strings.TrimSpace(p) == "" {
		return errors.New("路径不能为空")
	}
	if strings.ContainsRune(p, 0) {
		return errors.New("路径包含非法空字节")
	}
	slash := strings.ReplaceAll(p, "\\", "/")
	for _, seg := range strings.Split(slash, "/") {
		if seg == ".." {
			return errors.New("安全拦截：路径禁止包含 '..'")
		}
	}
	return nil
}

// validatePathInAllowedRoots 校验 targetPath 必须落在 allowedRoots 中至少一个根目录内，并对符号链接做逃逸检查。
func validatePathInAllowedRoots(targetPath string, allowedRoots []string, mustExist bool) (string, error) {
	if err := rejectUnsafePath(targetPath); err != nil {
		return "", err
	}
	if len(allowedRoots) == 0 {
		return "", errors.New("安全拦截：宿主未配置允许访问的本地媒体库根目录")
	}
	cleanTarget := filepath.Clean(targetPath)
	if !filepath.IsAbs(cleanTarget) {
		return "", errors.New("安全拦截：必须提供绝对路径")
	}

	resolvedTarget, err := resolvePathForRootCheck(cleanTarget, mustExist)
	if err != nil {
		return "", err
	}

	for _, root := range allowedRoots {
		realRoot, rErr := resolvePathForRootCheck(root, false)
		if rErr != nil {
			continue
		}
		rel, relErr := filepath.Rel(realRoot, resolvedTarget)
		if relErr == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)) && !filepath.IsAbs(rel) {
			return resolvedTarget, nil
		}
	}
	return "", fmt.Errorf("安全拦截：目标路径 %q 不在已配置的媒体库根目录范围之内", targetPath)
}

func resolvePathForRootCheck(p string, mustExist bool) (string, error) {
	clean := filepath.Clean(p)
	if realPath, err := filepath.EvalSymlinks(clean); err == nil {
		return realPath, nil
	} else if mustExist {
		return "", fmt.Errorf("目标路径不存在或不可访问: %w", err)
	}
	// 文件或其多级子目录尚不存在：向上寻找最近已存在的祖先目录解析符号链接，再拼回后缀
	var tail []string
	cur := clean
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return clean, nil
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		cur = parent
		if realAnc, err := filepath.EvalSymlinks(cur); err == nil {
			parts := append([]string{realAnc}, tail...)
			return filepath.Join(parts...), nil
		}
	}
}

func listLocalDirectorySafe(dirPath string) ([]pluginsdk.StorageEntry, error) {
	entries, err := os.ReadDir(dirPath)
	if err != nil {
		return nil, err
	}
	out := make([]pluginsdk.StorageEntry, 0, len(entries))
	for _, e := range entries {
		info, iErr := e.Info()
		if iErr != nil {
			continue
		}
		// 跳过指向目录外的符号链接条目
		if info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		out = append(out, pluginsdk.StorageEntry{
			Name:    e.Name(),
			Path:    filepath.Join(dirPath, e.Name()),
			IsDir:   e.IsDir(),
			Size:    info.Size(),
			ModTime: info.ModTime().Unix(),
			Storage: "local",
		})
	}
	return out, nil
}

func parseStorageWritePayload(r *http.Request) (target, storage, destPath string, overwrite bool, data []byte, statusCode int, err error) {
	ct := r.Header.Get("Content-Type")
	mediaType, _, _ := mime.ParseMediaType(ct)
	if strings.EqualFold(mediaType, "multipart/form-data") {
		if r.ContentLength > MaxStorageWriteBytes+(1<<20) {
			return "", "", "", false, nil, http.StatusRequestEntityTooLarge, errors.New("上传文件超过 20 MB 上限")
		}
		r.Body = http.MaxBytesReader(nil, r.Body, MaxStorageWriteBytes+(1<<20))
		mr, mErr := r.MultipartReader()
		if mErr != nil {
			return "", "", "", false, nil, http.StatusBadRequest, mErr
		}
		var fileData []byte
		hasFile := false
		for {
			part, pErr := mr.NextPart()
			if errors.Is(pErr, io.EOF) {
				break
			}
			if pErr != nil {
				var maxErr *http.MaxBytesError
				if errors.As(pErr, &maxErr) {
					return "", "", "", false, nil, http.StatusRequestEntityTooLarge, errors.New("上传文件超过 20 MB 上限")
				}
				return "", "", "", false, nil, http.StatusBadRequest, pErr
			}
			switch part.FormName() {
			case "target":
				b, _ := io.ReadAll(io.LimitReader(part, 128))
				target = strings.ToLower(strings.TrimSpace(string(b)))
			case "storage":
				b, _ := io.ReadAll(io.LimitReader(part, 128))
				storage = strings.ToLower(strings.TrimSpace(string(b)))
			case "path":
				b, _ := io.ReadAll(io.LimitReader(part, 8192))
				destPath = strings.TrimSpace(string(b))
			case "overwrite":
				b, _ := io.ReadAll(io.LimitReader(part, 32))
				v := strings.TrimSpace(string(b))
				overwrite = strings.EqualFold(v, "true") || v == "1"
			case "file":
				hasFile = true
				raw, rErr := io.ReadAll(io.LimitReader(part, MaxStorageWriteBytes+1))
				if rErr != nil {
					var maxErr *http.MaxBytesError
					if errors.As(rErr, &maxErr) {
						return "", "", "", false, nil, http.StatusRequestEntityTooLarge, errors.New("写入文件超过 20 MB 上限")
					}
					return "", "", "", false, nil, http.StatusBadRequest, rErr
				}
				if int64(len(raw)) > MaxStorageWriteBytes {
					return "", "", "", false, nil, http.StatusRequestEntityTooLarge, errors.New("写入文件超过 20 MB 上限")
				}
				fileData = raw
			}
			_ = part.Close()
		}
		if !hasFile {
			return "", "", "", false, nil, http.StatusBadRequest, errors.New("缺少 multipart 文件字段 file")
		}
		return target, storage, destPath, overwrite, fileData, http.StatusOK, nil
	}

	// JSON 模式：base64 膨胀约 4/3，超过上限立即返回 413 避免慢解码
	const maxJSONBytes = (MaxStorageWriteBytes*4)/3 + (256 << 10)
	if r.ContentLength > maxJSONBytes {
		return "", "", "", false, nil, http.StatusRequestEntityTooLarge, errors.New("写入文件超过 20 MB 上限")
	}
	var req pluginsdk.StorageWriteRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, maxJSONBytes+1)).Decode(&req); err != nil {
		return "", "", "", false, nil, http.StatusBadRequest, err
	}
	raw, dErr := base64.StdEncoding.DecodeString(req.ContentBase64)
	if dErr != nil {
		return "", "", "", false, nil, http.StatusBadRequest, fmt.Errorf("content_base64 解码失败: %w", dErr)
	}
	return strings.ToLower(strings.TrimSpace(req.Target)),
		strings.ToLower(strings.TrimSpace(req.Storage)),
		strings.TrimSpace(req.Path),
		req.Overwrite,
		raw,
		http.StatusOK,
		nil
}

func (m *Manager) authenticateToken(token string) *managedPlugin {
	if token == "" {
		return nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	for tok, mp := range m.tokenIndex {
		if subtle.ConstantTimeCompare([]byte(tok), []byte(token)) == 1 {
			return mp
		}
	}
	return nil
}

func writeBridgeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
