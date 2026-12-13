package mediaserver

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

// 编译期接口断言：Manager 严格实现 L0 MediaServerReader 与 MediaServerRefresher。
var (
	_ domain.MediaServerReader    = (*Manager)(nil)
	_ domain.MediaServerRefresher = (*Manager)(nil)
)

// Manager 统一管理多个 Emby / Jellyfin / Plex 媒体服务器实例，
// 为 Emby/Jellyfin 挂载 30s 路径防抖批量局部刷新，为 Plex 挂载最长前缀精准局部刷新。
type Manager struct {
	mu        sync.RWMutex
	clients   map[string]ServerClient
	debouncer *RefreshDebouncer
	publisher domain.EventPublisher
	logger    *slog.Logger
}

// SetLogger 注入媒体服务器板块结构化日志记录器（由 L4 装配 ScopeMediaServer）。
func (m *Manager) SetLogger(l *slog.Logger) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.logger = l
	m.mu.Unlock()
}

func (m *Manager) activeLogger() *slog.Logger {
	m.mu.RLock()
	l := m.logger
	m.mu.RUnlock()
	return l
}

func NewManager(debounceWindow time.Duration, publisher domain.EventPublisher) *Manager {
	m := &Manager{
		clients:   make(map[string]ServerClient),
		publisher: publisher,
	}
	m.debouncer = NewRefreshDebouncer(debounceWindow, func(ctx context.Context, serverName string, paths []string) error {
		startAt := time.Now()
		cli, err := m.GetClient(serverName)
		if err != nil {
			if l := m.activeLogger(); l != nil {
				l.WarnContext(ctx, fmt.Sprintf("媒体服[%s]防抖局部刷新跳过：实例不存在", serverName),
					"server", serverName, "count", len(paths), "error", err.Error())
			}
			return err
		}
		err = cli.RefreshByPaths(ctx, paths)
		elapsedMs := time.Since(startAt).Milliseconds()
		if l := m.activeLogger(); l != nil {
			if err != nil {
				l.WarnContext(ctx, fmt.Sprintf("媒体服[%s]防抖局部刷新失败（合并 %d 条路径）", serverName, len(paths)),
					"server", serverName, "type", cli.Config().Type, "count", len(paths), "paths", paths,
					"span_ms", elapsedMs, "error", err.Error())
			} else {
				l.InfoContext(ctx, fmt.Sprintf("媒体服[%s]防抖局部刷新完成（合并 %d 条路径）", serverName, len(paths)),
					"server", serverName, "type", cli.Config().Type, "count", len(paths), "paths", paths,
					"span_ms", elapsedMs)
			}
		}
		if err == nil && m.publisher != nil {
			m.publisher.Publish(ctx, domain.EventMediaServerRefresh, map[string]any{
				"server_name": serverName,
				"paths":       paths,
			})
		}
		return err
	})
	return m
}

// Register 注册或热更新一个媒体服务器实例。
func (m *Manager) Register(cfg ServerConfig) (ServerClient, error) {
	if !cfg.Enabled && cfg.Host == "" {
		return nil, ErrUnsupportedServer
	}
	var cli ServerClient
	switch strings.ToLower(strings.TrimSpace(cfg.Type)) {
	case ServerTypeEmby:
		cli = NewEmbyClient(cfg)
	case ServerTypeJellyfin:
		cli = NewJellyfinClient(cfg)
	case ServerTypePlex:
		cli = NewPlexClient(cfg)
	default:
		return nil, ErrUnsupportedServer
	}
	m.mu.Lock()
	m.clients[cfg.Name] = cli
	m.mu.Unlock()
	return cli, nil
}

// Unregister 移除指定名称的媒体服务器实例（供配置热更新清理已删/禁用实例）。
func (m *Manager) Unregister(name string) {
	m.mu.Lock()
	delete(m.clients, name)
	m.mu.Unlock()
}

// ListNames 返回全部已注册媒体服务器实例名列表。
func (m *Manager) ListNames() []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]string, 0, len(m.clients))
	for name := range m.clients {
		out = append(out, name)
	}
	return out
}

// ListClients 返回全部已注册媒体服务器客户端实例。
func (m *Manager) ListClients() []ServerClient {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]ServerClient, 0, len(m.clients))
	for _, cli := range m.clients {
		out = append(out, cli)
	}
	return out
}

// GetClient 按名称查找实例（serverName 为空时返回首个可用实例）。
func (m *Manager) GetClient(serverName string) (ServerClient, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if serverName != "" {
		if cli, ok := m.clients[serverName]; ok {
			return cli, nil
		}
		return nil, ErrServerNotFound
	}
	for _, cli := range m.clients {
		return cli, nil
	}
	return nil, ErrServerNotFound
}

// GetItemMeta 实现 domain.MediaServerReader.GetItemMeta。
func (m *Manager) GetItemMeta(ctx context.Context, serverName, itemID string) (*domain.MediaServerItemMeta, error) {
	cli, err := m.GetClient(serverName)
	if err != nil {
		return nil, err
	}
	return cli.GetItemMeta(ctx, itemID)
}

// GetNextEpisodes 实现 domain.MediaServerReader.GetNextEpisodes。
func (m *Manager) GetNextEpisodes(ctx context.Context, serverName, itemID string, count int) ([]domain.MediaServerItemMeta, error) {
	cli, err := m.GetClient(serverName)
	if err != nil {
		return nil, err
	}
	return cli.GetNextEpisodes(ctx, itemID, count)
}

// ListUsers 实现 domain.MediaServerReader.ListUsers。
func (m *Manager) ListUsers(ctx context.Context, serverName string) ([]domain.MediaServerUser, error) {
	cli, err := m.GetClient(serverName)
	if err != nil {
		return nil, err
	}
	return cli.ListUsers(ctx)
}

// ScheduleRefresh 实现 domain.MediaServerRefresher.ScheduleRefresh：
// - Emby / Jellyfin：进入 30s 路径防抖批量局部刷新队列；
// - Plex：直接触发最长前缀匹配 /library/sections/{id}/refresh?path=... 精准局部刷新；
// - 若 serverName 为空，则向全部已注册媒体服分别调度。
func (m *Manager) ScheduleRefresh(ctx context.Context, serverName string, targetPath string, _ domain.MediaType) error {
	m.mu.RLock()
	var targets []ServerClient
	if serverName != "" {
		if cli, ok := m.clients[serverName]; ok {
			targets = append(targets, cli)
		}
	} else {
		for _, cli := range m.clients {
			targets = append(targets, cli)
		}
	}
	m.mu.RUnlock()

	if len(targets) == 0 {
		return ErrServerNotFound
	}

	var firstErr error
	logger := m.activeLogger()
	for _, cli := range targets {
		cfg := cli.Config()
		mappedPath := MapLocalPathToServer(targetPath, cfg.PathMappings)
		if cfg.Type == ServerTypePlex {
			startAt := time.Now()
			err := cli.RefreshByPaths(ctx, []string{mappedPath})
			elapsedMs := time.Since(startAt).Milliseconds()
			if err != nil {
				if logger != nil {
					logger.WarnContext(ctx, fmt.Sprintf("Plex[%s]局部刷新失败", cfg.Name),
						"server", cfg.Name, "type", cfg.Type, "count", 1, "paths", []string{mappedPath},
						"span_ms", elapsedMs, "error", err.Error())
				}
				if firstErr == nil {
					firstErr = err
				}
			} else if logger != nil {
				logger.InfoContext(ctx, fmt.Sprintf("Plex[%s]精准局部刷新完成", cfg.Name),
					"server", cfg.Name, "type", cfg.Type, "count", 1, "paths", []string{mappedPath},
					"span_ms", elapsedMs)
			}
			continue
		}
		m.debouncer.Add(cfg.Name, mappedPath)
		if logger != nil {
			logger.DebugContext(ctx, fmt.Sprintf("媒体服[%s]路径已进入 30s 防抖局部刷新队列", cfg.Name),
				"server", cfg.Name, "type", cfg.Type, "path", mappedPath)
		}
	}
	return firstErr
}

// FlushRefreshes 立即排空所有 Emby/Jellyfin 防抖待刷队列。
func (m *Manager) FlushRefreshes(ctx context.Context) error {
	return m.debouncer.FlushAll(ctx)
}

// Close 优雅停机：排空所有尚未发出的局部刷新批次。
func (m *Manager) Close(ctx context.Context) error {
	return m.debouncer.Close(ctx)
}
