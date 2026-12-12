package main

import (
	"fmt"
	"math"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
	"github.com/dlclark/regexp2"
)

const (
	GiB                    = float64(1024 * 1024 * 1024)
	DiskGuardRuleID        = "__disk_guard__"
	MaxRegexPatternLength  = 512
	MaxRegexTextLength     = 4096
	MaxHistoryItems        = 200
	RegexMatchTimeout      = 50 * time.Millisecond
)

// DiskGuardConfig 描述磁盘低水位应急保盘配置。
type DiskGuardConfig struct {
	Enabled              bool    `json:"enabled"`
	FreeSpaceThresholdGB float64 `json:"free_space_threshold_gb"`
	TargetFreeSpaceGB    float64 `json:"target_free_space_gb"`
	MinProtectHours      float64 `json:"min_protect_hours"`
	SortBy               string  `json:"sort_by"` // oldest_seeding | largest_size | lowest_upspeed | highest_ratio
	DeleteFiles          bool    `json:"delete_files"`
}

// CleanRule 定义一条有序、多维且支持 10 维正则与指标组合的清理规则。
type CleanRule struct {
	ID                   string   `json:"id"`
	Name                 string   `json:"name"`
	Enabled              bool     `json:"enabled"`
	Downloaders          []string `json:"downloaders"`
	DeleteFiles          bool     `json:"delete_files"`
	RequireTransferred   bool     `json:"require_transferred"`
	AllowIncomplete      bool     `json:"allow_incomplete"`
	MaxDeletePerRun      int      `json:"max_delete_per_run"`
	MetricLogic          string   `json:"metric_logic"` // all | any
	NameRegex            string   `json:"name_regex"`
	ExcludeNameRegex     string   `json:"exclude_name_regex"`
	SavePathRegex        string   `json:"save_path_regex"`
	ExcludeSavePathRegex string   `json:"exclude_save_path_regex"`
	TrackerRegex         string   `json:"tracker_regex"`
	ExcludeTrackerRegex  string   `json:"exclude_tracker_regex"`
	TrackerMsgRegex      string   `json:"tracker_msg_regex"`
	CategoryRegex        string   `json:"category_regex"`
	TagRegex             string   `json:"tag_regex"`
	ExcludeTagRegex      string   `json:"exclude_tag_regex"`
	States               []string `json:"states"`
	MinRatio             *float64 `json:"min_ratio"`
	MaxRatio             *float64 `json:"max_ratio"`
	MinSeedingHours      *float64 `json:"min_seeding_hours"`
	MinAddedHours        *float64 `json:"min_added_hours"`
	MinSizeGB            *float64 `json:"min_size_gb"`
	MaxSizeGB            *float64 `json:"max_size_gb"`
	MaxUpspeedKBps       *float64 `json:"max_upspeed_kbps"`

	compiled map[string]*compiledRegex
}

// Config 是 SeedCleaner 完整配置结构（100% 兼容存量配置键）。
type Config struct {
	Enabled            bool            `json:"enabled"`
	Cron               string          `json:"cron"`
	Notify             bool            `json:"notify"`
	ProtectTags        []string        `json:"protect_tags"`
	GlobalExcludeRegex string          `json:"global_exclude_regex"`
	OnlyCompleted      bool            `json:"only_completed"`
	Rules              []CleanRule     `json:"rules"`
	DiskGuard          DiskGuardConfig `json:"disk_guard"`
}

// PresetTemplate 表示内置清理规则预设模板。
type PresetTemplate struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Rule        CleanRule `json:"rule"`
}

// NormalizedTorrent 是跨 qBittorrent / Transmission 的统一种子决策快照。
type NormalizedTorrent struct {
	Downloader     string   `json:"downloader"`
	Hash           string   `json:"hash"`
	Name           string   `json:"name"`
	SavePath       string   `json:"save_path"`
	ContentPath    string   `json:"content_path"`
	Size           int64    `json:"size"`
	Ratio          float64  `json:"ratio"`
	SeedingSeconds int64    `json:"seeding_seconds"`
	AddedSeconds   int64    `json:"added_seconds"`
	Upspeed        float64  `json:"upspeed"`
	Dlspeed        float64  `json:"dlspeed"`
	Progress       float64  `json:"progress"`
	State          string   `json:"state"`
	Category       string   `json:"category"`
	Tags           []string `json:"tags"`
	Tracker        string   `json:"tracker"`
	TrackerMsg     string   `json:"tracker_msg"`
	IsTransferred  bool     `json:"is_transferred"`
	CloudUploaded  bool     `json:"cloud_uploaded"`
}

// CleanCandidate 表示一条命中待清理的种子及人类可读原因。
type CleanCandidate struct {
	NormalizedTorrent
	RuleID       string  `json:"rule_id"`
	RuleName     string  `json:"rule_name"`
	Reason       string  `json:"reason"`
	DeleteFiles  bool    `json:"delete_files"`
	SizeGB       float64 `json:"size_gb"`
	SeedingHours float64 `json:"seeding_hours"`
	AddedHours   float64 `json:"added_hours"`
	Error        string  `json:"error,omitempty"`
}

// CleanPlan 描述一次巡检干跑计划。
type CleanPlan struct {
	Candidates     []CleanCandidate `json:"candidates"`
	CandidateCount int              `json:"candidate_count"`
	TotalSize      int64            `json:"total_size"`
	TotalSizeGB    float64          `json:"total_size_gb"`
	ScannedCount   int              `json:"scanned_count"`
	Errors         []string         `json:"errors"`
}

// CleanRunResult 描述干跑或真实执行清理后的完整结果。
type CleanRunResult struct {
	Success        bool             `json:"success"`
	DryRun         bool             `json:"dry_run"`
	Message        string           `json:"message"`
	Candidates     []CleanCandidate `json:"candidates"`
	CandidateCount int              `json:"candidate_count"`
	TotalSize      int64            `json:"total_size"`
	TotalSizeGB    float64          `json:"total_size_gb"`
	ScannedCount   int              `json:"scanned_count"`
	Deleted        []CleanCandidate `json:"deleted"`
	Failed         []CleanCandidate `json:"failed"`
	Errors         []string         `json:"errors"`
}

// HistoryEntry 是写入 plugindata["history"] 的单条清理历史（倒序保留最近 200 条）。
type HistoryEntry struct {
	Time   string `json:"time"`
	Status string `json:"status"` // success | failed
	CleanCandidate
}

// DownloaderView 是单个下载器的快照归集结果（含归一化种子列表）。
type DownloaderView struct {
	Name          string
	Type          string
	FreeSpace     *float64
	TotalSpace    *float64
	DownloadSpeed float64
	UploadSpeed   float64
	Torrents      []NormalizedTorrent
}

type compiledRegex struct {
	pattern string
	re      *regexp2.Regexp
	err     error
}

func compileRegex(pattern string) *compiledRegex {
	if pattern == "" {
		return &compiledRegex{}
	}
	re, err := regexp2.Compile(pattern, regexp2.IgnoreCase|regexp2.Unicode)
	if err != nil {
		return &compiledRegex{pattern: pattern, err: err}
	}
	re.MatchTimeout = RegexMatchTimeout
	return &compiledRegex{pattern: pattern, re: re}
}

func (c *compiledRegex) matchString(text string) bool {
	if c == nil || c.re == nil {
		return false
	}
	ok, err := c.re.MatchString(text)
	return err == nil && ok
}

func (c *compiledRegex) matchAny(values []string) bool {
	for _, v := range values {
		if c.matchString(v) {
			return true
		}
	}
	return false
}

// DefaultConfig 返回安全默认配置（默认不启用自动清理，内置 4 个高频保护标签）。
func DefaultConfig() Config {
	return Config{
		Enabled:            false,
		Cron:               "*/30 * * * *",
		Notify:             true,
		ProtectTags:        []string{"保种", "辅种", "勿删", "keep"},
		GlobalExcludeRegex: "",
		OnlyCompleted:      true,
		Rules:              []CleanRule{},
		DiskGuard: DiskGuardConfig{
			Enabled:              false,
			FreeSpaceThresholdGB: 50,
			TargetFreeSpaceGB:    100,
			MinProtectHours:      72,
			SortBy:               "oldest_seeding",
			DeleteFiles:          true,
		},
	}
}

func floatPtr(v float64) *float64 { return &v }

// PresetTemplates 返回 4 个内置高频清理规则模板（与原版完全对齐）。
func PresetTemplates() []PresetTemplate {
	return []PresetTemplate{
		{
			ID:          "ratio_or_time",
			Name:        "达标清理",
			Description: "分享率达到 2 或做种满 72 小时，且已经整理并上云（115）后清理。",
			Rule: CleanRule{
				ID:                 "preset_ratio_or_time",
				Name:               "达标清理（率或时）",
				Enabled:            true,
				MetricLogic:        "any",
				MinRatio:           floatPtr(2),
				MinSeedingHours:    floatPtr(72),
				States:             []string{"seeding", "paused", "stalled"},
				RequireTransferred: true,
				DeleteFiles:        true,
			},
		},
		{
			ID:          "unregistered",
			Name:        "站点注销红种清理",
			Description: "匹配 Tracker 注销、删除或封禁消息，允许清理未完成且未入库的死种。",
			Rule: CleanRule{
				ID:                 "preset_unregistered",
				Name:               "站点注销红种",
				Enabled:            true,
				MetricLogic:        "all",
				TrackerMsgRegex:    "unregistered|not registered|torrent not found|deleted|banned|不存在|已删除",
				States:             []string{"seeding", "paused", "stalled", "error", "other"},
				RequireTransferred: false,
				AllowIncomplete:    true,
				DeleteFiles:        true,
			},
		},
		{
			ID:          "cold_large",
			Name:        "冷门大包淘汰",
			Description: "添加满 7 天、体积至少 20GB 且上传不高于 10KB/s 的已上云冷种。",
			Rule: CleanRule{
				ID:                 "preset_cold_large",
				Name:               "冷门大包淘汰",
				Enabled:            true,
				MetricLogic:        "all",
				MinAddedHours:      floatPtr(168),
				MinSizeGB:          floatPtr(20),
				MaxUpspeedKBps:     floatPtr(10),
				States:             []string{"seeding", "paused", "stalled"},
				RequireTransferred: true,
				DeleteFiles:        true,
			},
		},
		{
			ID:          "official_exclude",
			Name:        "官组正则排除示例",
			Description: "分享率达标时清理，但保留 HDArea、EPiC、WiKi、FRDS 官组种子。",
			Rule: CleanRule{
				ID:                 "preset_official_exclude",
				Name:               "达标清理（排除官组）",
				Enabled:            true,
				MetricLogic:        "all",
				MinRatio:           floatPtr(2),
				ExcludeNameRegex:   "-(HDArea|EPiC|WiKi|FRDS)$",
				States:             []string{"seeding", "paused", "stalled"},
				RequireTransferred: true,
				DeleteFiles:        true,
			},
		},
	}
}

// NormalizePath 将任意路径字符串规范化为无末尾斜杠的 POSIX 路径（根目录保留 "/"）。
func NormalizePath(raw string) string {
	text := strings.TrimSpace(raw)
	if text == "" {
		return ""
	}
	text = strings.ReplaceAll(text, "\\", "/")
	cleaned := path.Clean(text)
	if cleaned == "." {
		return ""
	}
	if cleaned == "/" {
		return "/"
	}
	return strings.TrimRight(cleaned, "/")
}

// TransferSafetyIndex 通过单次 SQL 返回的安全记录构建 O(1) 内存查找索引。
// 强制安全锁铁律：仅收录 status=true 且 (dest_storage='u115' 或 strm_record.cloud_uploaded=true) 的记录；
// 公共根目录（excludedSaveDirs）绝不计入安全盘，防止同目录未上云种子被误删！
type TransferSafetyIndex struct {
	hashes           map[string]struct{}
	exactSrcs        map[string]struct{}
	ancestorDirs     map[string]struct{}
	excludedSaveDirs map[string]struct{}
}

// BuildTransferSafetyIndex 从宿主单次 SQL 返回的安全项构建已上云精确文件/父目录索引。
func BuildTransferSafetyIndex(items []pluginsdk.TransferSafetyItem, excludedSaveDirs map[string]struct{}) *TransferSafetyIndex {
	idx := &TransferSafetyIndex{
		hashes:           make(map[string]struct{}),
		exactSrcs:        make(map[string]struct{}),
		ancestorDirs:     make(map[string]struct{}),
		excludedSaveDirs: make(map[string]struct{}, len(excludedSaveDirs)),
	}
	for dir := range excludedSaveDirs {
		norm := NormalizePath(dir)
		if norm != "" && norm != "/" {
			idx.excludedSaveDirs[norm] = struct{}{}
		}
	}

	for _, it := range items {
		// 强制已上云安全锁校验：未成功整理或未上 115 严禁进入安全索引！
		if !it.Status {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(it.DestStorage), "u115") && !it.CloudUploaded {
			continue
		}
		if h := strings.ToLower(strings.TrimSpace(it.DownloadHash)); h != "" {
			idx.hashes[h] = struct{}{}
		}
		normSrc := NormalizePath(it.SrcPath)
		if normSrc != "" && normSrc != "/" {
			idx.exactSrcs[normSrc] = struct{}{}
			parent := path.Dir(normSrc)
			for parent != "" && parent != "/" && parent != "." {
				if _, exists := idx.ancestorDirs[parent]; exists {
					break
				}
				idx.ancestorDirs[parent] = struct{}{}
				next := path.Dir(parent)
				if next == parent {
					break
				}
				parent = next
			}
		}
	}
	return idx
}

// IsSafeTransferred 判断种子是否已通过 115 已上云安全锁（Hash 精确命中 / 单文件精确命中 / 非公共目录祖先命中）。
func (idx *TransferSafetyIndex) IsSafeTransferred(torrentHash, contentPath string) bool {
	if idx == nil {
		return false
	}
	if h := strings.ToLower(strings.TrimSpace(torrentHash)); h != "" {
		if _, ok := idx.hashes[h]; ok {
			return true
		}
	}
	normContent := NormalizePath(contentPath)
	if normContent != "" && normContent != "/" {
		if _, ok := idx.exactSrcs[normContent]; ok {
			return true
		}
		if _, ok := idx.ancestorDirs[normContent]; ok {
			if _, excluded := idx.excludedSaveDirs[normContent]; !excluded {
				return true
			}
		}
	}
	return false
}

// CleanEngine 封装全局保护、10 维正则、7 维指标组合、低水位贪心应急清盘与安全执行逻辑。
type CleanEngine struct {
	cfg           Config
	protectTags   map[string]struct{}
	globalExclude *compiledRegex
	rules         []CleanRule
}

// NewCleanEngine 构造并预编译规则集与全局正则缓存。
func NewCleanEngine(cfg Config) *CleanEngine {
	norm := NormalizeConfig(cfg)
	pt := make(map[string]struct{}, len(norm.ProtectTags))
	for _, tag := range norm.ProtectTags {
		pt[strings.ToLower(tag)] = struct{}{}
	}
	compiledRules := make([]CleanRule, len(norm.Rules))
	for i := range norm.Rules {
		r := norm.Rules[i]
		r.compileAll()
		compiledRules[i] = r
	}
	return &CleanEngine{
		cfg:           norm,
		protectTags:   pt,
		globalExclude: compileRegex(norm.GlobalExcludeRegex),
		rules:         compiledRules,
	}
}

// NormalizeConfig 规范化并修剪配置字段，确保与存量配置 100% 兼容。
func NormalizeConfig(in Config) Config {
	out := in
	out.Cron = strings.TrimSpace(out.Cron)
	if out.Cron == "" {
		out.Cron = "*/30 * * * *"
	}
	out.ProtectTags = dedupCleanStrings(out.ProtectTags)
	out.GlobalExcludeRegex = strings.TrimSpace(out.GlobalExcludeRegex)
	if out.DiskGuard.SortBy == "" {
		out.DiskGuard.SortBy = "oldest_seeding"
	}
	if out.DiskGuard.MinProtectHours < 0 {
		out.DiskGuard.MinProtectHours = 0
	}
	rules := make([]CleanRule, 0, len(in.Rules))
	for i, r := range in.Rules {
		r.ID = strings.TrimSpace(r.ID)
		if r.ID == "" {
			r.ID = fmt.Sprintf("rule_%d", i+1)
		}
		r.Name = strings.TrimSpace(r.Name)
		if r.Name == "" {
			r.Name = "未命名规则"
		}
		if strings.EqualFold(strings.TrimSpace(r.MetricLogic), "any") {
			r.MetricLogic = "any"
		} else {
			r.MetricLogic = "all"
		}
		if r.MaxDeletePerRun < 0 {
			r.MaxDeletePerRun = 0
		}
		r.Downloaders = dedupCleanStrings(r.Downloaders)
		states := dedupCleanStrings(r.States)
		for j := range states {
			states[j] = strings.ToLower(states[j])
		}
		r.States = states
		rules = append(rules, r)
	}
	out.Rules = rules
	return out
}

func (r *CleanRule) compileAll() {
	r.compiled = map[string]*compiledRegex{
		"name_regex":              compileRegex(r.NameRegex),
		"exclude_name_regex":      compileRegex(r.ExcludeNameRegex),
		"save_path_regex":         compileRegex(r.SavePathRegex),
		"exclude_save_path_regex": compileRegex(r.ExcludeSavePathRegex),
		"tracker_regex":           compileRegex(r.TrackerRegex),
		"exclude_tracker_regex":   compileRegex(r.ExcludeTrackerRegex),
		"tracker_msg_regex":       compileRegex(r.TrackerMsgRegex),
		"category_regex":          compileRegex(r.CategoryRegex),
		"tag_regex":               compileRegex(r.TagRegex),
		"exclude_tag_regex":       compileRegex(r.ExcludeTagRegex),
	}
}

func (r *CleanRule) regexErrors() []string {
	if r.compiled == nil {
		r.compileAll()
	}
	order := []string{
		"name_regex", "exclude_name_regex",
		"save_path_regex", "exclude_save_path_regex",
		"tracker_regex", "exclude_tracker_regex",
		"tracker_msg_regex", "category_regex",
		"tag_regex", "exclude_tag_regex",
	}
	var errs []string
	for _, field := range order {
		if c := r.compiled[field]; c != nil && c.err != nil {
			errs = append(errs, fmt.Sprintf("规则「%s」字段 %s 非法正则：%v", r.Name, field, c.err))
		}
	}
	return errs
}

// NormalizeTorrent 将 qBittorrent / Transmission 原始种子字典归一化，并强制通过上云安全锁检验。
func (e *CleanEngine) NormalizeTorrent(raw map[string]any, downloader string, safety *TransferSafetyIndex, now time.Time) NormalizedTorrent {
	if now.IsZero() {
		now = time.Now()
	}
	hash := strings.ToLower(strings.TrimSpace(firstString(raw, "hash", "hashString", "hash_string")))
	name := strings.TrimSpace(firstString(raw, "name"))
	savePath := strings.TrimSpace(firstString(raw, "save_path", "downloadDir", "download_dir", "savePath"))
	contentPath := extractContentPath(raw, savePath, name)
	tags := extractStringSlice(firstAny(raw, "tags", "labels"))

	progress := firstFloat(raw, "progress", "percentDone", "percent_done")
	if progress >= 0 && progress <= 1 {
		progress *= 100
	}
	progress = math.Min(100, math.Max(0, progress))

	var seedingSec int64
	if v, ok := firstFloatOK(raw, "seeding_time", "secondsSeeding", "seeding_seconds"); ok {
		seedingSec = maxInt64(0, int64(v))
	} else if doneTs := firstFloat(raw, "doneDate", "completion_on", "done_date"); doneTs > 0 {
		seedingSec = maxInt64(0, now.Unix()-int64(doneTs))
	}

	var addedSec int64
	if v, ok := firstFloatOK(raw, "added_seconds"); ok {
		addedSec = maxInt64(0, int64(v))
	} else if addedTs := firstFloat(raw, "added_on", "addedDate", "added_date"); addedTs > 0 {
		addedSec = maxInt64(0, now.Unix()-int64(addedTs))
	}

	tracker, trackerMsg := extractTrackerDetails(raw)
	if trackerMsg == "" {
		trackerMsg = strings.TrimSpace(firstString(raw, "tracker_msg"))
	}

	// 安全锁铁律：必须由单次 SQL (dest_storage='u115' || strm_record.cloud_uploaded=true) 安全索引确认，
	// 严禁仅凭种子标签 "已整理" 绕过已上云校验！
	safeCloudTransferred := safety != nil && safety.IsSafeTransferred(hash, contentPath)

	return NormalizedTorrent{
		Downloader:     downloader,
		Hash:           hash,
		Name:           name,
		SavePath:       savePath,
		ContentPath:    contentPath,
		Size:           maxInt64(0, int64(firstFloat(raw, "size", "totalSize", "total_size"))),
		Ratio:          firstFloat(raw, "ratio", "uploadRatio", "upload_ratio"),
		SeedingSeconds: seedingSec,
		AddedSeconds:   addedSec,
		Upspeed:        math.Max(0, firstFloat(raw, "upspeed", "rateUpload", "rate_upload")),
		Dlspeed:        math.Max(0, firstFloat(raw, "dlspeed", "rateDownload", "rate_download")),
		Progress:       progress,
		State: normalizeTorrentState(
			firstString(raw, "state", "status"),
			firstAny(raw, "error"),
			firstString(raw, "errorString", "error_string"),
		),
		Category:      strings.TrimSpace(firstString(raw, "category")),
		Tags:          tags,
		Tracker:       tracker,
		TrackerMsg:    trackerMsg,
		IsTransferred: safeCloudTransferred,
		CloudUploaded: safeCloudTransferred,
	}
}

func extractContentPath(raw map[string]any, savePath, name string) string {
	normSave := NormalizePath(savePath)
	rawContent := NormalizePath(firstString(raw, "content_path", "contentPath"))
	if rawContent != "" && rawContent != "/" && rawContent != normSave {
		return rawContent
	}
	cleanName := strings.Trim(strings.TrimSpace(name), "/\\")
	if normSave != "" && cleanName != "" {
		combined := NormalizePath(normSave + "/" + cleanName)
		if combined != "" && combined != "/" && combined != normSave {
			return combined
		}
	}
	return ""
}

func normalizeTorrentState(rawState string, errField any, errMsg string) string {
	state := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(rawState)), "_", "")
	if isTruthyError(errField) || strings.TrimSpace(errMsg) != "" {
		return "error"
	}
	switch state {
	case "uploading", "forcedup", "seeding":
		return "seeding"
	case "stalledup", "stalled":
		return "stalled"
	case "pausedup", "pauseddl", "paused", "stopped", "seedpending", "queuedup":
		return "paused"
	case "error", "missingfiles", "unknown":
		return "error"
	case "downloading", "forceddl", "metadl", "stalleddl", "downloadpending",
		"queueddl", "allocating", "moving", "checkingdl", "checkingup", "checkingresumedata":
		return "downloading"
	default:
		return "other"
	}
}

func isTruthyError(v any) bool {
	if v == nil {
		return false
	}
	switch x := v.(type) {
	case bool:
		return x
	case string:
		s := strings.TrimSpace(x)
		return s != "" && s != "0" && !strings.EqualFold(s, "false")
	case float64:
		return x != 0
	case int:
		return x != 0
	case int64:
		return x != 0
	default:
		return true
	}
}

func extractTrackerDetails(raw map[string]any) (string, string) {
	tracker := strings.TrimSpace(firstString(raw, "tracker"))
	var messages []string
	seenMsg := make(map[string]struct{})
	addMsg := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		if _, ok := seenMsg[s]; ok {
			return
		}
		seenMsg[s] = struct{}{}
		messages = append(messages, s)
	}

	if statsRaw := firstAny(raw, "trackerStats", "tracker_stats"); statsRaw != nil {
		for _, stat := range asMapSlice(statsRaw) {
			if tracker == "" {
				if cand := strings.TrimSpace(firstString(stat, "host", "announce", "url")); cand != "" {
					tracker = cand
				}
			}
			addMsg(firstString(stat, "lastAnnounceResult", "last_announce_result", "message", "status"))
		}
	}

	if tracker == "" {
		if trackersRaw := firstAny(raw, "trackers"); trackersRaw != nil {
			for _, item := range asAnySlice(trackersRaw) {
				if m, ok := item.(map[string]any); ok {
					if cand := strings.TrimSpace(firstString(m, "url", "host", "announce")); cand != "" {
						tracker = cand
						break
					}
				} else if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
					tracker = strings.TrimSpace(s)
					break
				}
			}
		}
	}

	addMsg(firstString(raw, "errorString", "error_string"))
	if tracker != "" && !strings.Contains(tracker, "://") && strings.Contains(tracker, ".") {
		tracker = "https://" + tracker
	}
	return tracker, strings.Join(messages, " | ")
}

func (e *CleanEngine) globalProtectionReason(t NormalizedTorrent) string {
	var protected []string
	for _, tag := range t.Tags {
		if _, ok := e.protectTags[strings.ToLower(tag)]; ok {
			protected = append(protected, tag)
		}
	}
	if len(protected) > 0 {
		return "命中全局保护标签：" + strings.Join(protected, ", ")
	}
	if e.cfg.GlobalExcludeRegex != "" && e.globalExclude != nil && e.globalExclude.matchString(t.Name) {
		return "命中全局排除名称正则"
	}
	return ""
}

// MatchRule 判断单条规则是否命中指定种子，返回可读原因列表。
func (e *CleanEngine) MatchRule(t NormalizedTorrent, r *CleanRule) (bool, []string) {
	if !r.Enabled || len(r.regexErrors()) > 0 {
		return false, nil
	}
	if len(r.Downloaders) > 0 && !containsStr(r.Downloaders, t.Downloader) {
		return false, nil
	}
	if e.globalProtectionReason(t) != "" {
		return false, nil
	}
	if r.RequireTransferred && !t.IsTransferred {
		return false, nil
	}
	if e.cfg.OnlyCompleted && !r.AllowIncomplete && t.Progress < 100 {
		return false, nil
	}
	if len(r.States) > 0 && !containsStr(r.States, t.State) {
		return false, nil
	}

	var reasons []string
	regexSpecs := []struct {
		field   string
		exclude bool
		label   string
		val     string
		tags    []string
	}{
		{"name_regex", false, "名称", t.Name, nil},
		{"exclude_name_regex", true, "名称排除", t.Name, nil},
		{"save_path_regex", false, "保存路径", t.SavePath, nil},
		{"exclude_save_path_regex", true, "保存路径排除", t.SavePath, nil},
		{"tracker_regex", false, "Tracker", t.Tracker, nil},
		{"exclude_tracker_regex", true, "Tracker 排除", t.Tracker, nil},
		{"tracker_msg_regex", false, "Tracker 消息", t.TrackerMsg, nil},
		{"category_regex", false, "分类", t.Category, nil},
		{"tag_regex", false, "标签", "", t.Tags},
		{"exclude_tag_regex", true, "标签排除", "", t.Tags},
	}

	for _, spec := range regexSpecs {
		cr := r.compiled[spec.field]
		if cr == nil || cr.pattern == "" {
			continue
		}
		var matched bool
		if spec.tags != nil {
			matched = cr.matchAny(spec.tags)
		} else {
			matched = cr.matchString(spec.val)
		}
		if spec.exclude {
			if matched {
				return false, nil
			}
			reasons = append(reasons, fmt.Sprintf("%s未命中 %s", spec.label, cr.pattern))
		} else {
			if !matched {
				return false, nil
			}
			reasons = append(reasons, fmt.Sprintf("%s匹配 %s", spec.label, cr.pattern))
		}
	}

	type metricCheck struct {
		passed bool
		reason string
	}
	var checks []metricCheck
	if r.MinRatio != nil {
		checks = append(checks, metricCheck{
			passed: t.Ratio >= *r.MinRatio,
			reason: fmt.Sprintf("分享率 %.2f ≥ %v", t.Ratio, *r.MinRatio),
		})
	}
	if r.MaxRatio != nil {
		checks = append(checks, metricCheck{
			passed: t.Ratio <= *r.MaxRatio,
			reason: fmt.Sprintf("分享率 %.2f ≤ %v", t.Ratio, *r.MaxRatio),
		})
	}
	if r.MinSeedingHours != nil {
		checks = append(checks, metricCheck{
			passed: float64(t.SeedingSeconds) >= *r.MinSeedingHours*3600,
			reason: fmt.Sprintf("做种 %.1f 小时 ≥ %v", float64(t.SeedingSeconds)/3600, *r.MinSeedingHours),
		})
	}
	if r.MinAddedHours != nil {
		checks = append(checks, metricCheck{
			passed: float64(t.AddedSeconds) >= *r.MinAddedHours*3600,
			reason: fmt.Sprintf("添加 %.1f 小时 ≥ %v", float64(t.AddedSeconds)/3600, *r.MinAddedHours),
		})
	}
	if r.MinSizeGB != nil {
		checks = append(checks, metricCheck{
			passed: float64(t.Size) >= *r.MinSizeGB*GiB,
			reason: fmt.Sprintf("体积 %.2fGB ≥ %vGB", float64(t.Size)/GiB, *r.MinSizeGB),
		})
	}
	if r.MaxSizeGB != nil {
		checks = append(checks, metricCheck{
			passed: float64(t.Size) <= *r.MaxSizeGB*GiB,
			reason: fmt.Sprintf("体积 %.2fGB ≤ %vGB", float64(t.Size)/GiB, *r.MaxSizeGB),
		})
	}
	if r.MaxUpspeedKBps != nil {
		checks = append(checks, metricCheck{
			passed: t.Upspeed <= *r.MaxUpspeedKBps*1024,
			reason: fmt.Sprintf("上传 %.1fKB/s ≤ %vKB/s", t.Upspeed/1024, *r.MaxUpspeedKBps),
		})
	}

	if len(checks) > 0 {
		if r.MetricLogic == "any" {
			var passedReasons []string
			for _, ch := range checks {
				if ch.passed {
					passedReasons = append(passedReasons, ch.reason)
				}
			}
			if len(passedReasons) == 0 {
				return false, nil
			}
			reasons = append(reasons, "任一数值达标："+strings.Join(passedReasons, "；"))
		} else {
			for _, ch := range checks {
				if !ch.passed {
					return false, nil
				}
				reasons = append(reasons, ch.reason)
			}
		}
	}

	if len(reasons) == 0 {
		reasons = append(reasons, "满足规则全部安全条件")
	}
	return true, reasons
}

// SelectDiskGuard 按低水位目标贪心挑选最少应急淘汰种子，严格遵守已上云与全局保护安全锁。
func (e *CleanEngine) SelectDiskGuard(torrents []NormalizedTorrent, freeSpace *float64, guard DiskGuardConfig) []CleanCandidate {
	if !guard.Enabled || freeSpace == nil {
		return nil
	}
	threshold := guard.FreeSpaceThresholdGB * GiB
	target := guard.TargetFreeSpaceGB * GiB
	if *freeSpace >= threshold || *freeSpace >= target {
		return nil
	}
	minProtectSec := int64(math.Max(0, guard.MinProtectHours) * 3600)

	safe := make([]NormalizedTorrent, 0, len(torrents))
	for _, t := range torrents {
		if t.Progress < 100 || !t.IsTransferred {
			continue
		}
		if t.SeedingSeconds < minProtectSec {
			continue
		}
		if e.globalProtectionReason(t) != "" {
			continue
		}
		safe = append(safe, t)
	}

	sortBy := guard.SortBy
	if sortBy == "" {
		sortBy = "oldest_seeding"
	}
	sort.SliceStable(safe, func(i, j int) bool {
		switch sortBy {
		case "largest_size":
			return safe[i].Size > safe[j].Size
		case "lowest_upspeed":
			return safe[i].Upspeed < safe[j].Upspeed
		case "highest_ratio":
			return safe[i].Ratio > safe[j].Ratio
		default: // oldest_seeding
			return safe[i].SeedingSeconds > safe[j].SeedingSeconds
		}
	})

	labels := map[string]string{
		"oldest_seeding": "做种最久",
		"largest_size":   "体积最大",
		"lowest_upspeed": "上传最慢",
		"highest_ratio":  "分享率最高",
	}
	label := labels[sortBy]
	if label == "" {
		label = "做种最久"
	}

	var selected []CleanCandidate
	projectedFree := *freeSpace
	for _, t := range safe {
		if projectedFree >= target {
			break
		}
		reason := fmt.Sprintf("剩余空间 %.2fGB 低于阈值 %.2fGB；按%s淘汰，目标 %.2fGB",
			*freeSpace/GiB, threshold/GiB, label, target/GiB)
		selected = append(selected, makeCandidate(t, DiskGuardRuleID, "磁盘低水位应急保盘", reason, guard.DeleteFiles))
		if guard.DeleteFiles {
			projectedFree += float64(t.Size)
		}
	}
	return selected
}

// Plan 生成跨下载器去重且遵守规则顺序、单轮上限和磁盘低水位贪心清盘的完整清理计划。
func (e *CleanEngine) Plan(views []DownloaderView) CleanPlan {
	var errs []string
	if e.cfg.GlobalExcludeRegex != "" && e.globalExclude != nil && e.globalExclude.err != nil {
		errs = append(errs, fmt.Sprintf("全局排除名称非法正则：%v", e.globalExclude.err))
	}
	for i := range e.rules {
		if e.rules[i].Enabled {
			errs = append(errs, e.rules[i].regexErrors()...)
		}
	}

	candidates := make([]CleanCandidate, 0)
	selectedKeys := make(map[string]struct{})
	scanned := 0
	for _, v := range views {
		scanned += len(v.Torrents)
	}

	if len(errs) == 0 {
		for i := range e.rules {
			rule := &e.rules[i]
			if !rule.Enabled {
				continue
			}
			ruleCount := 0
			for _, v := range views {
				for _, t := range v.Torrents {
					key := v.Name + "\x00" + t.Hash
					if _, exists := selectedKeys[key]; exists {
						continue
					}
					matched, reasons := e.MatchRule(t, rule)
					if !matched {
						continue
					}
					if rule.MaxDeletePerRun > 0 && ruleCount >= rule.MaxDeletePerRun {
						continue
					}
					candidates = append(candidates, makeCandidate(t, rule.ID, rule.Name, strings.Join(reasons, "；"), rule.DeleteFiles))
					selectedKeys[key] = struct{}{}
					ruleCount++
				}
			}
		}

		// 磁盘低水位应急清盘（先扣除常规规则拟释放空间）
		for _, v := range views {
			if v.FreeSpace == nil {
				continue
			}
			var normalReclaim int64
			for _, c := range candidates {
				if c.Downloader == v.Name && c.DeleteFiles {
					normalReclaim += c.Size
				}
			}
			adjusted := *v.FreeSpace + float64(normalReclaim)
			for _, cand := range e.SelectDiskGuard(v.Torrents, &adjusted, e.cfg.DiskGuard) {
				key := v.Name + "\x00" + cand.Hash
				if _, exists := selectedKeys[key]; exists {
					continue
				}
				candidates = append(candidates, cand)
				selectedKeys[key] = struct{}{}
			}
		}
	}

	var totalSize int64
	for _, c := range candidates {
		totalSize += c.Size
	}
	return CleanPlan{
		Candidates:     candidates,
		CandidateCount: len(candidates),
		TotalSize:      totalSize,
		TotalSizeGB:    roundTo(float64(totalSize)/GiB, 3),
		ScannedCount:   scanned,
		Errors:         errs,
	}
}

// Execute 执行清理计划或 Dry-Run 预演，逐项隔离删除异常。
func (e *CleanEngine) Execute(plan CleanPlan, deleter func(downloader, hash string, deleteFiles bool) (bool, error), dryRun bool) CleanRunResult {
	res := CleanRunResult{
		Success:        true,
		DryRun:         dryRun,
		Candidates:     plan.Candidates,
		CandidateCount: plan.CandidateCount,
		TotalSize:      plan.TotalSize,
		TotalSizeGB:    plan.TotalSizeGB,
		ScannedCount:   plan.ScannedCount,
		Deleted:        []CleanCandidate{},
		Failed:         []CleanCandidate{},
		Errors:         plan.Errors,
	}
	if res.Candidates == nil {
		res.Candidates = []CleanCandidate{}
	}
	if res.Errors == nil {
		res.Errors = []string{}
	}
	if dryRun {
		res.Message = fmt.Sprintf("Dry-Run 模拟预演：命中 %d 个种子", len(res.Candidates))
		return res
	}
	for _, cand := range plan.Candidates {
		item := cand
		ok, err := deleter(cand.Downloader, cand.Hash, cand.DeleteFiles)
		if err != nil {
			ok = false
			item.Error = err.Error()
		}
		if ok {
			res.Deleted = append(res.Deleted, item)
		} else {
			res.Failed = append(res.Failed, item)
		}
	}
	res.Message = fmt.Sprintf("清理完成：成功 %d，失败 %d", len(res.Deleted), len(res.Failed))
	return res
}

func makeCandidate(t NormalizedTorrent, ruleID, ruleName, reason string, deleteFiles bool) CleanCandidate {
	if ruleID == "" {
		ruleID = ruleName
	}
	return CleanCandidate{
		NormalizedTorrent: t,
		RuleID:            ruleID,
		RuleName:          ruleName,
		Reason:            reason,
		DeleteFiles:       deleteFiles,
		SizeGB:            roundTo(float64(t.Size)/GiB, 3),
		SeedingHours:      roundTo(float64(t.SeedingSeconds)/3600, 2),
		AddedHours:        roundTo(float64(t.AddedSeconds)/3600, 2),
	}
}

// ---------------- 工具辅助函数 ----------------

func roundTo(val float64, decimals int) float64 {
	p := math.Pow10(decimals)
	return math.Round(val*p) / p
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func containsStr(list []string, target string) bool {
	for _, item := range list {
		if item == target {
			return true
		}
	}
	return false
}

func dedupCleanStrings(in []string) []string {
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, item := range in {
		v := strings.TrimSpace(item)
		if v == "" {
			continue
		}
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out
}

func firstAny(m map[string]any, keys ...string) any {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			return v
		}
	}
	return nil
}

func firstString(m map[string]any, keys ...string) string {
	v := firstAny(m, keys...)
	if v == nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		return x
	case fmt.Stringer:
		return x.String()
	default:
		return fmt.Sprintf("%v", x)
	}
}

func firstFloatOK(m map[string]any, keys ...string) (float64, bool) {
	for _, k := range keys {
		v, ok := m[k]
		if !ok || v == nil {
			continue
		}
		switch x := v.(type) {
		case float64:
			return x, true
		case float32:
			return float64(x), true
		case int:
			return float64(x), true
		case int64:
			return float64(x), true
		case string:
			if f, err := strconv.ParseFloat(strings.TrimSpace(x), 64); err == nil {
				return f, true
			}
		}
	}
	return 0, false
}

func firstFloat(m map[string]any, keys ...string) float64 {
	f, _ := firstFloatOK(m, keys...)
	return f
}

func extractStringSlice(v any) []string {
	if v == nil {
		return []string{}
	}
	switch x := v.(type) {
	case string:
		replacer := strings.NewReplacer("，", ",", "\n", ",")
		return dedupCleanStrings(strings.Split(replacer.Replace(x), ","))
	case []string:
		return dedupCleanStrings(x)
	case []any:
		raw := make([]string, 0, len(x))
		for _, item := range x {
			if item != nil {
				raw = append(raw, fmt.Sprintf("%v", item))
			}
		}
		return dedupCleanStrings(raw)
	default:
		return []string{}
	}
}

func asAnySlice(v any) []any {
	switch x := v.(type) {
	case []any:
		return x
	case map[string]any:
		out := make([]any, 0, len(x))
		for _, val := range x {
			out = append(out, val)
		}
		return out
	default:
		return nil
	}
}

func asMapSlice(v any) []map[string]any {
	var out []map[string]any
	for _, item := range asAnySlice(v) {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}
