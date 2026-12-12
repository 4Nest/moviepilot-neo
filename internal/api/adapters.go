package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/chain"
	"github.com/4Nest/moviepilot-neo-go/internal/cloud115"
	"github.com/4Nest/moviepilot-neo-go/internal/config"
	"github.com/4Nest/moviepilot-neo-go/internal/db"
	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/downloader"
	"github.com/4Nest/moviepilot-neo-go/internal/filter"
	"github.com/4Nest/moviepilot-neo-go/internal/logging"
	"github.com/4Nest/moviepilot-neo-go/internal/mcp"
	"github.com/4Nest/moviepilot-neo-go/internal/mediaserver"
	"github.com/4Nest/moviepilot-neo-go/internal/metainfo"
	"github.com/4Nest/moviepilot-neo-go/internal/metainfo/extmodel"
	"github.com/4Nest/moviepilot-neo-go/internal/notify"
	"github.com/4Nest/moviepilot-neo-go/internal/pluginhost"
	"github.com/4Nest/moviepilot-neo-go/internal/scheduler"
	"github.com/4Nest/moviepilot-neo-go/internal/workflow"
	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// ==================== 1. MCP KeyStore 适配器（直连 db.mcpapikey + db.user） ====================

type dbMCPKeyStore struct {
	db        *db.DB
	superuser string
}

// NewDBMCPKeyStore 构建对接真实数据库的 mcp.KeyStore。
func NewDBMCPKeyStore(database *db.DB, superuser string) mcp.KeyStore {
	return &dbMCPKeyStore{db: database, superuser: superuser}
}

func userOwnerIdentity(u *db.User) string {
	if u == nil {
		return ""
	}
	if id := strings.TrimSpace(u.NotificationIdentity); id != "" {
		return id
	}
	return fmt.Sprintf("uid:%d:%s", u.ID, u.Name)
}

func (s *dbMCPKeyStore) LookupByHash(ctx context.Context, keyHash string) (*mcp.PersonalKeyAuthRecord, error) {
	k, err := s.db.GetMcpApiKeyByHash(ctx, keyHash)
	if err != nil || k == nil {
		return nil, err
	}
	u, err := s.db.GetUserByID(ctx, k.UserID)
	if err != nil || u == nil {
		return nil, err
	}
	curOwnerID := userOwnerIdentity(u)
	// 强绑定 owner_identity，防止删号重建继承旧个人令牌
	if k.OwnerIdentity != "" && curOwnerID != "" && k.OwnerIdentity != curOwnerID {
		return nil, nil
	}
	return &mcp.PersonalKeyAuthRecord{
		KeyID:             k.KeyID,
		KeyHash:           k.KeyHash,
		KeyPrefix:         k.KeyPrefix,
		Name:              k.Name,
		OwnerIdentity:     k.OwnerIdentity,
		CreatedAt:         k.CreatedAt,
		ExpiresAt:         k.ExpiresAt,
		LastUsedAt:        k.LastUsedAt,
		UserID:            u.ID,
		Username:          u.Name,
		UserActive:        u.IsActive,
		UserSuperuser:     u.IsSuperuser && u.Name == s.superuser,
		UserOwnerIdentity: curOwnerID,
	}, nil
}

func (s *dbMCPKeyStore) TouchLastUsed(ctx context.Context, keyID string, usedAt time.Time) error {
	return s.db.TouchMcpApiKeyLastUsed(ctx, keyID, usedAt)
}

// ==================== 2. Scheduler HistoryStore 适配器 ====================

type dbSchedulerHistoryStore struct {
	db *db.DB
}

// NewDBSchedulerHistoryStore 构建对接存量 schedulerhistory 表的持久化存储（按 job_id 滚动留 20 条）。
func NewDBSchedulerHistoryStore(database *db.DB) scheduler.HistoryStore {
	return &dbSchedulerHistoryStore{db: database}
}

func (s *dbSchedulerHistoryStore) Record(ctx context.Context, rec scheduler.HistoryRecord, keepPerJob int) (scheduler.HistoryRecord, error) {
	err := s.db.RecordSchedulerHistory(ctx, db.SchedulerHistoryRecord{
		JobID:      rec.JobID,
		Name:       rec.Name,
		Provider:   rec.Provider,
		Status:     rec.Status,
		Success:    rec.Success,
		StartedAt:  rec.StartedAt,
		FinishedAt: rec.FinishedAt,
		Error:      rec.Error,
	}, keepPerJob)
	return rec, err
}

func (s *dbSchedulerHistoryStore) ListRecent(ctx context.Context, limit int, failedOnly bool) ([]scheduler.HistoryRecord, error) {
	rows, err := s.db.ListSchedulerHistory(ctx, limit, failedOnly)
	if err != nil {
		return nil, err
	}
	out := make([]scheduler.HistoryRecord, 0, len(rows))
	for _, r := range rows {
		out = append(out, scheduler.HistoryRecord{
			ID:         r.ID,
			JobID:      r.JobID,
			Name:       r.Name,
			Provider:   r.Provider,
			Status:     r.Status,
			Success:    r.Success,
			StartedAt:  r.StartedAt,
			FinishedAt: r.FinishedAt,
			Error:      r.Error,
		})
	}
	return out, nil
}

func (s *dbSchedulerHistoryStore) ListByJob(ctx context.Context, jobID string, limit int) ([]scheduler.HistoryRecord, error) {
	all, err := s.ListRecent(ctx, 500, false)
	if err != nil {
		return nil, err
	}
	out := make([]scheduler.HistoryRecord, 0, limit)
	for _, r := range all {
		if r.JobID == jobID {
			out = append(out, r)
			if limit > 0 && len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

// ==================== 3. Emby DeleteConfirmStore 适配器 ====================

type dbDeleteConfirmStore struct {
	db *db.DB
}

// NewDBDeleteConfirmStore 构建对接 emby_delete_confirm 扩展表的持久化存储。
func NewDBDeleteConfirmStore(database *db.DB) mediaserver.DeleteConfirmStore {
	return &dbDeleteConfirmStore{db: database}
}

func (s *dbDeleteConfirmStore) Create(ctx context.Context, rec *mediaserver.DeleteConfirmRecord) (int64, error) {
	row := &db.EmbyDeleteConfirmRecord{
		ServerName: rec.ServerName,
		ItemID:     rec.ItemID,
		ItemName:   rec.ItemName,
		ItemPath:   rec.ItemPath,
		CloudPath:  rec.CloudPath,
		StrmPath:   rec.StrmPath,
		EventRaw:   rec.EventRaw,
		Status:     rec.Status,
		TGMsgID:    rec.TGMsgID,
	}
	id, err := s.db.CreateEmbyDeleteConfirm(ctx, row)
	rec.ID = id
	rec.CreatedAt = row.CreatedAt
	return id, err
}

func (s *dbDeleteConfirmStore) GetByID(ctx context.Context, id int64) (*mediaserver.DeleteConfirmRecord, error) {
	r, err := s.db.GetEmbyDeleteConfirmByID(ctx, id)
	if err != nil || r == nil {
		return nil, err
	}
	return toMediaServerDeleteConfirm(*r), nil
}

func (s *dbDeleteConfirmStore) ListPending(ctx context.Context) ([]mediaserver.DeleteConfirmRecord, error) {
	rows, err := s.db.ListEmbyDeleteConfirms(ctx, "pending")
	if err != nil {
		return nil, err
	}
	out := make([]mediaserver.DeleteConfirmRecord, 0, len(rows))
	for _, r := range rows {
		out = append(out, *toMediaServerDeleteConfirm(r))
	}
	return out, nil
}

func (s *dbDeleteConfirmStore) UpdateStatus(ctx context.Context, id int64, status string, tgMsgID string) error {
	return s.db.UpdateEmbyDeleteConfirmStatus(ctx, id, status, tgMsgID)
}

func toMediaServerDeleteConfirm(r db.EmbyDeleteConfirmRecord) *mediaserver.DeleteConfirmRecord {
	return &mediaserver.DeleteConfirmRecord{
		ID:         r.ID,
		ServerName: r.ServerName,
		ItemID:     r.ItemID,
		ItemName:   r.ItemName,
		ItemPath:   r.ItemPath,
		CloudPath:  r.CloudPath,
		StrmPath:   r.StrmPath,
		EventRaw:   r.EventRaw,
		Status:     r.Status,
		TGMsgID:    r.TGMsgID,
		CreatedAt:  r.CreatedAt,
	}
}

// ==================== 4. Cloud115 TreeStore / OfflineTaskStore 适配器 ====================

type dbCloudTreeStore struct {
	db *db.DB
}

// NewDBCloudTreeStore 将 cloud_file_cache 与 LifeEvent 游标持久化至数据库。
func NewDBCloudTreeStore(database *db.DB) cloud115.CloudTreeStore {
	return &dbCloudTreeStore{db: database}
}

func (s *dbCloudTreeStore) UpsertNode(ctx context.Context, n cloud115.CloudTreeNode) error {
	return s.db.UpsertCloudFileCache(ctx, db.CloudFileCacheRecord{
		StorageSlug:  n.StorageSlug,
		RemoteFileID: n.RemoteFileID,
		ParentCID:    n.ParentCID,
		PickCode:     n.PickCode,
		CloudPath:    n.CloudPath,
		SHA1:         n.SHA1,
		FileSize:     n.FileSize,
		IsDir:        n.IsDir,
	})
}

func (s *dbCloudTreeStore) DeleteNode(ctx context.Context, storageSlug, remoteFileID string) error {
	return s.db.DeleteCloudFileCache(ctx, storageSlug, remoteFileID)
}

func (s *dbCloudTreeStore) GetByFileID(ctx context.Context, storageSlug, remoteFileID string) (*cloud115.CloudTreeNode, error) {
	r, err := s.db.GetCloudFileCacheByID(ctx, storageSlug, remoteFileID)
	if err != nil || r == nil {
		return nil, err
	}
	return &cloud115.CloudTreeNode{
		StorageSlug: r.StorageSlug, RemoteFileID: r.RemoteFileID, ParentCID: r.ParentCID,
		PickCode: r.PickCode, CloudPath: r.CloudPath, SHA1: r.SHA1, FileSize: r.FileSize, IsDir: r.IsDir, UpdatedAt: r.UpdatedAt,
	}, nil
}

func (s *dbCloudTreeStore) GetByPath(ctx context.Context, storageSlug, cloudPath string) (*cloud115.CloudTreeNode, error) {
	r, err := s.db.GetCloudFileCacheByPath(ctx, storageSlug, cloudPath)
	if err != nil || r == nil {
		return nil, err
	}
	return &cloud115.CloudTreeNode{
		StorageSlug: r.StorageSlug, RemoteFileID: r.RemoteFileID, ParentCID: r.ParentCID,
		PickCode: r.PickCode, CloudPath: r.CloudPath, SHA1: r.SHA1, FileSize: r.FileSize, IsDir: r.IsDir, UpdatedAt: r.UpdatedAt,
	}, nil
}

func (s *dbCloudTreeStore) ListChildren(ctx context.Context, storageSlug, parentCID string) ([]cloud115.CloudTreeNode, error) {
	rows, err := s.db.ListCloudFileCacheChildren(ctx, storageSlug, parentCID)
	if err != nil {
		return nil, err
	}
	out := make([]cloud115.CloudTreeNode, 0, len(rows))
	for _, r := range rows {
		out = append(out, cloud115.CloudTreeNode{
			StorageSlug: r.StorageSlug, RemoteFileID: r.RemoteFileID, ParentCID: r.ParentCID,
			PickCode: r.PickCode, CloudPath: r.CloudPath, SHA1: r.SHA1, FileSize: r.FileSize, IsDir: r.IsDir, UpdatedAt: r.UpdatedAt,
		})
	}
	return out, nil
}

func (s *dbCloudTreeStore) GetCursor(ctx context.Context, storageSlug string) (int64, error) {
	v, ok, err := s.db.GetConfig(ctx, "Cloud115LifeCursor:"+storageSlug)
	if err != nil || !ok || v == nil {
		return 0, err
	}
	switch n := v.(type) {
	case float64:
		return int64(n), nil
	case int64:
		return n, nil
	case string:
		i, _ := strconv.ParseInt(strings.TrimSpace(n), 10, 64)
		return i, nil
	default:
		return 0, nil
	}
}

func (s *dbCloudTreeStore) SetCursor(ctx context.Context, storageSlug string, cursor int64) error {
	return s.db.SetConfig(ctx, "Cloud115LifeCursor:"+storageSlug, cursor)
}

type dbOfflineTaskStore struct {
	db *db.DB
}

// NewDBOfflineTaskStore 将 offline_task_track 持久化至数据库。
func NewDBOfflineTaskStore(database *db.DB) cloud115.OfflineTaskStore {
	return &dbOfflineTaskStore{db: database}
}

func (s *dbOfflineTaskStore) GetByInfoHash(ctx context.Context, storageSlug, infoHash string) (*cloud115.OfflineTaskRecord, error) {
	r, err := s.db.GetOfflineTaskTrack(ctx, storageSlug, infoHash)
	if err != nil || r == nil {
		return nil, err
	}
	st, _ := strconv.Atoi(strings.TrimSpace(r.Status))
	return &cloud115.OfflineTaskRecord{
		StorageSlug: r.StorageSlug, InfoHash: r.InfoHash, Name: r.Name, WPPathID: r.WPPathID,
		TargetCID: r.TargetCID, Status: st, Percent: r.Percent, TransferState: r.TransferState,
		Retries: r.Retries, LastError: r.LastError, UpdatedAt: r.UpdatedAt,
	}, nil
}

func (s *dbOfflineTaskStore) UpsertTask(ctx context.Context, rec cloud115.OfflineTaskRecord) error {
	return s.db.UpsertOfflineTaskTrack(ctx, db.OfflineTaskTrackRecord{
		StorageSlug: rec.StorageSlug, InfoHash: rec.InfoHash, Name: rec.Name, WPPathID: rec.WPPathID,
		TargetCID: rec.TargetCID, Status: strconv.Itoa(rec.Status), Percent: rec.Percent, TransferState: rec.TransferState,
		Retries: rec.Retries, LastError: rec.LastError,
	})
}

func (s *dbOfflineTaskStore) ListTasks(ctx context.Context, storageSlug string) ([]cloud115.OfflineTaskRecord, error) {
	rows, err := s.db.ListOfflineTaskTracks(ctx, storageSlug)
	if err != nil {
		return nil, err
	}
	out := make([]cloud115.OfflineTaskRecord, 0, len(rows))
	for _, r := range rows {
		st, _ := strconv.Atoi(strings.TrimSpace(r.Status))
		out = append(out, cloud115.OfflineTaskRecord{
			StorageSlug: r.StorageSlug, InfoHash: r.InfoHash, Name: r.Name, WPPathID: r.WPPathID,
			TargetCID: r.TargetCID, Status: st, Percent: r.Percent, TransferState: r.TransferState,
			Retries: r.Retries, LastError: r.LastError, UpdatedAt: r.UpdatedAt,
		})
	}
	return out, nil
}

// ==================== 5. DashboardProvider 适配器 ====================

type runtimeDashboardProvider struct {
	dl    *downloader.MultiManager
	sched *scheduler.Scheduler
}

// NewDashboardProvider 组装下载器统计与调度器清单供 /api/v1/dashboard/* 使用。
func NewDashboardProvider(dl *downloader.MultiManager, sched *scheduler.Scheduler) DashboardProvider {
	return &runtimeDashboardProvider{dl: dl, sched: sched}
}

func (p *runtimeDashboardProvider) DownloaderSummary(ctx context.Context, name string) (dlSpeed, ulSpeed, dlSize, ulSize, freeSpace int64) {
	if p.dl == nil {
		return 0, 0, 0, 0, 0
	}
	names := p.dl.ListNames()
	if name != "" {
		names = []string{name}
	}
	var seenFreeSpaces []int64
	for _, n := range names {
		drv, err := p.dl.Get(n)
		if err != nil || drv == nil {
			continue
		}
		st, err := drv.GetTransferStats(ctx)
		if err != nil || st == nil {
			continue
		}
		dlSpeed += st.DownloadSpeed
		ulSpeed += st.UploadSpeed
		dlSize += st.DownloadData
		ulSize += st.UploadData
		if (st.HasFreeSpace || st.FreeSpace > 0) && st.FreeSpace > 0 {
			// 多下载器共享同一物理盘时（差值 < 64 MiB）避免重复累加虚高剩余空间
			dup := false
			for _, prev := range seenFreeSpaces {
				diff := prev - st.FreeSpace
				if diff < 0 {
					diff = -diff
				}
				if diff < 64<<20 {
					dup = true
					break
				}
			}
			if !dup {
				seenFreeSpaces = append(seenFreeSpaces, st.FreeSpace)
				freeSpace += st.FreeSpace
			}
		}
	}
	return
}

func (p *runtimeDashboardProvider) ScheduleList(_ context.Context) []map[string]any {
	if p.sched == nil {
		return []map[string]any{}
	}
	jobs := p.sched.List()
	out := make([]map[string]any, 0, len(jobs))
	for _, j := range jobs {
		out = append(out, map[string]any{
			"id":       j.ID,
			"name":     j.Name,
			"provider": j.Provider,
			"status":   j.Status,
			"next_run": j.NextRun,
		})
	}
	return out
}

// ==================== 6. PluginHost Capabilities 适配器 ====================

// NewPluginCapabilities 将 L1/L2/L3 能力安全封装为 pluginhost.Capabilities（插件零直连 DB）。
func NewPluginCapabilities(
	database *db.DB,
	logs *logging.Manager,
	bus domain.EventPublisher,
	dl *downloader.MultiManager,
	ms *mediaserver.Manager,
	subChain *chain.SubscribeChain,
	subRepo *chain.DBSubscribeRepository,
	notifier domain.NotificationSender,
) pluginhost.Capabilities {
	return pluginhost.Capabilities{
		KV:             &pluginKVAdapter{db: database},
		Config:         &pluginConfigAdapter{db: database},
		Downloader:     &pluginDownloaderAdapter{dl: dl},
		TransferSafety: pluginhost.DomainTransferSafetyAdapter{Checker: database},
		EmbyUsers:      &pluginEmbyUserAdapter{ms: ms, db: database},
		LocalUsers:     &pluginLocalUserAdapter{db: database},
		Subscribes:     &pluginSubscribeAdapter{db: database, chain: subChain, repo: subRepo},
		Notify:         pluginhost.DomainNotifyAdapter{Sender: notifier},
		Events:         bus,
		LogSink:        &pluginLogSinkAdapter{logs: logs},
	}
}

type pluginKVAdapter struct{ db *db.DB }

func (a *pluginKVAdapter) GetPluginData(ctx context.Context, pluginID, key string) (any, bool, error) {
	return a.db.GetPluginData(ctx, pluginID, key)
}
func (a *pluginKVAdapter) SetPluginData(ctx context.Context, pluginID, key string, value any) error {
	return a.db.SetPluginData(ctx, pluginID, key, value)
}
func (a *pluginKVAdapter) DeletePluginData(ctx context.Context, pluginID, key string) error {
	return a.db.DeletePluginData(ctx, pluginID, key)
}
func (a *pluginKVAdapter) DeleteAllPluginData(ctx context.Context, pluginID string) error {
	return a.db.DeletePluginData(ctx, pluginID, "")
}

type pluginConfigAdapter struct{ db *db.DB }

func parsePluginConfigMap(v any) (map[string]any, bool) {
	if v == nil {
		return nil, false
	}
	switch raw := v.(type) {
	case map[string]any:
		return raw, true
	case string:
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || !strings.HasPrefix(trimmed, "{") {
			return nil, false
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(trimmed), &m); err == nil && m != nil {
			return m, true
		}
	}
	return nil, false
}

func (a *pluginConfigAdapter) GetPluginConfig(ctx context.Context, pluginID string) (map[string]any, error) {
	if a.db == nil || strings.TrimSpace(pluginID) == "" {
		return map[string]any{}, nil
	}
	newKey := "PluginConfig:" + pluginID
	v, ok, err := a.db.GetConfig(ctx, newKey)
	if err != nil {
		return map[string]any{}, err
	}
	if ok {
		if m, isMap := parsePluginConfigMap(v); isMap && len(m) > 0 {
			return m, nil
		}
	}
	// 回退兼容 Python 老版 MoviePilot 插件配置键（如 plugin.SeedCleaner / plugin.EmbyUserManager）
	legacyKey := "plugin." + pluginID
	lv, lok, lerr := a.db.GetConfig(ctx, legacyKey)
	if lerr != nil {
		return map[string]any{}, lerr
	}
	if lok {
		if m, isMap := parsePluginConfigMap(lv); isMap && len(m) > 0 {
			// 热迁移同步一份至新键 PluginConfig:<ID>，同时完整保留旧键 plugin.<ID> 不破坏原配置
			_ = a.db.SetConfig(ctx, newKey, m)
			return m, nil
		}
	}
	if ok {
		if m, isMap := parsePluginConfigMap(v); isMap {
			return m, nil
		}
	}
	return map[string]any{}, nil
}
func (a *pluginConfigAdapter) SavePluginConfig(ctx context.Context, pluginID string, cfg map[string]any) error {
	return a.db.SetConfig(ctx, "PluginConfig:"+pluginID, cfg)
}
func (a *pluginConfigAdapter) DeletePluginConfig(ctx context.Context, pluginID string) error {
	return a.db.DeleteConfig(ctx, "PluginConfig:"+pluginID)
}

type pluginDownloaderAdapter struct{ dl *downloader.MultiManager }

func (a *pluginDownloaderAdapter) ListDownloaders(ctx context.Context) ([]pluginsdk.DownloaderSnapshot, error) {
	if a.dl == nil {
		return []pluginsdk.DownloaderSnapshot{}, nil
	}
	names := a.dl.ListNames()
	out := make([]pluginsdk.DownloaderSnapshot, 0, len(names))
	for _, name := range names {
		drv, err := a.dl.Get(name)
		if err != nil || drv == nil {
			continue
		}
		snap := pluginsdk.DownloaderSnapshot{Name: name, Type: drv.Type()}
		if st, err := drv.GetTransferStats(ctx); err == nil && st != nil {
			if st.HasFreeSpace || st.FreeSpace > 0 {
				fs := float64(st.FreeSpace)
				snap.FreeSpace = &fs
			}
			snap.DownloadSpeed = float64(st.DownloadSpeed)
			snap.UploadSpeed = float64(st.UploadSpeed)
		}
		if items, err := drv.ListTorrents(ctx, downloader.ListFilter{}); err == nil {
			torrents := make([]map[string]any, 0, len(items))
			for _, t := range items {
				torrents = append(torrents, map[string]any{
					"hash":         t.Hash,
					"name":         t.Name,
					"size":         t.Size,
					"progress":     t.Progress,
					"ratio":        t.Ratio,
					"state":        t.State,
					"save_path":    t.SavePath,
					"content_path": t.ContentPath,
					"tags":         t.Tags,
					"category":     t.Category,
					"added_on":     t.AddedOn,
				})
			}
			snap.Torrents = torrents
		} else {
			snap.Error = err.Error()
		}
		out = append(out, snap)
	}
	return out, nil
}

func (a *pluginDownloaderAdapter) DeleteTorrent(ctx context.Context, req pluginsdk.DeleteTorrentRequest) (bool, string, error) {
	if a.dl == nil {
		return false, "下载器未初始化", nil
	}
	drv, err := a.dl.Get(req.Downloader)
	if err != nil || drv == nil {
		return false, "未找到下载器: " + req.Downloader, nil
	}
	res, err := drv.RemoveTorrents(ctx, []string{req.Hash}, req.DeleteFiles)
	if err != nil {
		return false, err.Error(), err
	}
	return res != nil && res.DeletedCount > 0, "ok", nil
}

type pluginLocalUserAdapter struct{ db *db.DB }

func (a *pluginLocalUserAdapter) ListMPUsers(ctx context.Context) ([]pluginsdk.MPUserSummary, error) {
	users, err := a.db.ListAllUsers(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]pluginsdk.MPUserSummary, 0, len(users))
	for _, u := range users {
		out = append(out, pluginsdk.MPUserSummary{
			ID: u.ID, Name: u.Name, IsActive: u.IsActive, IsSuperuser: u.IsSuperuser,
		})
	}
	return out, nil
}
func (a *pluginLocalUserAdapter) SetMPUserStatus(ctx context.Context, username string, isActive bool) error {
	return a.db.SetUserActive(ctx, username, isActive)
}
func (a *pluginLocalUserAdapter) RenameMPUserCascade(ctx context.Context, oldUsername, newUsername string) error {
	return a.db.UpdateUserNameCascade(ctx, oldUsername, newUsername)
}
func (a *pluginLocalUserAdapter) DeleteMPUser(ctx context.Context, username string) error {
	return a.db.DeleteUserByName(ctx, username)
}

type pluginEmbyUserAdapter struct {
	ms *mediaserver.Manager
	db *db.DB
}

func (a *pluginEmbyUserAdapter) ListEmbyServers(ctx context.Context) ([]pluginsdk.EmbyServerInfo, error) {
	if a.ms == nil || a.db == nil {
		return []pluginsdk.EmbyServerInfo{}, nil
	}
	raw, ok, _ := a.db.GetConfig(ctx, "MediaServers")
	if !ok || raw == nil {
		return []pluginsdk.EmbyServerInfo{}, nil
	}
	arr, _ := raw.([]any)
	out := make([]pluginsdk.EmbyServerInfo, 0)
	for _, it := range arr {
		m, ok := it.(map[string]any)
		if !ok {
			continue
		}
		name, _ := m["name"].(string)
		tp, _ := m["type"].(string)
		if name == "" || !strings.EqualFold(tp, mediaserver.ServerTypeEmby) {
			continue
		}
		cli, err := a.ms.GetClient(name)
		if err != nil || cli == nil {
			continue
		}
		info := pluginsdk.EmbyServerInfo{Name: name}
		if users, err := cli.ListUsers(ctx); err == nil {
			for _, u := range users {
				info.Users = append(info.Users, pluginsdk.EmbyUserSummary{
					ID: u.UserID, Name: u.Name, IsAdmin: u.IsAdmin, IsDisabled: u.IsDisabled,
				})
			}
		}
		if libs, err := cli.GetLibraries(ctx); err == nil {
			for _, l := range libs {
				info.Folders = append(info.Folders, pluginsdk.EmbyFolder{ID: l.ID, RawID: l.ID, Name: l.Name})
			}
		}
		out = append(out, info)
	}
	return out, nil
}

func (a *pluginEmbyUserAdapter) GetEmbyUser(ctx context.Context, server, userID string) (string, *pluginsdk.EmbyUserSummary, []pluginsdk.EmbyFolder, error) {
	servers, err := a.ListEmbyServers(ctx)
	if err != nil {
		return "", nil, nil, err
	}
	for _, sv := range servers {
		if server != "" && sv.Name != server {
			continue
		}
		for i := range sv.Users {
			if sv.Users[i].ID == userID || sv.Users[i].Name == userID {
				u := sv.Users[i]
				return sv.Name, &u, sv.Folders, nil
			}
		}
	}
	return "", nil, nil, errors.New("未找到指定 Emby 用户")
}

func (a *pluginEmbyUserAdapter) resolveEmbyServer(ctx context.Context, server string) (string, mediaserver.ServerConfig, error) {
	if a.ms != nil && server != "" {
		if cli, err := a.ms.GetClient(server); err == nil && cli != nil {
			cfg := cli.Config()
			tp := strings.ToLower(strings.TrimSpace(cfg.Type))
			if (tp == "emby" || tp == "jellyfin") && strings.TrimSpace(cfg.Host) != "" && strings.TrimSpace(cfg.APIKey) != "" {
				return server, cfg, nil
			}
		}
	}
	if a.db == nil {
		return "", mediaserver.ServerConfig{}, errors.New("未找到可用的 Emby/Jellyfin 管理实例")
	}
	raw, ok, _ := a.db.GetConfig(ctx, "MediaServers")
	if !ok || raw == nil {
		return "", mediaserver.ServerConfig{}, errors.New("未找到可用的 Emby/Jellyfin 管理实例")
	}
	arr, _ := raw.([]any)
	for _, it := range arr {
		m, ok := it.(map[string]any)
		if !ok {
			continue
		}
		name, _ := m["name"].(string)
		tp := strings.ToLower(strings.TrimSpace(fmt.Sprint(m["type"])))
		if name == "" || (tp != "emby" && tp != "jellyfin") {
			continue
		}
		if server != "" && name != server {
			continue
		}
		if a.ms != nil {
			if cli, err := a.ms.GetClient(name); err == nil && cli != nil {
				cfg := cli.Config()
				if strings.TrimSpace(cfg.Host) != "" && strings.TrimSpace(cfg.APIKey) != "" {
					return name, cfg, nil
				}
			}
		}
		cfgMap, _ := m["config"].(map[string]any)
		if cfgMap == nil {
			continue
		}
		host, _ := cfgMap["host"].(string)
		apiKey, _ := cfgMap["apikey"].(string)
		if apiKey == "" {
			apiKey, _ = cfgMap["token"].(string)
		}
		if strings.TrimSpace(host) != "" && strings.TrimSpace(apiKey) != "" {
			return name, mediaserver.ServerConfig{Name: name, Type: tp, Host: host, APIKey: apiKey}, nil
		}
	}
	return "", mediaserver.ServerConfig{}, errors.New("未找到可用的 Emby/Jellyfin 管理实例")
}

func (a *pluginEmbyUserAdapter) doEmbyAdminJSON(ctx context.Context, cfg mediaserver.ServerConfig, method, apiPath string, payload any, out any) error {
	base := strings.TrimRight(strings.TrimSpace(cfg.Host), "/")
	prefix := "/emby"
	if strings.EqualFold(cfg.Type, "jellyfin") {
		prefix = ""
	}
	endpoint := base + prefix + apiPath
	var body io.Reader
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return err
	}
	req.Header.Set("X-Emby-Token", cfg.APIKey)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	timeout := cfg.RequestTimeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	cli := &http.Client{Timeout: timeout}
	resp, err := cli.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("Emby/Jellyfin 管理接口返回 HTTP %d", resp.StatusCode)
	}
	if out != nil {
		return json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(out)
	}
	return nil
}

func (a *pluginEmbyUserAdapter) CreateEmbyUser(ctx context.Context, req pluginsdk.CreateEmbyUserRequest) (*pluginsdk.CreateEmbyUserResponse, error) {
	if strings.TrimSpace(req.Name) == "" {
		return &pluginsdk.CreateEmbyUserResponse{Success: false, Message: "用户名不能为空"}, nil
	}
	svName, cfg, err := a.resolveEmbyServer(ctx, req.Server)
	if err != nil {
		return &pluginsdk.CreateEmbyUserResponse{Success: false, Message: err.Error()}, nil
	}
	var created struct {
		ID   string `json:"Id"`
		Name string `json:"Name"`
	}
	createPayload := map[string]any{"Name": strings.TrimSpace(req.Name)}
	if strings.TrimSpace(req.CopyFromUserID) != "" {
		createPayload["CopyFromUserId"] = strings.TrimSpace(req.CopyFromUserID)
		createPayload["UserCopyOptions"] = []string{"UserPolicy", "UserConfiguration"}
	}
	if err := a.doEmbyAdminJSON(ctx, cfg, http.MethodPost, "/Users/New", createPayload, &created); err != nil {
		return &pluginsdk.CreateEmbyUserResponse{Success: false, Message: err.Error()}, nil
	}
	if created.ID != "" && req.Password != "" {
		_ = a.doEmbyAdminJSON(ctx, cfg, http.MethodPost, "/Users/"+url.PathEscape(created.ID)+"/Password", map[string]any{
			"Id":            created.ID,
			"NewPw":         req.Password,
			"ResetPassword": false,
		}, nil)
	}
	if created.ID != "" && len(req.PolicyUpdates) > 0 {
		_ = a.doEmbyAdminJSON(ctx, cfg, http.MethodPost, "/Users/"+url.PathEscape(created.ID)+"/Policy", req.PolicyUpdates, nil)
	}
	if created.Name == "" {
		created.Name = strings.TrimSpace(req.Name)
	}
	return &pluginsdk.CreateEmbyUserResponse{
		Success: true,
		Server:  svName,
		User: &pluginsdk.EmbyUserSummary{
			ID:   created.ID,
			Name: created.Name,
		},
		Message: "创建 Emby 用户成功",
	}, nil
}

func (a *pluginEmbyUserAdapter) UpdateEmbyUser(ctx context.Context, req pluginsdk.UpdateEmbyUserRequest) error {
	if strings.TrimSpace(req.UserID) == "" {
		return errors.New("user_id 不能为空")
	}
	_, cfg, err := a.resolveEmbyServer(ctx, req.Server)
	if err != nil {
		return err
	}
	uid := url.PathEscape(strings.TrimSpace(req.UserID))
	if req.ChangePassword {
		if err := a.doEmbyAdminJSON(ctx, cfg, http.MethodPost, "/Users/"+uid+"/Password", map[string]any{
			"Id":            req.UserID,
			"NewPw":         req.NewPassword,
			"ResetPassword": req.NewPassword == "",
		}, nil); err != nil {
			return err
		}
	}
	if len(req.PolicyUpdates) > 0 {
		if err := a.doEmbyAdminJSON(ctx, cfg, http.MethodPost, "/Users/"+uid+"/Policy", req.PolicyUpdates, nil); err != nil {
			return err
		}
	}
	return nil
}

func (a *pluginEmbyUserAdapter) DeleteEmbyUser(ctx context.Context, server, userID string) error {
	if strings.TrimSpace(userID) == "" {
		return errors.New("user_id 不能为空")
	}
	_, cfg, err := a.resolveEmbyServer(ctx, server)
	if err != nil {
		return err
	}
	return a.doEmbyAdminJSON(ctx, cfg, http.MethodDelete, "/Users/"+url.PathEscape(strings.TrimSpace(userID)), nil, nil)
}

type pluginSubscribeAdapter struct {
	mu    sync.RWMutex
	db    *db.DB
	chain *chain.SubscribeChain
	repo  *chain.DBSubscribeRepository
}

// BindPluginSubscribeChain 在 SubscribeChain 完成构造后延迟绑定至插件宿主能力集合。
func BindPluginSubscribeChain(caps pluginhost.Capabilities, subChain *chain.SubscribeChain) {
	if adapter, ok := caps.Subscribes.(*pluginSubscribeAdapter); ok && adapter != nil {
		adapter.mu.Lock()
		adapter.chain = subChain
		adapter.mu.Unlock()
	}
}

func (a *pluginSubscribeAdapter) ListSubscribes(ctx context.Context, username string) ([]pluginsdk.SubscribeItem, error) {
	if a.repo == nil {
		return []pluginsdk.SubscribeItem{}, nil
	}
	list, err := a.repo.ListActiveSubscribes(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]pluginsdk.SubscribeItem, 0, len(list))
	for _, s := range list {
		if username != "" && s.Username != username {
			continue
		}
		se := s.Season
		tot := s.TotalEpisode
		lack := s.LackEpisode
		out = append(out, pluginsdk.SubscribeItem{
			ID: s.ID, Name: s.Name, Year: s.Year, Type: string(s.Type),
			Season: &se, State: s.State, TotalEpisode: &tot, LackEpisode: &lack,
			LastUpdate: s.LastUpdate, Username: s.Username,
		})
	}
	return out, nil
}

func (a *pluginSubscribeAdapter) UserHasSubscribe(ctx context.Context, req pluginsdk.SubscribeExistsRequest) (bool, error) {
	if a.repo == nil {
		return false, nil
	}
	list, err := a.repo.ListActiveSubscribes(ctx)
	if err != nil {
		return false, err
	}
	for _, s := range list {
		if req.Username != "" && s.Username != req.Username {
			continue
		}
		if req.TMDBID != nil && *req.TMDBID > 0 && s.TMDBID == *req.TMDBID {
			if req.Season == nil || s.Season == *req.Season {
				return true, nil
			}
		}
		if req.BangumiID != nil && *req.BangumiID > 0 && s.BangumiID == *req.BangumiID {
			return true, nil
		}
	}
	return false, nil
}

func (a *pluginSubscribeAdapter) AddSubscribe(ctx context.Context, req pluginsdk.AddSubscribeRequest) (*pluginsdk.AddSubscribeResponse, error) {
	a.mu.RLock()
	sc := a.chain
	a.mu.RUnlock()
	if sc == nil {
		return &pluginsdk.AddSubscribeResponse{Success: false, Message: "订阅链未初始化"}, nil
	}
	var epGroup *string
	if strings.TrimSpace(req.EpisodeGroup) != "" {
		g := strings.TrimSpace(req.EpisodeGroup)
		epGroup = &g
	}
	rec := &chain.SubscribeRecord{
		Name:         req.Title,
		Year:         req.Year,
		Type:         domain.NormalizeMediaType(req.Type),
		Username:     req.Username,
		BestVersion:  req.BestVersion != 0,
		EpisodeGroup: epGroup,
		State:        chain.SubscribeStateNew,
	}
	if req.TMDBID != nil {
		rec.TMDBID = *req.TMDBID
	}
	if req.Season != nil {
		rec.Season = *req.Season
	}
	if req.TotalEpisode != nil {
		rec.TotalEpisode = *req.TotalEpisode
	}
	id, err := sc.AddSubscribe(ctx, rec, req.SkipIntercept, req.SkipIntercept)
	if err != nil {
		return &pluginsdk.AddSubscribeResponse{Success: false, Message: err.Error()}, nil
	}
	return &pluginsdk.AddSubscribeResponse{Success: true, SubscribeID: id}, nil
}

func (a *pluginSubscribeAdapter) AddSubscribeHistory(ctx context.Context, req pluginsdk.AddSubscribeRequest) error {
	if a.repo == nil {
		return nil
	}
	var epGroup *string
	if strings.TrimSpace(req.EpisodeGroup) != "" {
		g := strings.TrimSpace(req.EpisodeGroup)
		epGroup = &g
	}
	rec := &chain.SubscribeRecord{
		Name: req.Title, Year: req.Year, Type: domain.NormalizeMediaType(req.Type),
		Username: req.Username, EpisodeGroup: epGroup,
	}
	if req.TMDBID != nil {
		rec.TMDBID = *req.TMDBID
	}
	if req.Season != nil {
		rec.Season = *req.Season
	}
	return a.repo.ArchiveSubscribe(ctx, rec)
}

func (a *pluginSubscribeAdapter) DeleteUserSubscribes(ctx context.Context, username string) (*pluginsdk.DeleteUserSubscribesResponse, error) {
	items, err := a.ListSubscribes(ctx, username)
	if err != nil {
		return nil, err
	}
	var ids []int64
	for _, it := range items {
		if err := a.db.DeleteSubscribeByID(ctx, it.ID); err == nil {
			ids = append(ids, it.ID)
		}
	}
	return &pluginsdk.DeleteUserSubscribesResponse{DeletedCount: len(ids), DeletedIDs: ids}, nil
}

type pluginLogSinkAdapter struct{ logs *logging.Manager }

func (a *pluginLogSinkAdapter) WritePluginLog(scope string, level string, msg string, fields map[string]any) {
	if a.logs == nil {
		return
	}
	lvl, err := logging.ParseSlogLevel(level)
	if err != nil {
		lvl = slog.LevelInfo
	}
	a.logs.EmitDirect(context.Background(), scope, lvl, msg, fields)
}

// ==================== 7. Telegram 双向交互统一回调分发（对齐 #34/#35 提醒） ====================

// NewTelegramInteractionHandler 构建统一的 TG 交互回调分发器：
// - 磁力 / ed2k / 115 分享链接 -> 直接提交 115 离线或广播入库事件
// - emby_del:<id>:strm|both|reject -> 精确路由至 mediaserver.WebhookProcessor.ApproveDelete/RejectDelete 并原地更新卡片
// - EmbyUserManager 求片三按钮回调（及任意插件回调）-> 统一经 EventBus(EventMessageAction) + PluginHost.DispatchEvent 分发
func NewTelegramInteractionHandler(
	logs *logging.Manager,
	bus domain.EventPublisher,
	webhookProc *mediaserver.WebhookProcessor,
	cloud *cloud115.Client,
	pluginMgr *pluginhost.Manager,
) *notify.TelegramInteractionHandler {
	return &notify.TelegramInteractionHandler{
		OnIngestLink: func(ctx context.Context, ev notify.IngestEvent) error {
			if logs != nil {
				logs.Logger(domain.ScopeNotification).InfoContext(ctx, "收到 Telegram 入库链接指令", "link_count", len(ev.Links))
			}
			for _, lk := range ev.Links {
				if cloud != nil && (lk.Kind == "magnet" || lk.Kind == "ed2k") {
					_, _ = cloud.AddOfflineTask(ctx, lk.RawURL, "", "")
				}
			}
			if bus != nil {
				bus.Publish(ctx, domain.EventNoticeMessage, map[string]any{"source": "telegram_ingest", "count": len(ev.Links)})
			}
			return nil
		},
		OnDeleteConfirm: func(ctx context.Context, ev notify.DeleteConfirmEvent) (*notify.CallbackResponse, error) {
			action := "reject"
			if ev.Confirmed {
				action = "strm"
			}
			return dispatchEmbyDeleteCallback(ctx, webhookProc, ev.ItemID, action)
		},
		OnRequestApproval: func(ctx context.Context, ev notify.RequestApprovalEvent) (*notify.CallbackResponse, error) {
			action := "reject"
			if ev.Approved {
				action = "approve"
			}
			payload := map[string]any{
				"channel":       "telegram",
				"callback_data": fmt.Sprintf("req_approve:%s:%s", ev.RequestID, action),
				"request_id":    ev.RequestID,
				"action":        action,
				"chat_id":       ev.ChatID,
				"message_id":    ev.MessageID,
				"userid":        ev.UserID,
				"username":      ev.Username,
			}
			if bus != nil {
				bus.Publish(ctx, domain.EventMessageAction, payload)
			}
			if pluginMgr != nil {
				pluginMgr.DispatchEvent(ctx, pluginsdk.PluginEvent{
					Type:    string(domain.EventMessageAction),
					Source:  "telegram",
					Payload: payload,
				})
			}
			return &notify.CallbackResponse{
				ToastText:    "已提交审批动作: " + action,
				UpdateCard:   true,
				UpdatedTitle: "求片审批已处理",
				UpdatedText:  fmt.Sprintf("求片审批单 %s 已由 %s 处理（动作：%s）", ev.RequestID, ev.Username, action),
			}, nil
		},
		OnCallback: func(ctx context.Context, cb *notify.TelegramCallbackQuery) (*notify.CallbackResponse, error) {
			if cb == nil {
				return nil, nil
			}
			data := strings.TrimSpace(cb.Data)
			// 统一识别 mediaserver 删片三按钮格式 emby_del:<id>:strm|both|reject
			if strings.HasPrefix(data, "emby_del:") {
				parts := strings.Split(data, ":")
				if len(parts) >= 3 {
					return dispatchEmbyDeleteCallback(ctx, webhookProc, parts[1], parts[2])
				}
			}
			// 其余三按钮回调（如 EmbyUserManager [PLUGIN]EmbyUserManager|... 或自定义插件前缀）统一透传给 EventBus + PluginHost
			payload := map[string]any{
				"channel":       "telegram",
				"callback_id":   cb.ID,
				"callback_data": data,
				"text":          data,
				"userid":        strconv.FormatInt(cb.From.ID, 10),
				"username":      cb.From.Username,
			}
			if cb.Message != nil {
				payload["message_id"] = strconv.FormatInt(cb.Message.MessageID, 10)
				payload["chat_id"] = strconv.FormatInt(cb.Message.Chat.ID, 10)
			}
			if bus != nil {
				bus.Publish(ctx, domain.EventMessageAction, payload)
			}
			if pluginMgr != nil {
				pluginMgr.DispatchEvent(ctx, pluginsdk.PluginEvent{
					Type:    string(domain.EventMessageAction),
					Source:  "telegram",
					Payload: payload,
				})
			}
			return &notify.CallbackResponse{ToastText: "指令已接收"}, nil
		},
	}
}

func dispatchEmbyDeleteCallback(ctx context.Context, proc *mediaserver.WebhookProcessor, idStr, action string) (*notify.CallbackResponse, error) {
	if proc == nil {
		return &notify.CallbackResponse{ToastText: "删片审批处理器未启用"}, nil
	}
	id, err := strconv.ParseInt(strings.TrimSpace(idStr), 10, 64)
	if err != nil {
		return &notify.CallbackResponse{ToastText: "无效的删片确认单 ID"}, nil
	}
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "strm", "confirm_strm":
		rec, err := proc.ApproveDelete(ctx, id, false)
		if err != nil {
			return &notify.CallbackResponse{ToastText: "执行失败: " + err.Error()}, nil
		}
		return &notify.CallbackResponse{
			ToastText:    "已仅删除本地 STRM",
			UpdateCard:   true,
			UpdatedTitle: "Emby 删片已确认（仅 STRM）",
			UpdatedText:  fmt.Sprintf("已执行删片确认 #%d（%s）：仅删除本地 STRM，已保留 115 云端源文件。", rec.ID, rec.ItemName),
		}, nil
	case "both", "confirm_both", "cloud":
		rec, err := proc.ApproveDelete(ctx, id, true)
		if err != nil {
			return &notify.CallbackResponse{ToastText: "执行失败: " + err.Error()}, nil
		}
		return &notify.CallbackResponse{
			ToastText:    "已删除 STRM 与 115 云端文件",
			UpdateCard:   true,
			UpdatedTitle: "Emby 删片已确认（含云端）",
			UpdatedText:  fmt.Sprintf("已执行删片确认 #%d（%s）：已清理本地 STRM 及 115 云端文件。", rec.ID, rec.ItemName),
		}, nil
	case "reject", "cancel", "ignore":
		rec, err := proc.RejectDelete(ctx, id)
		if err != nil {
			return &notify.CallbackResponse{ToastText: "操作失败: " + err.Error()}, nil
		}
		return &notify.CallbackResponse{
			ToastText:    "已忽略删片请求",
			UpdateCard:   true,
			UpdatedTitle: "Emby 删片已忽略",
			UpdatedText:  fmt.Sprintf("已忽略删片确认 #%d（%s）：所有本地与云端文件均保持完好。", rec.ID, rec.ItemName),
		}, nil
	default:
		return &notify.CallbackResponse{ToastText: "未知删片动作: " + action}, nil
	}
}

// ==================== 8. MCP 2.0 Backend 适配器 ====================

// NewMCPBackend 将真实 L2/L3 能力注入 MCP 2.0 Server（支撑全部 22 工具 / 4 资源 / 3 提示词）。
func NewMCPBackend(deps Dependencies) *mcp.Backend {
	superuser := "admin"
	if deps.Config != nil && deps.Config.Bootstrap != nil && deps.Config.Bootstrap.Superuser != "" {
		superuser = deps.Config.Bootstrap.Superuser
	}
	return &mcp.Backend{
		Version:   config.AppVersion,
		Superuser: superuser,
		TVRenameFormatHasVariant: func() bool {
			if deps.Config == nil {
				return false
			}
			return strings.Contains(deps.Config.GetString(context.Background(), "TV_RENAME_FORMAT", ""), "variant")
		},
		Media:     &mcpMediaAdapter{deps: deps},
		Torrent:   &mcpTorrentAdapter{deps: deps},
		Subscribe: &mcpSubscribeAdapter{deps: deps},
		Download:  &mcpDownloadAdapter{deps: deps},
		Transfer:  &mcpTransferAdapter{deps: deps},
		Site:      &mcpSiteAdapter{deps: deps},
		Workflow:  &mcpWorkflowAdapter{deps: deps},
		Logs:      &mcpLogAdapter{logs: deps.Logs},
		Events:    deps.Bus,
		Plugins:   NewMCPPluginToolAdapter(deps.PluginManager),
	}
}

type mcpMediaAdapter struct{ deps Dependencies }

func (a *mcpMediaAdapter) Search(ctx context.Context, title, _ string) (*domain.ParsedMedia, []domain.MediaInfo, error) {
	if a.deps.MediaChain == nil {
		return nil, []domain.MediaInfo{}, nil
	}
	parsed, _, _ := a.deps.MediaChain.Recognize(ctx, title, "", nil, false)
	items, err := a.deps.MediaChain.Search(ctx, title, domain.MediaTypeUnknown, 1)
	return parsed, items, err
}

func (a *mcpMediaAdapter) Recognize(ctx context.Context, title, subtitle, _ string) (*domain.ParsedMedia, *domain.MediaInfo, error) {
	if a.deps.MediaChain != nil {
		return a.deps.MediaChain.Recognize(ctx, title, subtitle, nil, false)
	}
	if a.deps.Recognizer != nil {
		p, err := a.deps.Recognizer.Parse(ctx, title, subtitle, nil, false)
		return p, nil, err
	}
	return &domain.ParsedMedia{OrgString: title, Title: title, Type: domain.MediaTypeUnknown}, nil, nil
}

func (a *mcpMediaAdapter) Exists(ctx context.Context, title string, tmdbID int, mtype domain.MediaType, _ *int, server string) (*mcp.MediaExistResult, error) {
	if a.deps.DB == nil {
		return &mcp.MediaExistResult{Exists: false}, nil
	}
	var itemID, srvName string
	var err error
	if tmdbID > 0 {
		q := `SELECT COALESCE(server,''), COALESCE(item_id,'') FROM mediaserveritem WHERE tmdbid = ?`
		args := []any{tmdbID}
		if server != "" {
			q += ` AND server = ?`
			args = append(args, server)
		}
		err = a.deps.DB.QueryRow(ctx, q+` LIMIT 1`, args...).Scan(&srvName, &itemID)
	} else {
		err = a.deps.DB.QueryRow(ctx, `SELECT COALESCE(server,''), COALESCE(item_id,'') FROM mediaserveritem WHERE title = ? LIMIT 1`, title).Scan(&srvName, &itemID)
	}
	if err != nil || itemID == "" {
		return &mcp.MediaExistResult{Exists: false}, nil
	}
	return &mcp.MediaExistResult{Exists: true, Server: srvName, ServerType: srvName, ItemID: itemID}, nil
}

type mcpTorrentAdapter struct{ deps Dependencies }

func (a *mcpTorrentAdapter) Search(ctx context.Context, req mcp.TorrentSearchRequest) ([]mcp.TorrentSearchItem, error) {
	if a.deps.SearchChain == nil {
		return []mcp.TorrentSearchItem{}, nil
	}
	kws := []string{}
	if strings.TrimSpace(req.Title) != "" {
		kws = append(kws, strings.TrimSpace(req.Title))
	}
	items, err := a.deps.SearchChain.SearchStream(ctx, chain.SearchChainParams{
		Keywords:  kws,
		MediaType: req.Type,
		Season:    req.Season,
		SiteIDs:   req.Sites,
	}, nil)
	if err != nil {
		return nil, err
	}
	out := make([]mcp.TorrentSearchItem, 0, len(items))
	for _, it := range items {
		out = append(out, mcp.TorrentSearchItem{
			Torrent: it.Torrent,
			Meta:    it.Parsed,
		})
	}
	return out, nil
}

type mcpSubscribeAdapter struct{ deps Dependencies }

func (a *mcpSubscribeAdapter) List(ctx context.Context, state string) ([]mcp.SubscribeRecord, error) {
	if a.deps.SubscribeRepo == nil {
		return []mcp.SubscribeRecord{}, nil
	}
	list, err := a.deps.SubscribeRepo.ListActiveSubscribes(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]mcp.SubscribeRecord, 0, len(list))
	for _, s := range list {
		if state != "" && s.State != state {
			continue
		}
		out = append(out, toMCPSubscribe(s))
	}
	return out, nil
}

func (a *mcpSubscribeAdapter) Get(ctx context.Context, id int64) (*mcp.SubscribeRecord, error) {
	if a.deps.SubscribeRepo == nil {
		return nil, nil
	}
	s, err := a.deps.SubscribeRepo.GetSubscribe(ctx, id)
	if err != nil || s == nil {
		return nil, err
	}
	r := toMCPSubscribe(s)
	return &r, nil
}

func (a *mcpSubscribeAdapter) Add(ctx context.Context, username string, args map[string]any) (int64, string, error) {
	if a.deps.SubscribeChain == nil {
		return 0, "订阅链未初始化", errors.New("订阅链未初始化")
	}
	name, _ := args["name"].(string)
	mtype, _ := args["type"].(string)
	year, _ := args["year"].(string)
	rec := &chain.SubscribeRecord{
		Name: name, Year: year, Type: domain.NormalizeMediaType(mtype), Username: username, State: chain.SubscribeStateNew,
	}
	id, err := a.deps.SubscribeChain.AddSubscribe(ctx, rec, true, true)
	if err != nil {
		return 0, err.Error(), err
	}
	return id, "添加订阅成功", nil
}

func (a *mcpSubscribeAdapter) Update(ctx context.Context, id int64, safePatch map[string]any) (*mcp.SubscribeRecord, error) {
	if a.deps.SubscribeRepo == nil {
		return nil, errors.New("订阅仓储未初始化")
	}
	s, err := a.deps.SubscribeRepo.GetSubscribe(ctx, id)
	if err != nil || s == nil {
		return nil, errors.New("订阅不存在")
	}
	if v, ok := safePatch["state"].(string); ok {
		s.State = v
	}
	if v, ok := safePatch["keyword"].(string); ok {
		s.Keyword = v
	}
	if v, ok := safePatch["save_path"].(string); ok {
		s.SavePath = v
	}
	if err := a.deps.SubscribeRepo.SaveSubscribe(ctx, s); err != nil {
		return nil, err
	}
	r := toMCPSubscribe(s)
	return &r, nil
}

func (a *mcpSubscribeAdapter) Delete(ctx context.Context, id int64) error {
	return a.deps.DB.DeleteSubscribeByID(ctx, id)
}

func (a *mcpSubscribeAdapter) TriggerSearch(ctx context.Context, id *int64, _ bool) error {
	if a.deps.SubscribeChain == nil || id == nil {
		return nil
	}
	_, err := a.deps.SubscribeChain.ExecuteSubscribeSearch(ctx, *id, "manual", nil)
	return err
}

func toMCPSubscribe(s *chain.SubscribeRecord) mcp.SubscribeRecord {
	se := s.Season
	bv := 0
	if s.BestVersion {
		bv = 1
	}
	return mcp.SubscribeRecord{
		ID: s.ID, Name: s.Name, Year: s.Year, Type: string(s.Type), TMDBID: s.TMDBID,
		Season: &se, State: s.State, TotalEpisode: s.TotalEpisode, LackEpisode: s.LackEpisode,
		Username: s.Username, SavePath: s.SavePath, BestVersion: bv, LastUpdate: s.LastUpdate,
	}
}

type mcpDownloadAdapter struct{ deps Dependencies }

func (a *mcpDownloadAdapter) List(ctx context.Context, dlName string) ([]mcp.DownloadItem, error) {
	if a.deps.Downloader == nil {
		return []mcp.DownloadItem{}, nil
	}
	names := a.deps.Downloader.ListNames()
	if dlName != "" {
		names = []string{dlName}
	}
	out := make([]mcp.DownloadItem, 0)
	for _, n := range names {
		items, err := a.deps.Downloader.ListTorrents(ctx, n, downloader.ListFilter{
			Tags: a.deps.Downloader.RequiredTags(),
		})
		if err != nil {
			continue
		}
		for _, t := range items {
			out = append(out, mcp.DownloadItem{
				Hash: t.Hash, Name: t.Name, Title: t.Name, State: t.State, Progress: t.Progress,
				Size: t.Size, Downloader: n, SavePath: t.SavePath,
			})
		}
	}
	return out, nil
}

func (a *mcpDownloadAdapter) Control(ctx context.Context, hash, action, dlName string) (bool, error) {
	if a.deps.Downloader == nil {
		return false, errors.New("下载器未初始化")
	}
	names := a.deps.Downloader.ListNames()
	if dlName != "" {
		names = []string{dlName}
	}
	for _, n := range names {
		drv, err := a.deps.Downloader.Get(n)
		if err != nil || drv == nil {
			continue
		}
		switch strings.ToLower(action) {
		case "start", "resume":
			if err := drv.StartTorrents(ctx, []string{hash}); err == nil {
				return true, nil
			}
		case "stop", "pause":
			if err := drv.StopTorrents(ctx, []string{hash}); err == nil {
				return true, nil
			}
		case "delete", "remove":
			if _, err := drv.RemoveTorrents(ctx, []string{hash}, false); err == nil {
				return true, nil
			}
		}
	}
	return false, errors.New("操作未命中任何下载器任务")
}

func (a *mcpDownloadAdapter) Add(ctx context.Context, _ string, args map[string]any) (bool, string, any, error) {
	if a.deps.Downloader == nil {
		return false, "下载器未初始化", nil, nil
	}
	enclosure, _ := args["enclosure"].(string)
	dlName, _ := args["downloader"].(string)
	savePath, _ := args["save_path"].(string)
	drv, err := a.deps.Downloader.Get(dlName)
	if err != nil || drv == nil {
		return false, "未找到可用下载器", nil, nil
	}
	opts := downloader.AddOptions{
		SavePath: savePath,
		Tags:     a.deps.Downloader.MergeTorrentTags(nil),
	}
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(enclosure)), "magnet:") {
		opts.Magnet = enclosure
	} else {
		opts.URL = enclosure
	}
	res, err := drv.AddTorrent(ctx, opts)
	if err != nil {
		return false, err.Error(), nil, err
	}
	return true, "已添加下载任务", res, nil
}

func (a *mcpDownloadAdapter) History(ctx context.Context, page, count int) ([]mcp.DownloadHistoryItem, error) {
	rows, err := a.deps.DB.ListDownloadHistory(ctx, page, count)
	if err != nil {
		return nil, err
	}
	out := make([]mcp.DownloadHistoryItem, 0, len(rows))
	for _, r := range rows {
		out = append(out, mcp.DownloadHistoryItem{
			ID: r.ID, Title: r.Title, Type: r.Type, Year: r.Year,
			Downloader: r.Downloader, DownloadHash: r.DownloadHash, Date: r.Date,
		})
	}
	return out, nil
}

type mcpTransferAdapter struct{ deps Dependencies }

func (a *mcpTransferAdapter) Preview(ctx context.Context, args map[string]any) (bool, string, any, error) {
	pathStr, _ := args["path"].(string)
	if a.deps.Recognizer != nil && pathStr != "" {
		parsed, err := a.deps.Recognizer.Parse(ctx, pathStr, "", nil, true)
		if err != nil {
			return false, err.Error(), nil, err
		}
		return true, "ok", parsed, nil
	}
	return true, "ok", map[string]any{"path": pathStr}, nil
}

func (a *mcpTransferAdapter) History(ctx context.Context, title string, status *bool, page, count int) ([]mcp.TransferHistoryItem, error) {
	rows, _, err := a.deps.DB.ListTransferHistory(ctx, title, status, page, count)
	if err != nil {
		return nil, err
	}
	out := make([]mcp.TransferHistoryItem, 0, len(rows))
	for _, r := range rows {
		out = append(out, mcp.TransferHistoryItem{
			ID: r.ID, Src: r.Src, Dest: r.Dest, Mode: r.Mode, Type: r.Type,
			Title: r.Title, Status: r.Status, ErrMsg: r.ErrMsg, Date: r.Date,
		})
	}
	return out, nil
}

func (a *mcpTransferAdapter) Queue(_ context.Context) ([]mcp.TransferQueueJob, error) {
	return []mcp.TransferQueueJob{}, nil
}

func (a *mcpTransferAdapter) RunAsync(ctx context.Context) error {
	if a.deps.Scheduler != nil {
		return a.deps.Scheduler.TriggerAsync(scheduler.JobTransfer)
	}
	return nil
}

type mcpSiteAdapter struct{ deps Dependencies }

func (a *mcpSiteAdapter) List(ctx context.Context, activeOnly bool) ([]mcp.SiteSummary, error) {
	rows, err := a.deps.DB.ListSites(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]mcp.SiteSummary, 0, len(rows))
	for _, r := range rows {
		if activeOnly && !r.IsActive {
			continue
		}
		out = append(out, mcp.SiteSummary{
			ID: r.ID, Name: r.Name, Domain: r.Domain,
			Pri: r.Pri, IsActive: r.IsActive, Public: r.Public != 0,
			RSSConfigured: r.RSS != "", CookieConfigured: r.Cookie != "",
		})
	}
	return out, nil
}

type mcpWorkflowAdapter struct{ deps Dependencies }

func (a *mcpWorkflowAdapter) List(ctx context.Context) ([]mcp.WorkflowSummary, error) {
	rows, err := a.deps.DB.ListWorkflows(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]mcp.WorkflowSummary, 0, len(rows))
	for _, w := range rows {
		out = append(out, mcp.WorkflowSummary{
			ID: w.ID, Name: w.Name, Description: w.Description, TriggerType: w.TriggerType,
			Timer: w.Timer, EventType: w.EventType, State: w.State, RunCount: w.RunCount,
			Result: w.Result, CurrentAction: w.CurrentAction,
		})
	}
	return out, nil
}

func (a *mcpWorkflowAdapter) Get(ctx context.Context, id int64) (*mcp.WorkflowSummary, error) {
	w, err := a.deps.DB.GetWorkflowByID(ctx, id)
	if err != nil || w == nil {
		return nil, err
	}
	return &mcp.WorkflowSummary{
		ID: w.ID, Name: w.Name, Description: w.Description, TriggerType: w.TriggerType,
		Timer: w.Timer, EventType: w.EventType, State: w.State, RunCount: w.RunCount,
		Result: w.Result, CurrentAction: w.CurrentAction,
	}, nil
}

func (a *mcpWorkflowAdapter) Run(ctx context.Context, id int64, fromBegin bool) (bool, string, error) {
	if a.deps.WorkflowEngine == nil {
		return false, "工作流引擎未初始化", nil
	}
	row, err := a.deps.DB.GetWorkflowByID(ctx, id)
	if err != nil || row == nil {
		return false, "工作流不存在", nil
	}
	wf, err := decodeWorkflowFromRow(row)
	if err != nil {
		return false, err.Error(), err
	}
	res := a.deps.WorkflowEngine.Execute(ctx, wf, fromBegin, nil)
	return res.Success, res.ErrMsg, res.Err
}

type mcpLogAdapter struct{ logs *logging.Manager }

func (a *mcpLogAdapter) Query(_ context.Context, params domain.LogQueryParams) (*mcp.LogQueryResult, error) {
	if a.logs == nil {
		return &mcp.LogQueryResult{Items: []domain.LogRecord{}}, nil
	}
	res, err := a.logs.Query(params)
	if err != nil {
		return nil, err
	}
	return &mcp.LogQueryResult{
		HasMore: res.HasMore, Items: res.Items,
	}, nil
}

func decodeWorkflowFromRow(row *db.WorkflowRow) (*workflow.Workflow, error) {
	raw, err := json.Marshal(row)
	if err != nil {
		return nil, err
	}
	var wf workflow.Workflow
	if err := json.Unmarshal(raw, &wf); err != nil {
		return nil, err
	}
	return &wf, nil
}

// ==================== 9. Phase 2 配置加载辅助（NeoLex v2 / TSLM / StructuredFilterProfiles） ====================

// DefaultCategoryYAML 提供二级分类 category.yaml 的标准内置兜底模板。
const DefaultCategoryYAML = `movie:
  动画电影:
    genre_ids: '16'
  华语电影:
    original_language: 'zh,cn,bo,za'
  外语电影:

tv:
  国漫:
    genre_ids: '16'
    origin_country: 'CN,TW,HK'
  日番:
    genre_ids: '16'
    origin_country: 'JP'
  国产剧:
    origin_country: 'CN,TW,HK'
  欧美剧:
    origin_country: 'US,FR,GB,DE,ES,IT,NL,PT,RU,UK'
  日韩剧:
    origin_country: 'JP,KP,KR,TH,IN,SG'
  未分类:
`

// LoadNeoLexOptions 从数据库 systemconfig 读取 NeoLex v2 词表与变体/集数规则配置。
func LoadNeoLexOptions(ctx context.Context, database *db.DB) metainfo.ParseOptions {
	var opts metainfo.ParseOptions
	if database == nil {
		return opts
	}
	readStrings := func(key string, preserveReplaceTrailingSpace bool) []string {
		raw, ok, err := database.GetConfig(ctx, key)
		if err != nil || !ok || raw == nil {
			return nil
		}
		cleanLine := func(s string) (string, bool) {
			noCR := strings.TrimRight(s, "\r\n")
			trimmed := strings.TrimSpace(noCR)
			if trimmed == "" {
				return "", false
			}
			if preserveReplaceTrailingSpace && strings.Contains(noCR, "=>") {
				return strings.TrimLeft(noCR, " \t"), true
			}
			return trimmed, true
		}
		switch v := raw.(type) {
		case []string:
			out := make([]string, 0, len(v))
			for _, it := range v {
				if s, ok := cleanLine(it); ok {
					out = append(out, s)
				}
			}
			return out
		case []any:
			out := make([]string, 0, len(v))
			for _, it := range v {
				if s, ok := cleanLine(fmt.Sprint(it)); ok {
					out = append(out, s)
				}
			}
			return out
		case string:
			lines := strings.Split(v, "\n")
			out := make([]string, 0, len(lines))
			for _, ln := range lines {
				if s, ok := cleanLine(ln); ok {
					out = append(out, s)
				}
			}
			return out
		}
		return nil
	}
	opts.CustomIdentifiers = readStrings("CustomIdentifiers", true)
	opts.CustomReleaseGroups = readStrings("CustomReleaseGroups", false)
	opts.ContentVariantRules = readStrings("ContentVariantRules", false)
	opts.CustomizationMarkers = readStrings("Customization", false)
	if len(opts.CustomizationMarkers) == 0 {
		opts.CustomizationMarkers = readStrings("CustomizationMarkers", false)
	}
	if raw, ok, err := database.GetConfig(ctx, "EpisodeFormatRules"); err == nil && ok && raw != nil {
		if b, err := json.Marshal(raw); err == nil {
			var rules []metainfo.EpisodeFormatRule
			if json.Unmarshal(b, &rules) == nil {
				opts.EpisodeFormatRules = rules
			}
		}
	}
	if raw, ok, err := database.GetConfig(ctx, "WordsSyncSources"); err == nil && ok && raw != nil {
		if b, err := json.Marshal(raw); err == nil {
			var srcs []metainfo.WordsSyncSource
			if json.Unmarshal(b, &srcs) == nil {
				opts.WordsSyncSources = srcs
			}
		}
	}
	return opts
}

// LoadStructuredFilterProfiles 从数据库 systemconfig 加载全部三层过滤洗版规则组。
func LoadStructuredFilterProfiles(ctx context.Context, database *db.DB) []domain.StructuredFilterProfile {
	if database == nil {
		return nil
	}
	raw, ok, err := database.GetConfig(ctx, "StructuredFilterProfiles")
	if err != nil || !ok || raw == nil {
		return nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var profiles []domain.StructuredFilterProfile
	if err := json.Unmarshal(b, &profiles); err != nil {
		return nil
	}
	return profiles
}

// LoadCustomFilterRules 从数据库 systemconfig 加载全部可复用自定义原子规则。
func LoadCustomFilterRules(ctx context.Context, database *db.DB) []domain.CustomFilterRule {
	if database == nil {
		return nil
	}
	raw, ok, err := database.GetConfig(ctx, "CustomFilterRules")
	if err != nil || !ok || raw == nil {
		return nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var rules []domain.CustomFilterRule
	if err := json.Unmarshal(b, &rules); err != nil {
		return nil
	}
	return rules
}

// LoadSceneFilterRuleGroups 从数据库 systemconfig 读取指定场景（Search/Subscribe/BestVersion）的有序过滤规则组名称列表。
func LoadSceneFilterRuleGroups(ctx context.Context, database *db.DB, configKey string) []string {
	if database == nil || strings.TrimSpace(configKey) == "" {
		return nil
	}
	raw, ok, err := database.GetConfig(ctx, configKey)
	if err != nil || !ok || raw == nil {
		return nil
	}
	var names []string
	switch v := raw.(type) {
	case []string:
		names = v
	case []any:
		for _, it := range v {
			if s, ok := it.(string); ok && strings.TrimSpace(s) != "" {
				names = append(names, strings.TrimSpace(s))
			}
		}
	case string:
		for _, s := range strings.Split(v, ",") {
			if t := strings.TrimSpace(s); t != "" {
				names = append(names, t)
			}
		}
	default:
		if b, merr := json.Marshal(raw); merr == nil {
			_ = json.Unmarshal(b, &names)
		}
	}
	return names
}

// SyncAllSceneFilterRuleGroups 将搜索、订阅与洗版三套全局有序规则组同步加载至过滤引擎。
func SyncAllSceneFilterRuleGroups(ctx context.Context, database *db.DB, eng *filter.Engine) {
	if database == nil || eng == nil {
		return
	}
	eng.SetSceneRuleGroups("search", LoadSceneFilterRuleGroups(ctx, database, "SearchFilterRuleGroups"))
	eng.SetSceneRuleGroups("subscribe", LoadSceneFilterRuleGroups(ctx, database, "SubscribeFilterRuleGroups"))
	eng.SetSceneRuleGroups("best_version", LoadSceneFilterRuleGroups(ctx, database, "BestVersionFilterRuleGroups"))
}

// LoadExtModelConfig 从数据库 systemconfig 读取外置 TSLM v1/v2 网关配置（默认 mode=off 零额外延迟）。
func LoadExtModelConfig(ctx context.Context, database *db.DB) extmodel.Config {
	cfg := extmodel.Config{
		Mode:                extmodel.ModeOff,
		ConfidenceThreshold: 0.85,
		Timeout:             3 * time.Second,
		BatchSize:           32,
	}
	if database == nil {
		return cfg
	}
	raw, ok, err := database.GetConfig(ctx, "ExtModelConfig")
	if err != nil || !ok || raw == nil {
		return cfg
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return cfg
	}
	if ep, ok := m["endpoint"].(string); ok {
		cfg.Endpoint = strings.TrimSpace(ep)
	}
	if tok, ok := m["bearer_token"].(string); ok && tok != "" {
		cfg.BearerToken = tok
	} else if tok, ok := m["token"].(string); ok && tok != "" {
		cfg.BearerToken = tok
	}
	if mode, ok := m["mode"].(string); ok && strings.TrimSpace(mode) != "" {
		cfg.Mode = extmodel.Mode(strings.TrimSpace(mode))
	}
	if th, ok := m["confidence_threshold"].(float64); ok && th > 0 && th <= 1 {
		cfg.ConfidenceThreshold = th
	}
	return cfg
}
