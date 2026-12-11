package cloud115

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

// TreeChangeKind 描述目录树增量事件类型。
type TreeChangeKind string

const (
	TreeChangeAdd    TreeChangeKind = "add"
	TreeChangeMove   TreeChangeKind = "move"
	TreeChangeRename TreeChangeKind = "rename"
	TreeChangeDelete TreeChangeKind = "delete"
)

// TreeChangeEvent 描述一次目录树变更（由 LifeEvent 游标或 OpenAPI 低频巡检产生）。
type TreeChangeEvent struct {
	Kind         TreeChangeKind `json:"kind"`
	StorageSlug  string         `json:"storage_slug"`
	RemoteFileID string         `json:"remote_file_id"`
	ParentCID    string         `json:"parent_cid,omitempty"`
	PickCode     string         `json:"pick_code,omitempty"`
	CloudPath    string         `json:"cloud_path"`
	OldCloudPath string         `json:"old_cloud_path,omitempty"`
	FileSize     int64          `json:"file_size,omitempty"`
	SHA1         string         `json:"sha1,omitempty"`
	IsDir        bool           `json:"is_dir"`
	EventTime    int64          `json:"event_time"`
}

// SyncResult 返回一次目录树同步的模式与变更统计。
type SyncResult struct {
	Mode      string            `json:"mode"` // cold_start | life_event | openapi_poll | cid_heal
	Cursor    int64             `json:"cursor"`
	HealedCID []string          `json:"healed_cids,omitempty"`
	Changes   []TreeChangeEvent `json:"changes,omitempty"`
}

// TreeSynchronizer 实现计划 7.1 三层同步目录树：
// 1. 冷启动建树（P2 限速 BFS 分页写 cloud_file_cache）；
// 2. 日常增量双模自适应：Cookie 通道优先拉取 LifeEvent 游标，仅 OpenAPI 自动优雅降级为指定监控目录 P2 低频巡检；
// 3. 游标断层或父路径缺失时仅按受影响单 cid 局部回查自愈，绝不触发全盘扫盘风暴。
type TreeSynchronizer struct {
	mu              sync.RWMutex
	client          *Client
	watchRoots      []WatchRoot // OpenAPI 降级模式下巡检的指定监控根目录
	maxCursorGapSec int64       // 超过该断层秒数视为游标断层并做受影响 cid 局部自愈
	logger          *slog.Logger
}

// SetWatchRoots 线程安全更新监控同步的 115 云端根目录列表（供 OpenAPI 降级巡检及热重载使用）。
func (s *TreeSynchronizer) SetWatchRoots(roots []WatchRoot) {
	if s == nil {
		return
	}
	cp := make([]WatchRoot, len(roots))
	copy(cp, roots)
	s.mu.Lock()
	s.watchRoots = cp
	s.mu.Unlock()
}

// WatchRoots 返回当前生效的监控根目录快照。
func (s *TreeSynchronizer) WatchRoots() []WatchRoot {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	cp := make([]WatchRoot, len(s.watchRoots))
	copy(cp, s.watchRoots)
	return cp
}

// SetLogger 注入 115 目录树同步日志记录器。
func (s *TreeSynchronizer) SetLogger(l *slog.Logger) {
	if s != nil {
		s.logger = l
	}
}

func (s *TreeSynchronizer) activeLogger() *slog.Logger {
	if s == nil {
		return nil
	}
	if s.logger != nil {
		return s.logger
	}
	if s.client != nil {
		return s.client.Logger()
	}
	return nil
}

// WatchRoot 指定监控同步的云端目录。
type WatchRoot struct {
	CID       string `json:"cid"`
	CloudPath string `json:"cloud_path"`
}

func NewTreeSynchronizer(client *Client, watchRoots []WatchRoot) *TreeSynchronizer {
	return &TreeSynchronizer{
		client:          client,
		watchRoots:      watchRoots,
		maxCursorGapSec: 7 * 24 * 3600,
	}
}

// ColdStartBuild Layer 1：冷启动 P2 限速 BFS 遍历指定根路径建立 cloud_file_cache 基准。
func (s *TreeSynchronizer) ColdStartBuild(ctx context.Context, rootCID, rootPath string) (*SyncResult, error) {
	startAt := time.Now()
	logger := s.activeLogger()
	if rootCID == "" {
		rootCID = "0"
	}
	normRoot := normalizeCloudPath(rootPath, true)
	store := s.client.treeStore
	slug := s.client.cfg.StorageSlug

	_ = store.UpsertNode(ctx, CloudTreeNode{
		StorageSlug:  slug,
		RemoteFileID: rootCID,
		ParentCID:    "",
		CloudPath:    normRoot,
		IsDir:        true,
		UpdatedAt:    time.Now(),
	})

	type queueItem struct {
		cid  string
		path string
	}
	queue := []queueItem{{cid: rootCID, path: normRoot}}
	var changes []TreeChangeEvent

	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]

		children, err := s.client.ListDir(ctx, domain.QoSP2Backfill, cur.cid, cur.path)
		if err != nil {
			return nil, err
		}
		for _, ch := range children {
			node := CloudTreeNode{
				StorageSlug:  slug,
				RemoteFileID: ch.FileID,
				ParentCID:    cur.cid,
				PickCode:     ch.PickCode,
				CloudPath:    ch.Path,
				SHA1:         ch.SHA1,
				FileSize:     ch.Size,
				IsDir:        ch.IsDir,
				UpdatedAt:    time.Now(),
			}
			if err := store.UpsertNode(ctx, node); err != nil {
				return nil, err
			}
			changes = append(changes, TreeChangeEvent{
				Kind:         TreeChangeAdd,
				StorageSlug:  slug,
				RemoteFileID: ch.FileID,
				ParentCID:    cur.cid,
				PickCode:     ch.PickCode,
				CloudPath:    ch.Path,
				FileSize:     ch.Size,
				SHA1:         ch.SHA1,
				IsDir:        ch.IsDir,
				EventTime:    ch.ModifyTime,
			})
			if ch.IsDir {
				queue = append(queue, queueItem{cid: ch.FileID, path: ch.Path})
			}
		}
	}

	nowCursor := time.Now().Unix()
	_ = store.SetCursor(ctx, slug, nowCursor)
	if logger != nil {
		logger.InfoContext(ctx, fmt.Sprintf("115 目录树冷启动建树完成：共扫描 %d 项", len(changes)),
			"mode", "cold_start", "root", normRoot, "count", len(changes), "cursor", nowCursor,
			"span_ms", time.Since(startAt).Milliseconds())
	}
	return &SyncResult{
		Mode:    "cold_start",
		Cursor:  nowCursor,
		Changes: changes,
	}, nil
}

// SyncIncremental Layer 2：双模自适应增量同步。
// - 有健康 Cookie 通道 → 走 LifeEvent 游标增量同步；
// - 纯 OpenAPI（无 Cookie 通道）→ 自动优雅降级为指定监控目录 P2 低频巡检。
func (s *TreeSynchronizer) SyncIncremental(ctx context.Context) (*SyncResult, error) {
	startAt := time.Now()
	logger := s.activeLogger()
	if s.client.HasCookieChannel() {
		if ck, ok := s.client.pickCookieHealthy(); ok {
			res, err := s.syncViaLifeEvent(ctx, ck)
			if err == nil {
				s.publishEvents(ctx, res.Changes)
				s.logSyncOutcome(ctx, logger, res, time.Since(startAt).Milliseconds())
				return res, nil
			}
			// 若为风控冻结直接返回，否则若存在 OpenAPI 则降级巡检
			if !s.client.HasOpenAPIChannel() || errorsIsGuard(err) {
				if logger != nil {
					if errorsIsGuard(err) {
						logger.DebugContext(ctx, "115 目录树增量同步因 CloudGuard 冷却暂停", "mode", "life_event", "reason", "guard_frozen")
					} else {
						logger.WarnContext(ctx, "115 LifeEvent 目录树增量同步失败",
							"mode", "life_event", "span_ms", time.Since(startAt).Milliseconds(), "error", err.Error())
					}
				}
				return nil, err
			}
			if logger != nil {
				logger.WarnContext(ctx, "115 LifeEvent 增量同步失败，自动降级为 OpenAPI 监控目录巡检",
					"mode", "openapi_poll", "reason", "life_event_fallback", "error", err.Error())
			}
		}
	}
	res, err := s.syncViaOpenAPIPoll(ctx)
	if err != nil {
		if logger != nil {
			if errorsIsGuard(err) {
				logger.DebugContext(ctx, "115 OpenAPI 目录树巡检因 CloudGuard 冷却暂停", "mode", "openapi_poll", "reason", "guard_frozen")
			} else {
				logger.WarnContext(ctx, "115 OpenAPI 目录树巡检失败",
					"mode", "openapi_poll", "span_ms", time.Since(startAt).Milliseconds(), "error", err.Error())
			}
		}
		return nil, err
	}
	s.publishEvents(ctx, res.Changes)
	s.logSyncOutcome(ctx, logger, res, time.Since(startAt).Milliseconds())
	return res, nil
}

func (s *TreeSynchronizer) logSyncOutcome(ctx context.Context, logger *slog.Logger, res *SyncResult, elapsedMs int64) {
	if logger == nil || res == nil {
		return
	}
	if len(res.Changes) > 0 || len(res.HealedCID) > 0 {
		logger.InfoContext(ctx, fmt.Sprintf("115 目录树增量同步完成（%s）：变更 %d 项，局部自愈 %d 个目录", res.Mode, len(res.Changes), len(res.HealedCID)),
			"mode", res.Mode,
			"count", len(res.Changes),
			"healed", len(res.HealedCID),
			"cursor", res.Cursor,
			"span_ms", elapsedMs,
		)
		return
	}
	logger.DebugContext(ctx, fmt.Sprintf("115 目录树增量同步无变更（%s）", res.Mode),
		"mode", res.Mode, "count", 0, "cursor", res.Cursor, "span_ms", elapsedMs)
}

func errorsIsGuard(err error) bool {
	return err == ErrCloudGuardFrozen || err == ErrCloudGuardTripped
}

type lifeEventItem struct {
	ID         flexString `json:"id"`
	Type       int        `json:"type"` // 1=upload/add, 2=receive, 5=move, 14=rename, 17=delete, 22=new_dir
	FileID     flexString `json:"file_id"`
	ParentID   flexString `json:"parent_id"`
	FileName   string     `json:"file_name"`
	PickCode   string     `json:"pick_code"`
	SHA1       string     `json:"sha1"`
	FileSize   any        `json:"file_size"`
	IsDir      int        `json:"file_category"` // 0=dir, 1=file
	UpdateTime int64      `json:"update_time"`
}

func (s *TreeSynchronizer) syncViaLifeEvent(ctx context.Context, ck *CookieCredential) (*SyncResult, error) {
	if err := s.client.qos.Acquire(ctx, domain.QoSP2Backfill, BucketAPI); err != nil {
		return nil, err
	}
	slug := s.client.cfg.StorageSlug
	store := s.client.treeStore
	cursor, _ := store.GetCursor(ctx, slug)
	now := time.Now().Unix()

	// 游标断层检测：若 cursor 非 0 且已超过断层阈值，只对已知监控根 cid 做局部自愈而非全盘扫描
	var healed []string
	if cursor > 0 && now-cursor > s.maxCursorGapSec {
		var changes []TreeChangeEvent
		for _, wr := range s.watchRoots {
			evs, err := s.HealSingleCID(ctx, wr.CID, wr.CloudPath)
			if err != nil {
				return nil, err
			}
			healed = append(healed, wr.CID)
			changes = append(changes, evs...)
		}
		_ = store.SetCursor(ctx, slug, now)
		return &SyncResult{
			Mode:      "cid_heal",
			Cursor:    now,
			HealedCID: healed,
			Changes:   changes,
		}, nil
	}

	u := fmt.Sprintf("%s/user/life_list?start_time=%d&end_time=%d&limit=200",
		strings.TrimRight(s.client.cfg.WebAPIBaseURL, "/"), cursor, now)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Cookie", ck.Cookie)
	req.Header.Set("User-Agent", DefaultOpenAPIUA)

	resp, err := s.client.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusTooManyRequests {
		s.client.qos.CoolChannel("cookie:"+ck.ID, s.client.cfg.GuardCooldown)
		return nil, ErrCloudGuardTripped
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	var parsed struct {
		State bool `json:"state"`
		Data  struct {
			List       []lifeEventItem `json:"list"`
			NextCursor int64           `json:"next_cursor"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, err
	}
	if !parsed.State {
		return nil, fmt.Errorf("cloud115 LifeEvent 接口未返回成功状态")
	}

	maxTS := cursor
	var changes []TreeChangeEvent
	healedSet := make(map[string]bool)

	for _, item := range parsed.Data.List {
		if item.UpdateTime > maxTS {
			maxTS = item.UpdateTime
		}
		fid := item.FileID.String()
		pid := item.ParentID.String()
		isDir := item.IsDir == 0

		switch item.Type {
		case 17: // delete
			oldNode, _ := store.GetByFileID(ctx, slug, fid)
			oldPath := ""
			if oldNode != nil {
				oldPath = oldNode.CloudPath
			}
			_ = store.DeleteNode(ctx, slug, fid)
			changes = append(changes, TreeChangeEvent{
				Kind:         TreeChangeDelete,
				StorageSlug:  slug,
				RemoteFileID: fid,
				ParentCID:    pid,
				CloudPath:    oldPath,
				OldCloudPath: oldPath,
				IsDir:        isDir,
				EventTime:    item.UpdateTime,
			})
		default:
			parentPath, err := s.resolveParentPathWithHeal(ctx, pid, &healed, healedSet)
			if err != nil {
				continue
			}
			newPath := normalizeCloudPath(path.Join(parentPath, item.FileName), isDir)
			oldNode, _ := store.GetByFileID(ctx, slug, fid)
			oldPath := ""
			if oldNode != nil {
				oldPath = oldNode.CloudPath
			}
			kind := TreeChangeAdd
			if item.Type == 5 {
				kind = TreeChangeMove
			} else if item.Type == 14 {
				kind = TreeChangeRename
			} else if oldNode != nil && oldPath != newPath {
				kind = TreeChangeMove
			}

			_ = store.UpsertNode(ctx, CloudTreeNode{
				StorageSlug:  slug,
				RemoteFileID: fid,
				ParentCID:    pid,
				PickCode:     item.PickCode,
				CloudPath:    newPath,
				SHA1:         item.SHA1,
				FileSize:     parseAnyInt64(item.FileSize),
				IsDir:        isDir,
				UpdatedAt:    time.Now(),
			})
			changes = append(changes, TreeChangeEvent{
				Kind:         kind,
				StorageSlug:  slug,
				RemoteFileID: fid,
				ParentCID:    pid,
				PickCode:     item.PickCode,
				CloudPath:    newPath,
				OldCloudPath: oldPath,
				FileSize:     parseAnyInt64(item.FileSize),
				SHA1:         item.SHA1,
				IsDir:        isDir,
				EventTime:    item.UpdateTime,
			})
		}
	}

	if parsed.Data.NextCursor > maxTS {
		maxTS = parsed.Data.NextCursor
	}
	if maxTS == 0 {
		maxTS = now
	}
	_ = store.SetCursor(ctx, slug, maxTS)
	return &SyncResult{
		Mode:      "life_event",
		Cursor:    maxTS,
		HealedCID: healed,
		Changes:   changes,
	}, nil
}

// resolveParentPathWithHeal 当生活事件引用的 parent_cid 不在本地缓存树中时，触发单 cid 局部自愈。
func (s *TreeSynchronizer) resolveParentPathWithHeal(ctx context.Context, pid string, healed *[]string, healedSet map[string]bool) (string, error) {
	if pid == "" || pid == "0" {
		return "/", nil
	}
	slug := s.client.cfg.StorageSlug
	if node, _ := s.client.treeStore.GetByFileID(ctx, slug, pid); node != nil && node.CloudPath != "" {
		return node.CloudPath, nil
	}
	// 单点回查该 cid 祖先路径并局部自愈
	info, err := s.client.GetInfoByID(ctx, domain.QoSP2Backfill, pid)
	if err != nil || info == nil {
		return "", fmt.Errorf("单点自愈回查 cid=%s 失败", pid)
	}
	var segs []string
	for _, p := range info.Paths {
		if p.Name != "" && p.FileID.String() != "0" {
			segs = append(segs, p.Name)
		}
	}
	if info.FileName != "" {
		segs = append(segs, info.FileName)
	}
	fullPath := normalizeCloudPath("/"+strings.Join(segs, "/"), true)
	_ = s.client.treeStore.UpsertNode(ctx, CloudTreeNode{
		StorageSlug:  slug,
		RemoteFileID: pid,
		CloudPath:    fullPath,
		IsDir:        true,
		UpdatedAt:    time.Now(),
	})
	if !healedSet[pid] {
		healedSet[pid] = true
		*healed = append(*healed, pid)
		// 顺带同步该单 cid 直属子项（绝不全盘扫盘）
		_, _ = s.HealSingleCID(ctx, pid, fullPath)
	}
	return fullPath, nil
}

// HealSingleCID Layer 3：仅刷新单个受影响 cid 的直属子项，计算与缓存树的差异，绝不触发全盘扫描。
func (s *TreeSynchronizer) HealSingleCID(ctx context.Context, cid, dirPath string) ([]TreeChangeEvent, error) {
	if cid == "" {
		cid = "0"
	}
	normDir := normalizeCloudPath(dirPath, true)
	slug := s.client.cfg.StorageSlug
	store := s.client.treeStore

	existingList, err := store.ListChildren(ctx, slug, cid)
	if err != nil {
		return nil, err
	}
	existingByID := make(map[string]CloudTreeNode, len(existingList))
	for _, n := range existingList {
		existingByID[n.RemoteFileID] = n
	}

	remoteList, err := s.client.ListDir(ctx, domain.QoSP2Backfill, cid, normDir)
	if err != nil {
		return nil, err
	}
	seenRemote := make(map[string]bool, len(remoteList))
	var changes []TreeChangeEvent

	for _, item := range remoteList {
		seenRemote[item.FileID] = true
		old, existed := existingByID[item.FileID]
		node := CloudTreeNode{
			StorageSlug:  slug,
			RemoteFileID: item.FileID,
			ParentCID:    cid,
			PickCode:     item.PickCode,
			CloudPath:    item.Path,
			SHA1:         item.SHA1,
			FileSize:     item.Size,
			IsDir:        item.IsDir,
			UpdatedAt:    time.Now(),
		}
		_ = store.UpsertNode(ctx, node)

		if !existed {
			changes = append(changes, TreeChangeEvent{
				Kind:         TreeChangeAdd,
				StorageSlug:  slug,
				RemoteFileID: item.FileID,
				ParentCID:    cid,
				PickCode:     item.PickCode,
				CloudPath:    item.Path,
				FileSize:     item.Size,
				SHA1:         item.SHA1,
				IsDir:        item.IsDir,
				EventTime:    item.ModifyTime,
			})
		} else if old.CloudPath != item.Path {
			changes = append(changes, TreeChangeEvent{
				Kind:         TreeChangeRename,
				StorageSlug:  slug,
				RemoteFileID: item.FileID,
				ParentCID:    cid,
				PickCode:     item.PickCode,
				CloudPath:    item.Path,
				OldCloudPath: old.CloudPath,
				FileSize:     item.Size,
				SHA1:         item.SHA1,
				IsDir:        item.IsDir,
				EventTime:    item.ModifyTime,
			})
		}
	}

	for id, old := range existingByID {
		if !seenRemote[id] {
			_ = store.DeleteNode(ctx, slug, id)
			changes = append(changes, TreeChangeEvent{
				Kind:         TreeChangeDelete,
				StorageSlug:  slug,
				RemoteFileID: id,
				ParentCID:    cid,
				CloudPath:    old.CloudPath,
				OldCloudPath: old.CloudPath,
				IsDir:        old.IsDir,
				EventTime:    time.Now().Unix(),
			})
		}
	}
	return changes, nil
}

// syncViaOpenAPIPoll 纯 OpenAPI 模式降级：仅对用户指定的监控目录执行低频 P2 巡检 diff。
func (s *TreeSynchronizer) syncViaOpenAPIPoll(ctx context.Context) (*SyncResult, error) {
	var allChanges []TreeChangeEvent
	for _, root := range s.WatchRoots() {
		cid := strings.TrimSpace(root.CID)
		if cid == "" && strings.TrimSpace(root.CloudPath) != "" && root.CloudPath != "/" {
			if item, ierr := s.client.GetItemStrict(ctx, root.CloudPath); ierr == nil && item != nil && item.FileID != "" {
				cid = item.FileID
			}
		}
		if cid == "" {
			cid = "0"
		}
		evs, err := s.HealSingleCID(ctx, cid, root.CloudPath)
		if err != nil {
			return nil, err
		}
		allChanges = append(allChanges, evs...)
	}
	now := time.Now().Unix()
	_ = s.client.treeStore.SetCursor(ctx, s.client.cfg.StorageSlug, now)
	return &SyncResult{
		Mode:    "openapi_poll",
		Cursor:  now,
		Changes: allChanges,
	}, nil
}

func (s *TreeSynchronizer) publishEvents(ctx context.Context, changes []TreeChangeEvent) {
	if s.client.cfg.EventPublisher == nil || len(changes) == 0 {
		return
	}
	for _, ev := range changes {
		s.client.cfg.EventPublisher.Publish(ctx, domain.EventCloudLifeEvent, ev)
	}
}
