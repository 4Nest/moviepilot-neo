package db

import "time"

// User 对应存量 user 表。
type User struct {
	ID                   int64          `json:"id"`
	Name                 string         `json:"name"`
	Email                string         `json:"email,omitempty"`
	HashedPassword       string         `json:"-"` // 严禁输出到任何 JSON 响应
	IsActive             bool           `json:"is_active"`
	IsSuperuser          bool           `json:"is_superuser"`
	Avatar               string         `json:"avatar,omitempty"`
	IsOTP                bool           `json:"is_otp"`
	OTPSecret            string         `json:"-"` // 严禁输出到任何 JSON 响应
	Settings             map[string]any `json:"settings"`
	NotificationIdentity string         `json:"notification_identity,omitempty"`
}

// PassKey 对应存量 passkey 表。
type PassKey struct {
	ID           int64      `json:"id"`
	UserID       int64      `json:"user_id"`
	CredentialID string     `json:"credential_id"`
	PublicKey    string     `json:"-"`
	SignCount    int        `json:"sign_count"`
	Name         string     `json:"name"`
	AAGUID       string     `json:"aaguid,omitempty"`
	CreatedAt    *time.Time `json:"created_at,omitempty"`
	LastUsedAt   *time.Time `json:"last_used_at,omitempty"`
	IsActive     bool       `json:"is_active"`
	Transports   string     `json:"transports,omitempty"`
}

// McpApiKey 对应存量 mcpapikey 表（仅存 SHA-256 摘要，绝不存明文）。
type McpApiKey struct {
	ID            int64      `json:"id"`
	UserID        int64      `json:"user_id"`
	OwnerIdentity string     `json:"owner_identity"`
	KeyID         string     `json:"key_id"`
	KeyHash       string     `json:"-"`
	KeyPrefix     string     `json:"key_prefix"`
	Name          string     `json:"name"`
	CreatedAt     time.Time  `json:"created_at"`
	ExpiresAt     *time.Time `json:"expires_at,omitempty"`
	LastUsedAt    *time.Time `json:"last_used_at,omitempty"`
}

// SchedulerHistoryRecord 对应存量 schedulerhistory 表。
type SchedulerHistoryRecord struct {
	ID         int64  `json:"id"`
	JobID      string `json:"job_id"`
	Name       string `json:"name,omitempty"`
	Provider   string `json:"provider,omitempty"`
	Status     string `json:"status"`
	Success    bool   `json:"success"`
	StartedAt  string `json:"started_at,omitempty"`
	FinishedAt string `json:"finished_at"`
	Error      string `json:"error,omitempty"`
}

// CloudFileCacheRecord 对应扩展表 cloud_file_cache。
type CloudFileCacheRecord struct {
	ID           int64     `json:"id"`
	StorageSlug  string    `json:"storage_slug"`
	RemoteFileID string    `json:"remote_file_id"`
	ParentCID    string    `json:"parent_cid"`
	PickCode     string    `json:"pick_code"`
	CloudPath    string    `json:"cloud_path"`
	SHA1         string    `json:"sha1"`
	FileSize     int64     `json:"file_size"`
	IsDir        bool      `json:"is_dir"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// OfflineTaskTrackRecord 对应扩展表 offline_task_track。
type OfflineTaskTrackRecord struct {
	ID            int64     `json:"id"`
	StorageSlug   string    `json:"storage_slug"`
	InfoHash      string    `json:"info_hash"`
	Name          string    `json:"name"`
	WPPathID      string    `json:"wp_path_id"`
	TargetCID     string    `json:"target_cid"`
	Status        string    `json:"status"`
	Percent       float64   `json:"percent"`
	TransferState string    `json:"transfer_state"` // pending | transferred | failed | manual
	Retries       int       `json:"retries"`
	LastError     string    `json:"last_error"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// EmbyDeleteConfirmRecord 对应扩展表 emby_delete_confirm。
type EmbyDeleteConfirmRecord struct {
	ID         int64     `json:"id"`
	ServerName string    `json:"server_name"`
	ItemID     string    `json:"item_id"`
	ItemName   string    `json:"item_name"`
	ItemPath   string    `json:"item_path"`
	CloudPath  string    `json:"cloud_path"`
	StrmPath   string    `json:"strm_path"`
	EventRaw   string    `json:"event_raw"`
	Status     string    `json:"status"` // pending | executed | rejected
	TGMsgID    string    `json:"tg_msg_id"`
	CreatedAt  time.Time `json:"created_at"`
}

// MonthlyTransferStats 对应仪表盘月度整理统计。
type MonthlyTransferStats struct {
	MovieCount   int `json:"movie_count_month"`
	TVCount      int `json:"tv_count_month"`
	EpisodeCount int `json:"episode_count_month"`
}
