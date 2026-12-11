package pluginsdk

// 宿主向插件子进程注入的标准环境变量。
const (
	EnvPluginID      = "MP_PLUGIN_ID"
	EnvPluginSocket  = "MP_PLUGIN_SOCKET"
	EnvHostSocket    = "MP_HOST_SOCKET"
	EnvHostToken     = "MP_HOST_TOKEN"
	EnvPluginDir     = "MP_PLUGIN_DIR"
	EnvParentWatch   = "MP_PARENT_WATCH"   // 宿主设为 "stdin" 时，SDK 监听 stdin EOF 自动优雅退出
	EnvPluginDataDir = "MP_PLUGIN_DATA_DIR" // 插件持久化私有目录 <CONFIG_DIR>/plugin_data/<id>
	EnvPluginTempDir = "MP_PLUGIN_TEMP_DIR" // 插件临时工作目录 <CONFIG_DIR>/plugin_tmp/<id>（启动时清 24h 前文件）
	EnvCoreVersion   = "MP_CORE_VERSION"    // 当前宿主核心版本号（如 v2.0.0-go）
	EnvPluginBinPref = "MP_PLUGIN_BIN_"     // 探测到的外部依赖二进制路径环境变量前缀（如 MP_PLUGIN_BIN_FFMPEG）
)

// 内部 HTTP 头名称（所有入站 X-MP-* 与 Authorization/Cookie 均由宿主透明代理清洗后重新注入）。
const (
	HeaderPluginToken   = "X-Plugin-Token"
	HeaderMPPluginToken = "X-MP-Plugin-Token"
	HeaderActor         = "X-MP-Actor"
	HeaderRole          = "X-MP-Role" // admin | user
	HeaderIsSuperuser   = "X-MP-Is-Superuser"
	HeaderTraceID       = "X-MP-Trace-ID"
	HeaderCallerPlugin  = "X-MP-Caller-Plugin"
	HeaderCallDepth     = "X-MP-Call-Depth"
)

// APIResponse 是 MoviePilot 插件动作标准响应信封。
type APIResponse struct {
	Success bool   `json:"success"`
	Message string `json:"message,omitempty"`
	Data    any    `json:"data,omitempty"`
}

// InitRequest 由宿主在握手后下发给插件，包含当前持久化配置与运行环境上下文。
type InitRequest struct {
	PluginID         string         `json:"plugin_id"`
	StorageNamespace string         `json:"storage_namespace"`
	Superuser        string         `json:"superuser"`
	CoreVersion      string         `json:"core_version,omitempty"`
	DataDir          string         `json:"data_dir,omitempty"`
	TempDir          string         `json:"temp_dir,omitempty"`
	Config           map[string]any `json:"config,omitempty"`
}

// InitResponse 是插件初始化响应。
type InitResponse struct {
	OK         bool             `json:"ok"`
	Enabled    bool             `json:"enabled"`
	Message    string           `json:"message,omitempty"`
	SidebarNav []SidebarNavItem `json:"sidebar_nav,omitempty"`
	CronJobs   []CronJobSpec    `json:"cron_jobs,omitempty"`
}

// HealthResponse 是插件健康心跳响应。
type HealthResponse struct {
	OK         bool             `json:"ok"`
	PluginID   string           `json:"plugin_id"`
	Version    string           `json:"version"`
	APIVersion int              `json:"api_version,omitempty"`
	Enabled    bool             `json:"enabled"`
	UptimeSec  int64            `json:"uptime_sec"`
	SidebarNav []SidebarNavItem `json:"sidebar_nav,omitempty"`
	CronJobs   []CronJobSpec    `json:"cron_jobs,omitempty"`
}

// AuthInterceptRequest 是宿主派发给插件的同步登录拦截入参（超管已由宿主无条件豁免）。
type AuthInterceptRequest struct {
	Username    string         `json:"username"`
	Channel     string         `json:"channel"` // Emby | Local | ...
	Service     string         `json:"service,omitempty"`
	ClientIP    string         `json:"client_ip,omitempty"`
	IsSuperuser bool           `json:"is_superuser,omitempty"`
	Extra       map[string]any `json:"extra,omitempty"`
}

// HookResponse 是同步拦截 Hook（AuthIntercept / SubscribeIntercept）的统一响应。
type HookResponse struct {
	Allow           bool           `json:"allow"`
	Reason          string         `json:"reason,omitempty"`
	Source          string         `json:"source,omitempty"`
	ModifiedPayload map[string]any `json:"modified_payload,omitempty"`
}

// SubscribeInterceptRequest 是宿主派发给插件的同步订阅拦截入参。
type SubscribeInterceptRequest struct {
	Username    string         `json:"username"`
	IsSuperuser bool           `json:"is_superuser,omitempty"`
	Season      *int           `json:"season,omitempty"`
	EpisodeGrp  string         `json:"episode_group,omitempty"`
	MediaInfo   map[string]any `json:"mediainfo,omitempty"`
	Payload     map[string]any `json:"payload,omitempty"`
}

// CronTriggerRequest 是宿主触发插件声明的定时任务时传入的载荷。
type CronTriggerRequest struct {
	JobID     string `json:"job_id"`
	Triggered string `json:"triggered"`
}

// ---------------- 宿主受权能力 DTO（/host/v1/*） ----------------

// KVEntry 表示 plugindata 命名空间中的一条键值记录。
type KVEntry struct {
	Key   string `json:"key"`
	Value any    `json:"value"`
	Found bool   `json:"found"`
}

// DownloaderSnapshot 表示单个下载器实例的实时种子与磁盘空间快照。
type DownloaderSnapshot struct {
	Name          string           `json:"name"`
	Type          string           `json:"type"` // qbittorrent | transmission
	FreeSpace     *float64         `json:"free_space,omitempty"`
	TotalSpace    *float64         `json:"total_space,omitempty"`
	DownloadSpeed float64          `json:"download_speed"`
	UploadSpeed   float64          `json:"upload_speed"`
	Torrents      []map[string]any `json:"torrents"`
	Error         string           `json:"error,omitempty"`
}

// DeleteTorrentRequest 表示请求宿主通过下载器删除单个种子。
type DeleteTorrentRequest struct {
	Downloader  string `json:"downloader"`
	Hash        string `json:"hash"`
	DeleteFiles bool   `json:"delete_files"`
}

// DeleteTorrentResponse 是删种结果。
type DeleteTorrentResponse struct {
	Deleted bool   `json:"deleted"`
	Message string `json:"message,omitempty"`
}

// TransferSafetyItem 表示宿主单次 SQL（transferhistory LEFT JOIN strm_record）返回的已整理安全记录。
type TransferSafetyItem struct {
	TransferID    int64  `json:"transfer_id"`
	DownloadHash  string `json:"download_hash,omitempty"`
	SrcPath       string `json:"src_path"`
	DestPath      string `json:"dest_path,omitempty"`
	DestStorage   string `json:"dest_storage"`
	CloudUploaded bool   `json:"cloud_uploaded"`
	CloudPath     string `json:"cloud_path,omitempty"`
	StrmPath      string `json:"strm_path,omitempty"`
	Status        bool   `json:"status"`
}

// EmbyFolder 表示 Emby 媒体库文件夹信息。
type EmbyFolder struct {
	ID    string `json:"id"`
	RawID string `json:"raw_id,omitempty"`
	Name  string `json:"name"`
}

// EmbyUserSummary 表示 Emby 用户详细或摘要视图。
type EmbyUserSummary struct {
	ID                      string         `json:"id"`
	Name                    string         `json:"name"`
	HasPassword             bool           `json:"has_password"`
	IsAdmin                 bool           `json:"is_admin"`
	IsDisabled              bool           `json:"is_disabled"`
	IsHidden                bool           `json:"is_hidden"`
	EnableAllFolders        bool           `json:"enable_all_folders"`
	EnabledFolders          []string       `json:"enabled_folders"`
	EnableRemoteAccess      bool           `json:"enable_remote_access"`
	EnableDownloading       bool           `json:"enable_downloading"`
	EnableVideoTranscoding  bool           `json:"enable_video_transcoding"`
	EnableAudioTranscoding  bool           `json:"enable_audio_transcoding"`
	SimultaneousStreamLimit int            `json:"simultaneous_stream_limit"`
	LastLoginDate           *string        `json:"last_login_date,omitempty"`
	LastActivityDate        *string        `json:"last_activity_date,omitempty"`
	RawPolicy               map[string]any `json:"raw_policy,omitempty"`
}

// EmbyServerInfo 表示单个 Emby 服务器的用户与媒体库快照。
type EmbyServerInfo struct {
	Name    string            `json:"name"`
	Users   []EmbyUserSummary `json:"users"`
	Folders []EmbyFolder      `json:"folders"`
}

// CreateEmbyUserRequest 请求宿主在 Emby 上新建用户。
type CreateEmbyUserRequest struct {
	Server         string         `json:"server,omitempty"`
	Name           string         `json:"name"`
	Password       string         `json:"password,omitempty"`
	CopyFromUserID string         `json:"copy_from_user_id,omitempty"`
	PolicyUpdates  map[string]any `json:"policy_updates,omitempty"`
}

// CreateEmbyUserResponse 创建 Emby 用户返回。
type CreateEmbyUserResponse struct {
	Success bool             `json:"success"`
	Message string           `json:"message,omitempty"`
	Server  string           `json:"server,omitempty"`
	User    *EmbyUserSummary `json:"user,omitempty"`
}

// UpdateEmbyUserRequest 请求宿主更新 Emby 用户的名称、密码或策略。
type UpdateEmbyUserRequest struct {
	Server         string         `json:"server,omitempty"`
	UserID         string         `json:"user_id"`
	NewName        string         `json:"new_name,omitempty"`
	ChangePassword bool           `json:"change_password,omitempty"`
	NewPassword    string         `json:"new_password,omitempty"`
	PolicyUpdates  map[string]any `json:"policy_updates,omitempty"`
}

// DeleteEmbyUserRequest 请求宿主从 Emby 删除指定用户。
type DeleteEmbyUserRequest struct {
	Server string `json:"server"`
	UserID string `json:"user_id"`
}

// MPUserSummary 表示本地 MoviePilot 用户摘要（不含密码哈希）。
type MPUserSummary struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	IsActive    bool   `json:"is_active"`
	IsSuperuser bool   `json:"is_superuser"`
}

// SetMPUserStatusRequest 启用或禁用本地用户。
type SetMPUserStatusRequest struct {
	Username string `json:"username"`
	IsActive bool   `json:"is_active"`
}

// RenameMPUserRequest 改名全表级联迁移请求。
type RenameMPUserRequest struct {
	OldUsername string `json:"old_username"`
	NewUsername string `json:"new_username"`
}

// DeleteMPUserRequest 删除本地用户请求。
type DeleteMPUserRequest struct {
	Username string `json:"username"`
}

// SubscribeItem 表示订阅记录摘要。
type SubscribeItem struct {
	ID           int64  `json:"id"`
	Name         string `json:"name"`
	Year         string `json:"year,omitempty"`
	Type         string `json:"type"` // 电影 | 电视剧
	Season       *int   `json:"season,omitempty"`
	Poster       string `json:"poster,omitempty"`
	State        string `json:"state,omitempty"`
	TotalEpisode *int   `json:"total_episode,omitempty"`
	LackEpisode  *int   `json:"lack_episode,omitempty"`
	Date         string `json:"date,omitempty"`
	LastUpdate   string `json:"last_update,omitempty"`
	Username     string `json:"username,omitempty"`
}

// SubscribeExistsRequest 校验用户是否已存在同媒体订阅。
type SubscribeExistsRequest struct {
	Username     string `json:"username"`
	Type         string `json:"type"`
	TMDBID       *int   `json:"tmdbid,omitempty"`
	DoubanID     string `json:"doubanid,omitempty"`
	BangumiID    *int   `json:"bangumiid,omitempty"`
	AniListID    *int   `json:"anilistid,omitempty"`
	MediaSource  string `json:"media_source,omitempty"`
	MediaID      string `json:"media_id,omitempty"`
	Season       *int   `json:"season,omitempty"`
	EpisodeGroup string `json:"episode_group,omitempty"`
}

// AddSubscribeRequest 请求宿主正式提交订阅（带 skip_intercept 防止递归审批）。
type AddSubscribeRequest struct {
	Title         string   `json:"title"`
	Year          string   `json:"year,omitempty"`
	Type          string   `json:"type"`
	TMDBID        *int     `json:"tmdbid,omitempty"`
	IMDBID        string   `json:"imdbid,omitempty"`
	TVDBID        *int     `json:"tvdbid,omitempty"`
	DoubanID      string   `json:"doubanid,omitempty"`
	BangumiID     *int     `json:"bangumiid,omitempty"`
	AniListID     *int     `json:"anilistid,omitempty"`
	MediaIDRaw    string   `json:"mediaid,omitempty"`
	MediaSource   string   `json:"media_source,omitempty"`
	MediaID       string   `json:"media_id,omitempty"`
	EpisodeGroup  string   `json:"episode_group,omitempty"`
	Season        *int     `json:"season,omitempty"`
	Poster        string   `json:"poster,omitempty"`
	Backdrop      string   `json:"backdrop,omitempty"`
	Vote          *float64 `json:"vote,omitempty"`
	Description   string   `json:"description,omitempty"`
	TotalEpisode  *int     `json:"total_episode,omitempty"`
	BestVersion   int      `json:"best_version,omitempty"`
	Username      string   `json:"username"`
	ExistOK       bool     `json:"exist_ok"`
	OwnerScope    bool     `json:"owner_scope"`
	SkipIntercept bool     `json:"skip_intercept"`
}

// AddSubscribeResponse 正式提交订阅返回。
type AddSubscribeResponse struct {
	Success     bool   `json:"success"`
	SubscribeID int64  `json:"subscribe_id,omitempty"`
	Message     string `json:"message,omitempty"`
}

// DeleteUserSubscribesRequest 删除指定用户的全部个人订阅并广播 SubscribeDeleted。
type DeleteUserSubscribesRequest struct {
	Username string `json:"username"`
}

// DeleteUserSubscribesResponse 返回清理条数与已删 ID 列表。
type DeleteUserSubscribesResponse struct {
	DeletedCount int     `json:"deleted_count"`
	DeletedIDs   []int64 `json:"deleted_ids,omitempty"`
}

// NotifyButton 描述消息交互内联按钮。
type NotifyButton struct {
	Text         string `json:"text"`
	CallbackData string `json:"callback_data,omitempty"`
	URL          string `json:"url,omitempty"`
}

// NotifyMessageRequest 发送或原地编辑通知请求。
type NotifyMessageRequest struct {
	Channel   string           `json:"channel,omitempty"` // telegram | wechat | apppush | webhook
	Source    string           `json:"source,omitempty"`
	MType     string           `json:"mtype,omitempty"`
	Title     string           `json:"title"`
	Text      string           `json:"text"`
	Image     string           `json:"image,omitempty"`
	Link      string           `json:"link,omitempty"`
	UserID    string           `json:"userid,omitempty"`
	ChatID    string           `json:"chat_id,omitempty"`
	MessageID string           `json:"message_id,omitempty"`
	Buttons   [][]NotifyButton `json:"buttons,omitempty"`
}

// NotifySendResponse 返回发信渠道与用于后续原地编辑的 message_id。
type NotifySendResponse struct {
	Success   bool   `json:"success"`
	Source    string `json:"source,omitempty"`
	ChatID    string `json:"chat_id,omitempty"`
	MessageID string `json:"message_id,omitempty"`
	Message   string `json:"message,omitempty"`
}

// CheckTGApproverRequest 请求宿主判定某个 Telegram 点击者是否具备审批管理员权限。
type CheckTGApproverRequest struct {
	UserID       string `json:"userid"`
	Username     string `json:"username,omitempty"`
	Source       string `json:"source,omitempty"`
	PluginChatID string `json:"plugin_chat_id,omitempty"`
}

// CheckTGApproverResponse 审批权限核验结果。
type CheckTGApproverResponse struct {
	Authorized bool `json:"authorized"`
}

// ---------------- 阶段 B：海拉鲁级能力桥 DTO ----------------

// DirectoryMapping 表示宿主已配置的下载/媒体库/STRM 目录映射（只含路径与存储类型，不含任何凭据）。
type DirectoryMapping struct {
	Name            string `json:"name"`
	Storage         string `json:"storage"`                   // local | u115 | ...
	LibraryStorage  string `json:"library_storage,omitempty"` // local | u115 | ...
	DownloadPath    string `json:"download_path,omitempty"`
	LibraryPath     string `json:"library_path,omitempty"`
	StrmPath        string `json:"strm_path,omitempty"`
	MediaType       string `json:"media_type,omitempty"`
	MediaCategory   string `json:"media_category,omitempty"`
	MonitorType     string `json:"monitor_type,omitempty"`
	TransferType    string `json:"transfer_type,omitempty"`
}

// StorageEntry 表示媒体库/存储目录中的单个文件或目录条目。
type StorageEntry struct {
	Name     string `json:"name"`
	Path     string `json:"path"`
	IsDir    bool   `json:"is_dir"`
	Size     int64  `json:"size,omitempty"`
	ModTime  int64  `json:"mod_time,omitempty"` // Unix 秒
	Storage  string `json:"storage,omitempty"`
	FileID   string `json:"file_id,omitempty"`
	PickCode string `json:"pick_code,omitempty"`
}

// StorageReadURLResponse 表示 115 等云端存储由宿主签发的短时 Range 流 URL（有效期 ≤ 5 分钟，经 Neo-Warp 转发，不含 Cookie）。
type StorageReadURLResponse struct {
	URL         string `json:"url"`
	ExpiresAt   int64  `json:"expires_at"` // Unix 秒
	ContentType string `json:"content_type,omitempty"`
	Size        int64  `json:"size,omitempty"`
	Storage     string `json:"storage,omitempty"`
}

// StorageWriteTarget 枚举。
const (
	StorageWriteTargetLibraryLocal = "library_local"
	StorageWriteTargetStrmDir      = "strm_dir"
	StorageWriteTargetCloud        = "cloud"
)

// StorageWriteRequest 表示向媒体库根目录写入字幕、封面或 NFO 的请求（扩展名白名单 + ≤20MB + 根内校验）。
type StorageWriteRequest struct {
	Target        string `json:"target"`                   // library_local | strm_dir | cloud
	Storage       string `json:"storage,omitempty"`        // cloud 写入时可选存储 slug（如 u115）
	Path          string `json:"path"`                     // 目标绝对路径（必须位于已配置对应根内且禁止 ..）
	ContentBase64 string `json:"content_base64,omitempty"` // JSON 模式传入内容
	Overwrite     bool   `json:"overwrite,omitempty"`
}

// StorageWriteResponse 写回结果。
type StorageWriteResponse struct {
	Success bool   `json:"success"`
	Path    string `json:"path"`
	Target  string `json:"target"`
	Size    int64  `json:"size"`
	Message string `json:"message,omitempty"`
}

// MediaRecognizeRequest 请求宿主调用 NeoLex v2 识别文件名或路径。
type MediaRecognizeRequest struct {
	Title    string   `json:"title"`
	Subtitle string   `json:"subtitle,omitempty"`
	Path     string   `json:"path,omitempty"`
	DirChain []string `json:"dir_chain,omitempty"`
	IsFile   bool     `json:"is_file,omitempty"`
}

// MediaRecognizeResponse 返回 NeoLex v2 识别后的结构化媒体信息。
type MediaRecognizeResponse struct {
	Title        string   `json:"title,omitempty"`
	EnTitle      string   `json:"en_title,omitempty"`
	Year         string   `json:"year,omitempty"`
	Type         string   `json:"type,omitempty"` // 电影 | 电视剧
	Season       *int     `json:"season,omitempty"`
	Episode      *int     `json:"episode,omitempty"`
	EpisodeEnd   *int     `json:"episode_end,omitempty"`
	Resolution   string   `json:"resolution,omitempty"`
	VideoCodec   string   `json:"video_codec,omitempty"`
	AudioCodec   string   `json:"audio_codec,omitempty"`
	ReleaseGroup string   `json:"release_group,omitempty"`
	TMDBID       int      `json:"tmdb_id,omitempty"`
	IMDBID       string   `json:"imdb_id,omitempty"`
	Extra        map[string]any `json:"extra,omitempty"`
}

// TMDBMetadataResponse 返回复用宿主 TMDB 缓存与代理查得的元数据（严禁包含 API Key）。
type TMDBMetadataResponse struct {
	MediaType     string         `json:"media_type"` // movie | tv
	TMDBID        int            `json:"tmdb_id"`
	Title         string         `json:"title"`
	OriginalTitle string         `json:"original_title,omitempty"`
	Year          string         `json:"year,omitempty"`
	Overview      string         `json:"overview,omitempty"`
	PosterPath    string         `json:"poster_path,omitempty"`
	BackdropPath  string         `json:"backdrop_path,omitempty"`
	VoteAverage   float64        `json:"vote_average,omitempty"`
	IMDBID        string         `json:"imdb_id,omitempty"`
	Genres        []string       `json:"genres,omitempty"`
	Seasons       []map[string]any `json:"seasons,omitempty"`
	Raw           map[string]any `json:"raw,omitempty"`
}

// TransferHistoryEntry 表示整理历史游标分页的单条记录（供事件丢失补偿）。
type TransferHistoryEntry struct {
	ID            int64  `json:"id"`
	SrcPath       string `json:"src_path"`
	SrcStorage    string `json:"src_storage,omitempty"`
	DestPath      string `json:"dest_path,omitempty"`
	DestStorage   string `json:"dest_storage,omitempty"`
	Mode          string `json:"mode,omitempty"`
	Type          string `json:"type,omitempty"`
	Title         string `json:"title,omitempty"`
	Year          string `json:"year,omitempty"`
	TMDBID        int    `json:"tmdb_id,omitempty"`
	IMDBID        string `json:"imdb_id,omitempty"`
	Season        string `json:"season,omitempty"`
	Episode       string `json:"episode,omitempty"`
	Status        bool   `json:"status"`
	ErrMsg        string `json:"errmsg,omitempty"`
	Date          string `json:"date,omitempty"`
	DownloadHash  string `json:"download_hash,omitempty"`
	StrmPath      string `json:"strm_path,omitempty"`
	CloudPath     string `json:"cloud_path,omitempty"`
	CloudUploaded bool   `json:"cloud_uploaded,omitempty"`
}

// TransferHistoryPage 是 GET /host/v1/transfer/history?since_id= 的分页响应。
type TransferHistoryPage struct {
	Items   []TransferHistoryEntry `json:"items"`
	LastID  int64                  `json:"last_id"`
	HasMore bool                   `json:"has_more"`
}

// SiteSummary 是脱敏后的站点摘要（强类型白名单投影：严禁包含 Cookie、UA、Token、Proxy、Passkey）。
type SiteSummary struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`
	Domain  string `json:"domain"`
	Enabled bool   `json:"enabled"`
	Public  bool   `json:"public,omitempty"`
	RSS     bool   `json:"rss,omitempty"`
}

// 媒体服刷新模式常量。
const (
	RefreshModeByPath        = "by_path"
	RefreshModeItem          = "item"
	RefreshModeLibrary       = "library"
	RefreshModeScheduledTask = "scheduled_task"
)

// MediaServerRefreshRequest 请求宿主刷新 Emby / Jellyfin / Plex（API Key 留在宿主）。
type MediaServerRefreshRequest struct {
	Server    string `json:"server,omitempty"`
	Mode      string `json:"mode"` // by_path | item | library | scheduled_task
	Path      string `json:"path,omitempty"`
	ItemID    string `json:"item_id,omitempty"`
	LibraryID string `json:"library_id,omitempty"`
	TaskName  string `json:"task_name,omitempty"` // 如 ScanExternalTrackTask
	MediaType string `json:"media_type,omitempty"`
}

// MediaServerRefreshResponse 媒体服刷新执行结果。
type MediaServerRefreshResponse struct {
	Success bool   `json:"success"`
	Server  string `json:"server,omitempty"`
	Mode    string `json:"mode,omitempty"`
	Message string `json:"message,omitempty"`
}
