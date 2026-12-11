package pluginsdk

import "time"

// 标准可订阅异步事件常量（manifest.events 白名单）。
// 投递语义为「至多一次（at-most-once）」：队列满或插件重启期间事件可能丢失，
// 关键消费方（如自动入库字幕队列）应持久化最后处理的 transfer_id，并在启动后调用 /host/v1/transfer/history?since_id= 补拉。
const (
	EventTransferComplete = "transfer.complete"
	EventSubscribeMatched = "subscribe.matched"
	EventDownloadAdded    = "download.added"
	EventMediaScraped     = "media.scraped"
	EventMessageAction    = "message.action"
)

var knownPluginEvents = map[string]struct{}{
	EventTransferComplete: {},
	EventSubscribeMatched: {},
	EventDownloadAdded:    {},
	EventMediaScraped:     {},
	EventMessageAction:    {},
}

// IsKnownPluginEvent 判断事件名是否属于 Plugin API v1 标准可订阅事件。
func IsKnownPluginEvent(eventType string) bool {
	_, ok := knownPluginEvents[eventType]
	return ok
}

// KnownPluginEvents 返回所有可订阅标准事件名称列表。
func KnownPluginEvents() []string {
	return []string{
		EventTransferComplete,
		EventSubscribeMatched,
		EventDownloadAdded,
		EventMediaScraped,
		EventMessageAction,
	}
}

// PluginEvent 表示宿主与插件之间传递的异步事件信封（不直接暴露宿主内部 domain.Event）。
type PluginEvent struct {
	Seq        uint64         `json:"seq,omitempty"`
	ID         string         `json:"id,omitempty"`
	Type       string         `json:"type"`
	PrimaryKey string         `json:"primary_key,omitempty"`
	Source     string         `json:"source,omitempty"`
	TraceID    string         `json:"trace_id,omitempty"`
	Timestamp  time.Time      `json:"timestamp,omitempty"`
	Payload    map[string]any `json:"payload,omitempty"`
}

// TransferCompleteEventData 是 transfer.complete 事件的标准脱敏载荷 DTO。
type TransferCompleteEventData struct {
	TransferID  int64  `json:"transfer_id"`
	SrcPath     string `json:"src_path,omitempty"`
	DestPath    string `json:"dest_path,omitempty"`
	DestStorage string `json:"dest_storage,omitempty"`
	CloudPath   string `json:"cloud_path,omitempty"`
	StrmPath    string `json:"strm_path,omitempty"`
	Title       string `json:"title,omitempty"`
	Year        string `json:"year,omitempty"`
	MediaType   string `json:"media_type,omitempty"`
	TMDBID      int    `json:"tmdb_id,omitempty"`
	Season      *int   `json:"season,omitempty"`
	Episode     *int   `json:"episode,omitempty"`
	Success     bool   `json:"success"`
}

// SubscribeMatchedEventData 是 subscribe.matched 事件的标准脱敏载荷 DTO。
type SubscribeMatchedEventData struct {
	SubscribeID  int64  `json:"subscribe_id"`
	Title        string `json:"title,omitempty"`
	Year         string `json:"year,omitempty"`
	MediaType    string `json:"media_type,omitempty"`
	TMDBID       int    `json:"tmdb_id,omitempty"`
	Season       *int   `json:"season,omitempty"`
	TorrentTitle string `json:"torrent_title,omitempty"`
	Site         string `json:"site,omitempty"`
}

// DownloadAddedEventData 是 download.added 事件的标准脱敏载荷 DTO。
type DownloadAddedEventData struct {
	DownloadHash string `json:"download_hash"`
	Downloader   string `json:"downloader,omitempty"`
	Title        string `json:"title,omitempty"`
	SavePath     string `json:"save_path,omitempty"`
	Size         int64  `json:"size,omitempty"`
	SubscribeID  int64  `json:"subscribe_id,omitempty"`
}

// MediaScrapedEventData 是 media.scraped 事件的标准脱敏载荷 DTO。
type MediaScrapedEventData struct {
	TargetPath string `json:"target_path"`
	Title      string `json:"title,omitempty"`
	Year       string `json:"year,omitempty"`
	MediaType  string `json:"media_type,omitempty"`
	TMDBID     int    `json:"tmdb_id,omitempty"`
	Season     *int   `json:"season,omitempty"`
	Episode    *int   `json:"episode,omitempty"`
}
