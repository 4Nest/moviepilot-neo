package pluginhost

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

const (
	// EventQueueCapacity 是每个插件的异步事件有界队列容量（超出直接丢弃，不阻塞 L1 EventBus）。
	EventQueueCapacity = 64
	// EventDeliveryTimeout 是单次向插件 /_internal/event 投递事件的硬超时上限。
	EventDeliveryTimeout = 2 * time.Second
)

// BindEventBus 订阅 L1 EventBus 并按 manifest.events 白名单将标准事件扇出到各运行中插件。
// 投递语义为「至多一次（at-most-once）」：每插件有界队列 64、单次 2s 超时，队列满或重启期间事件不阻塞主流程。
func (m *Manager) BindEventBus(bus domain.EventBus) func() {
	if bus == nil {
		return func() {}
	}
	unsub := bus.SubscribeAll(func(_ context.Context, ev domain.Event) {
		pluginEv, ok := m.convertDomainEvent(ev)
		if !ok {
			return
		}
		m.EnqueueEvent(pluginEv)
	})
	return unsub
}

// convertDomainEvent 将宿主 L1 domain.Event 转换为脱敏、稳定的 pluginsdk.PluginEvent DTO，不直接暴露内部结构体。
func (m *Manager) convertDomainEvent(ev domain.Event) (pluginsdk.PluginEvent, bool) {
	evType := strings.TrimSpace(string(ev.Type))
	// 仅转换 Plugin API v1 白名单事件（兼容 domain 中可能使用的 subscribe.complete/added 与自定义 media.scraped）
	if !pluginsdk.IsKnownPluginEvent(evType) {
		return pluginsdk.PluginEvent{}, false
	}

	payloadMap := toPayloadMap(ev.Payload)
	cleanPayload, primaryKey := sanitizeEventPayload(evType, payloadMap)

	ts := ev.Timestamp
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	return pluginsdk.PluginEvent{
		Seq:        m.eventSeq.Add(1),
		ID:         ev.ID,
		Type:       evType,
		PrimaryKey: primaryKey,
		Source:     ev.Source,
		TraceID:    ev.TraceID,
		Timestamp:  ts,
		Payload:    cleanPayload,
	}, true
}

// EnqueueEvent 将事件非阻塞扇出至所有订阅该事件且正在运行的插件有界队列（容量 64，满则丢弃）。
func (m *Manager) EnqueueEvent(ev pluginsdk.PluginEvent) {
	if ev.Type == "" {
		return
	}
	if ev.Seq == 0 {
		ev.Seq = m.eventSeq.Add(1)
	}
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	}

	targets := m.runningEventPlugins(ev.Type)
	for _, mp := range targets {
		mp.mu.RLock()
		ch := mp.eventCh
		pid := mp.manifest.ID
		mp.mu.RUnlock()
		if ch == nil {
			continue
		}
		select {
		case ch <- ev:
		default:
			m.logHost("WARN", "plugin:"+pid, "插件异步事件队列已满，按至多一次语义丢弃事件", map[string]any{
				"event_type":  ev.Type,
				"seq":         ev.Seq,
				"primary_key": ev.PrimaryKey,
			})
		}
	}
}

// startPluginEventWorker 为运行中的插件启动独立事件消费协程（随插件停止干净退出）。
func (m *Manager) startPluginEventWorker(mp *managedPlugin) (chan pluginsdk.PluginEvent, context.CancelFunc, chan struct{}) {
	ch := make(chan pluginsdk.PluginEvent, EventQueueCapacity)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-ctx.Done():
				return
			case ev := <-ch:
				mp.mu.RLock()
				rt := mp.runtime
				state := mp.state
				pid := mp.manifest.ID
				mp.mu.RUnlock()
				if state != StateRunning || rt == nil || rt.Client() == nil {
					continue
				}
				evCtx, evCancel := context.WithTimeout(ctx, EventDeliveryTimeout)
				err := callPluginJSON(evCtx, rt.Client(), rt.Token(), http.MethodPost, "/_internal/event", ev, nil)
				evCancel()
				if err != nil {
					m.logHost("WARN", "plugin:"+pid, "异步投递插件事件失败", map[string]any{
						"event_type":  ev.Type,
						"seq":         ev.Seq,
						"primary_key": ev.PrimaryKey,
						"error":       err.Error(),
					})
				}
			}
		}
	}()
	return ch, cancel, done
}

func (m *Manager) runningEventPlugins(eventType string) []*managedPlugin {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var targets []*managedPlugin
	for _, mp := range m.plugins {
		mp.mu.RLock()
		ok := mp.state == StateRunning && mp.runtime != nil && mp.manifest.SubscribesEvent(eventType)
		mp.mu.RUnlock()
		if ok {
			targets = append(targets, mp)
		}
	}
	return targets
}

func toPayloadMap(v any) map[string]any {
	if v == nil {
		return map[string]any{}
	}
	if m, ok := v.(map[string]any); ok {
		out := make(map[string]any, len(m))
		for k, val := range m {
			out[k] = val
		}
		return out
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return map[string]any{}
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil || out == nil {
		return map[string]any{}
	}
	return out
}

func sanitizeEventPayload(evType string, in map[string]any) (map[string]any, string) {
	switch evType {
	case pluginsdk.EventTransferComplete:
		dto := pluginsdk.TransferCompleteEventData{
			TransferID:  anyToInt64(firstAny(in["transfer_id"], in["id"])),
			SrcPath:     anyToString(in["src_path"]),
			DestPath:    anyToString(in["dest_path"]),
			DestStorage: anyToString(in["dest_storage"]),
			CloudPath:   anyToString(in["cloud_path"]),
			StrmPath:    anyToString(in["strm_path"]),
			Title:       anyToString(in["title"]),
			Year:        anyToString(in["year"]),
			MediaType:   anyToString(firstAny(in["media_type"], in["type"])),
			TMDBID:      int(anyToInt64(firstAny(in["tmdb_id"], in["tmdbid"]))),
			Season:      anyToIntPtr(in["season"]),
			Episode:     anyToIntPtr(in["episode"]),
			Success:     anyToBoolDefault(in["success"], anyToBoolDefault(in["status"], true)),
		}
		pk := ""
		if dto.TransferID > 0 {
			pk = fmt.Sprintf("%d", dto.TransferID)
		} else if dto.DestPath != "" {
			pk = dto.DestPath
		}
		return toPayloadMap(dto), pk

	case pluginsdk.EventSubscribeMatched:
		dto := pluginsdk.SubscribeMatchedEventData{
			SubscribeID:  anyToInt64(firstAny(in["subscribe_id"], in["id"])),
			Title:        anyToString(firstAny(in["title"], in["name"])),
			Year:         anyToString(in["year"]),
			MediaType:    anyToString(firstAny(in["media_type"], in["type"])),
			TMDBID:       int(anyToInt64(firstAny(in["tmdb_id"], in["tmdbid"]))),
			Season:       anyToIntPtr(in["season"]),
			TorrentTitle: anyToString(in["torrent_title"]),
			Site:         anyToString(in["site"]),
		}
		pk := ""
		if dto.SubscribeID > 0 {
			pk = fmt.Sprintf("%d", dto.SubscribeID)
		}
		return toPayloadMap(dto), pk

	case pluginsdk.EventDownloadAdded:
		dto := pluginsdk.DownloadAddedEventData{
			DownloadHash: anyToString(firstAny(in["download_hash"], in["hash"])),
			Downloader:   anyToString(in["downloader"]),
			Title:        anyToString(firstAny(in["title"], in["name"])),
			SavePath:     anyToString(in["save_path"]),
			Size:         anyToInt64(in["size"]),
			SubscribeID:  anyToInt64(in["subscribe_id"]),
		}
		return toPayloadMap(dto), dto.DownloadHash

	case pluginsdk.EventMediaScraped:
		dto := pluginsdk.MediaScrapedEventData{
			TargetPath: anyToString(firstAny(in["target_path"], in["path"], in["dest_path"])),
			Title:      anyToString(in["title"]),
			Year:       anyToString(in["year"]),
			MediaType:  anyToString(firstAny(in["media_type"], in["type"])),
			TMDBID:     int(anyToInt64(firstAny(in["tmdb_id"], in["tmdbid"]))),
			Season:     anyToIntPtr(in["season"]),
			Episode:    anyToIntPtr(in["episode"]),
		}
		return toPayloadMap(dto), dto.TargetPath

	default:
		// message.action 等：清理潜在敏感凭据键后透传
		clean := make(map[string]any, len(in))
		for k, v := range in {
			lk := strings.ToLower(k)
			if strings.Contains(lk, "cookie") || strings.Contains(lk, "password") || strings.Contains(lk, "api_key") || strings.Contains(lk, "apikey") || strings.Contains(lk, "secret") {
				continue
			}
			clean[k] = v
		}
		return clean, anyToString(firstAny(in["original_message_id"], in["id"]))
	}
}

func firstAny(vals ...any) any {
	for _, v := range vals {
		if v == nil {
			continue
		}
		if s, ok := v.(string); ok && strings.TrimSpace(s) == "" {
			continue
		}
		return v
	}
	return nil
}

func anyToString(v any) string {
	if v == nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		return x
	case fmt.Stringer:
		return x.String()
	default:
		return fmt.Sprintf("%v", v)
	}
}

func anyToInt64(v any) int64 {
	switch x := v.(type) {
	case int:
		return int64(x)
	case int64:
		return x
	case int32:
		return int64(x)
	case float64:
		return int64(x)
	case json.Number:
		n, _ := x.Int64()
		return n
	default:
		return 0
	}
}

func anyToIntPtr(v any) *int {
	if v == nil {
		return nil
	}
	n := int(anyToInt64(v))
	if n == 0 {
		switch x := v.(type) {
		case int:
			return &x
		case float64:
			i := int(x)
			return &i
		default:
			return nil
		}
	}
	return &n
}

func anyToBoolDefault(v any, def bool) bool {
	if b, ok := v.(bool); ok {
		return b
	}
	return def
}
