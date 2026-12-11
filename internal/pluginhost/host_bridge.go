package pluginhost

import (
	"crypto/subtle"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// memoryKVConfigStore 在未注入 DB 存储时提供线程安全的内存回退（便于单测与无状态演练）。
type memoryKVConfigStore struct {
	mu      sync.RWMutex
	kv      map[string]map[string]any
	configs map[string]map[string]any
}

func newMemoryKVConfigStore() *memoryKVConfigStore {
	return &memoryKVConfigStore{
		kv:      make(map[string]map[string]any),
		configs: make(map[string]map[string]any),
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

func (m *Manager) buildHostBridgeHandler() http.Handler {
	mux := http.NewServeMux()

	withAuth := func(requiredPerm string, handler func(w http.ResponseWriter, r *http.Request, mp *managedPlugin)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			token := r.Header.Get(pluginsdk.HeaderPluginToken)
			mp := m.authenticateToken(token)
			if mp == nil {
				writeBridgeJSON(w, http.StatusUnauthorized, pluginsdk.APIResponse{
					Success: false,
					Message: "无效的插件 Scoped Token",
				})
				return
			}
			manifest := mp.getManifest()
			if requiredPerm != "" && !manifest.HasPermission(requiredPerm) {
				m.logHost("WARN", "plugin:"+manifest.ID, "拦截越权能力调用", map[string]any{
					"required_perm": requiredPerm,
					"path":          r.URL.Path,
				})
				writeBridgeJSON(w, http.StatusForbidden, pluginsdk.APIResponse{
					Success: false,
					Message: "插件 " + manifest.ID + " 未在 manifest.yaml 中声明权限: " + requiredPerm,
				})
				return
			}
			handler(w, r, mp)
		}
	}

	// 1. 插件自身命名空间 KV（严格锁定 StorageNamespace，绝不越权读写他插件）
	mux.HandleFunc("/host/kv/", func(w http.ResponseWriter, r *http.Request) {
		perm := pluginsdk.PermKVRead
		if r.Method == http.MethodPut || r.Method == http.MethodPost || r.Method == http.MethodDelete {
			perm = pluginsdk.PermKVWrite
		}
		withAuth(perm, func(w http.ResponseWriter, r *http.Request, mp *managedPlugin) {
			rawKey := strings.TrimPrefix(r.URL.Path, "/host/kv/")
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

	// 2. 插件自身配置读写
	mux.HandleFunc("/host/config", func(w http.ResponseWriter, r *http.Request) {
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

	// 3. 下载器快照与删种
	mux.HandleFunc("/host/downloaders", withAuth(pluginsdk.PermDownloaderRead, func(w http.ResponseWriter, r *http.Request, _ *managedPlugin) {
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

	mux.HandleFunc("/host/downloaders/delete", withAuth(pluginsdk.PermDownloaderWrite, func(w http.ResponseWriter, r *http.Request, _ *managedPlugin) {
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

	// 4. 整理与 115 上云安全锁单次 SQL 查询（宿主层二次强制校验 dest_storage='u115' || cloud_uploaded==true）
	mux.HandleFunc("/host/transfer/safety-index", withAuth(pluginsdk.PermTransferRead, func(w http.ResponseWriter, r *http.Request, _ *managedPlugin) {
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
			// 安全锁铁律：必须整理成功且 dest_storage='u115' 或 strm_record.cloud_uploaded=true，未上 115 严禁按已整理删种！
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

	// 5. Emby 媒体服用户 CRUD
	mux.HandleFunc("/host/mediaserver/emby/servers", withAuth(pluginsdk.PermMediaServerRead, func(w http.ResponseWriter, r *http.Request, _ *managedPlugin) {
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

	mux.HandleFunc("/host/mediaserver/emby/user", withAuth(pluginsdk.PermMediaServerRead, func(w http.ResponseWriter, r *http.Request, _ *managedPlugin) {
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

	mux.HandleFunc("/host/mediaserver/emby/user/create", withAuth(pluginsdk.PermMediaServerWrite, func(w http.ResponseWriter, r *http.Request, _ *managedPlugin) {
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

	mux.HandleFunc("/host/mediaserver/emby/user/update", withAuth(pluginsdk.PermMediaServerWrite, func(w http.ResponseWriter, r *http.Request, _ *managedPlugin) {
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

	mux.HandleFunc("/host/mediaserver/emby/user/delete", withAuth(pluginsdk.PermMediaServerWrite, func(w http.ResponseWriter, r *http.Request, _ *managedPlugin) {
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

	// 6. 本地 MP 用户（读/状态切换/改名全表级联/删除，严禁动超管）
	mux.HandleFunc("/host/users", withAuth(pluginsdk.PermUserRead, func(w http.ResponseWriter, r *http.Request, _ *managedPlugin) {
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

	mux.HandleFunc("/host/users/status", withAuth(pluginsdk.PermUserWrite, func(w http.ResponseWriter, r *http.Request, _ *managedPlugin) {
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

	mux.HandleFunc("/host/users/rename", withAuth(pluginsdk.PermUserWrite, func(w http.ResponseWriter, r *http.Request, _ *managedPlugin) {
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

	mux.HandleFunc("/host/users/delete", withAuth(pluginsdk.PermUserWrite, func(w http.ResponseWriter, r *http.Request, _ *managedPlugin) {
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

	// 7. 订阅查询、提交、手动归档与删除
	mux.HandleFunc("/host/subscribes", withAuth(pluginsdk.PermSubscribeRead, func(w http.ResponseWriter, r *http.Request, _ *managedPlugin) {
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

	mux.HandleFunc("/host/subscribes/exists", withAuth(pluginsdk.PermSubscribeRead, func(w http.ResponseWriter, r *http.Request, _ *managedPlugin) {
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

	mux.HandleFunc("/host/subscribes/add", withAuth(pluginsdk.PermSubscribeWrite, func(w http.ResponseWriter, r *http.Request, _ *managedPlugin) {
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

	mux.HandleFunc("/host/subscribes/history", withAuth(pluginsdk.PermSubscribeWrite, func(w http.ResponseWriter, r *http.Request, _ *managedPlugin) {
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

	mux.HandleFunc("/host/subscribes/delete", withAuth(pluginsdk.PermSubscribeWrite, func(w http.ResponseWriter, r *http.Request, _ *managedPlugin) {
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

	// 8. 通知发送、原地编辑与 TG 审批人鉴权
	mux.HandleFunc("/host/notify/send", withAuth(pluginsdk.PermNotifySend, func(w http.ResponseWriter, r *http.Request, _ *managedPlugin) {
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

	mux.HandleFunc("/host/notify/edit", withAuth(pluginsdk.PermNotifySend, func(w http.ResponseWriter, r *http.Request, _ *managedPlugin) {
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

	mux.HandleFunc("/host/notify/tg-approvers", withAuth(pluginsdk.PermNotifySend, func(w http.ResponseWriter, r *http.Request, _ *managedPlugin) {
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

	// 9. 事件总线发布（仅允许发布白名单业务事件）
	mux.HandleFunc("/host/events/emit", withAuth(pluginsdk.PermEventEmit, func(w http.ResponseWriter, r *http.Request, mp *managedPlugin) {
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

	return mux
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
