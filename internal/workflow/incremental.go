package workflow

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

const (
	// MaxSeenFingerprints 单个动作增量追新基线保留的最大指纹数量，超出后按 LRU/时间滚动淘汰。
	MaxSeenFingerprints = 3000
	// BaselineClockSkew 发布时间对比基线时间的时钟偏差容差（5 分钟）。
	BaselineClockSkew = 5 * time.Minute
)

// IncrementalState 记录单个动作的 only_new 增量去重基线，可直接持久化进 workflow.execution_state。
type IncrementalState struct {
	ScopeSignature string           `json:"scope_signature"`
	BaselineTime   string           `json:"baseline_time"`
	Seen           []string         `json:"seen"`
	SeenAt         map[string]int64 `json:"seen_at,omitempty"`
}

// UnmarshalJSON 兼容反序列化存量 Python 增量基线（支持 seen_at 浮点秒时间戳及混合类型 seen）。
func (s *IncrementalState) UnmarshalJSON(data []byte) error {
	if isJSONNullOrEmpty(data) || !isJSONObject(data) {
		return nil
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	var out IncrementalState
	out.ScopeSignature = decodeFlexString(raw["scope_signature"])
	out.BaselineTime = decodeFlexString(raw["baseline_time"])
	out.Seen = decodeFlexStringSlice(raw["seen"], false)
	if rawSeenAt, ok := raw["seen_at"]; ok && isJSONObject(rawSeenAt) {
		var sm map[string]json.RawMessage
		if json.Unmarshal(rawSeenAt, &sm) == nil && len(sm) > 0 {
			out.SeenAt = make(map[string]int64, len(sm))
			for k, v := range sm {
				if ts, ok := decodeFlexInt64(v); ok {
					out.SeenAt[k] = ts
				}
			}
		}
	}
	*s = out
	return nil
}

// ParseTorrentPubDate 解析多种常见种子发布时间字符串（标准格式 / ISO 8601 / RFC 2822）。
func ParseTorrentPubDate(raw string) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false
	}
	localLayouts := []string{
		"2006-01-02 15:04:05",
		"2006-01-02 15:04",
		"2006-01-02",
		"2006-01-02T15:04:05",
		"2006-01-02T15:04",
	}
	for _, layout := range localLayouts {
		if t, err := time.ParseInLocation(layout, s, time.Local); err == nil {
			return t, true
		}
	}
	tzLayouts := []string{
		time.RFC3339,
		time.RFC3339Nano,
		time.RFC1123Z,
		time.RFC1123,
		time.RFC822Z,
		time.RFC822,
		"Mon, 2 Jan 2006 15:04:05 -0700",
		"Mon, 2 Jan 2006 15:04:05 MST",
		"2006-01-02 15:04:05 -0700",
		"2006-01-02T15:04:05Z07:00",
	}
	for _, layout := range tzLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.In(time.Local), true
		}
	}
	return time.Time{}, false
}

// BuildScopeSignature 根据节点检索范围生成 16 位短签名，范围变化时自动重建追新基线。
func BuildScopeSignature(parts ...any) string {
	norm := make([]string, len(parts))
	for i, part := range parts {
		if part == nil {
			norm[i] = ""
		} else {
			norm[i] = strings.TrimSpace(fmt.Sprint(part))
		}
	}
	sum := sha1.Sum([]byte(strings.Join(norm, "|")))
	return hex.EncodeToString(sum[:])[:16]
}

// TorrentFingerprints 提取单条种子的稳定去重指纹列表（详情页链接 + 标题体积，兜底 enclosure）。
func TorrentFingerprints(info *domain.TorrentInfo) []string {
	if info == nil {
		return nil
	}
	sitePrefix := ""
	switch {
	case info.SiteID > 0:
		sitePrefix = fmt.Sprintf("%d", info.SiteID)
	case strings.TrimSpace(info.SiteName) != "":
		sitePrefix = strings.TrimSpace(info.SiteName)
	default:
		sitePrefix = "rss"
	}

	var fps []string
	if pageURL := strings.TrimSpace(info.PageURL); pageURL != "" {
		fps = append(fps, fmt.Sprintf("%s|url:%s", sitePrefix, pageURL))
	}
	if title := strings.TrimSpace(info.Title); title != "" {
		fps = append(fps, fmt.Sprintf("%s|title:%s|%d", sitePrefix, title, info.Size))
	}
	if len(fps) == 0 {
		if enc := strings.TrimSpace(info.Enclosure); enc != "" {
			fps = append(fps, fmt.Sprintf("%s|enc:%s", sitePrefix, enc))
		}
	}
	return fps
}

// FilterIncremental 执行增量追新基线过滤，并就地更新 stateMap[actionID]（可写入 execution_state）。
//   - 首次运行或检索范围签名变更：将当前全部存量写入 3000 上限基线并返回 ([], true, len(torrents))；
//   - 已有基线：过滤已见指纹或发布时间早于基线时间（含 5 分钟容差）的旧种，放行新种并按 LRU 滚动淘汰保持 <= maxSeen。
func FilterIncremental(
	stateMap map[string]*IncrementalState,
	actionID string,
	scopeSig string,
	torrents []TorrentContext,
	now time.Time,
	maxSeen int,
) (fresh []TorrentContext, baselineInitialized bool, countMeta int) {
	if maxSeen <= 0 {
		maxSeen = MaxSeenFingerprints
	}
	if now.IsZero() {
		now = time.Now()
	}
	nowStr := now.Format("2006-01-02 15:04:05")
	nowUnix := now.Unix()

	existing := stateMap[actionID]
	if existing == nil || existing.ScopeSignature != scopeSig {
		seen := make([]string, 0, min(len(torrents)*2, maxSeen))
		seenIdx := make(map[string]int, len(torrents)*2)
		seenAt := make(map[string]int64, len(torrents)*2)
		for _, tc := range torrents {
			for _, fp := range TorrentFingerprints(tc.TorrentInfo) {
				if _, ok := seenIdx[fp]; ok {
					continue
				}
				seenIdx[fp] = len(seen)
				seen = append(seen, fp)
				seenAt[fp] = nowUnix
			}
		}
		seen, seenAt = trimSeenLRU(seen, seenAt, maxSeen)
		stateMap[actionID] = &IncrementalState{
			ScopeSignature: scopeSig,
			BaselineTime:   nowStr,
			Seen:           seen,
			SeenAt:         seenAt,
		}
		return nil, true, len(torrents)
	}

	// 已存在基线：构建顺序与索引（LRU 尾部为最新）
	seen := make([]string, 0, len(existing.Seen)+len(torrents))
	seenSet := make(map[string]struct{}, len(existing.Seen)+len(torrents))
	seenAt := make(map[string]int64, len(existing.Seen)+len(torrents))
	for _, fp := range existing.Seen {
		if _, dup := seenSet[fp]; dup {
			continue
		}
		seenSet[fp] = struct{}{}
		seen = append(seen, fp)
		if existing.SeenAt != nil && existing.SeenAt[fp] > 0 {
			seenAt[fp] = existing.SeenAt[fp]
		} else {
			seenAt[fp] = nowUnix
		}
	}

	var cutoff *time.Time
	if baseDT, ok := ParseTorrentPubDate(existing.BaselineTime); ok {
		c := baseDT.Add(-BaselineClockSkew)
		cutoff = &c
	}

	touchOrAppend := func(fp string) {
		if _, ok := seenSet[fp]; ok {
			// LRU 刷新：将命中的指纹移至末尾并刷新时间戳
			seenAt[fp] = nowUnix
			for i, item := range seen {
				if item == fp {
					copy(seen[i:], seen[i+1:])
					seen[len(seen)-1] = fp
					break
				}
			}
			return
		}
		seenSet[fp] = struct{}{}
		seen = append(seen, fp)
		seenAt[fp] = nowUnix
	}

	skipped := 0
	for _, tc := range torrents {
		fps := TorrentFingerprints(tc.TorrentInfo)
		matched := false
		for _, fp := range fps {
			if _, ok := seenSet[fp]; ok {
				matched = true
				break
			}
		}
		if matched {
			skipped++
			for _, fp := range fps {
				touchOrAppend(fp)
			}
			continue
		}

		if cutoff != nil && tc.TorrentInfo != nil {
			if pubDT, ok := ParseTorrentPubDate(tc.TorrentInfo.PubDate); ok && pubDT.Before(*cutoff) {
				skipped++
				for _, fp := range fps {
					touchOrAppend(fp)
				}
				continue
			}
		}

		fresh = append(fresh, tc)
		for _, fp := range fps {
			touchOrAppend(fp)
		}
	}

	seen, seenAt = trimSeenLRU(seen, seenAt, maxSeen)
	existing.Seen = seen
	existing.SeenAt = seenAt
	stateMap[actionID] = existing
	return fresh, false, skipped
}

// ReadonlyCheckIncremental 无副作用地比对已有追新基线（用于 Simulate 演练，严禁修改原状态）。
func ReadonlyCheckIncremental(
	state *IncrementalState,
	scopeSig string,
	torrents []TorrentContext,
) (fresh []TorrentContext, skipped int, initialized bool) {
	if state == nil || state.ScopeSignature != scopeSig {
		return torrents, 0, false
	}
	seenSet := make(map[string]struct{}, len(state.Seen))
	for _, fp := range state.Seen {
		seenSet[fp] = struct{}{}
	}
	var cutoff *time.Time
	if baseDT, ok := ParseTorrentPubDate(state.BaselineTime); ok {
		c := baseDT.Add(-BaselineClockSkew)
		cutoff = &c
	}
	for _, tc := range torrents {
		fps := TorrentFingerprints(tc.TorrentInfo)
		hit := false
		for _, fp := range fps {
			if _, ok := seenSet[fp]; ok {
				hit = true
				break
			}
		}
		if hit {
			skipped++
			continue
		}
		if cutoff != nil && tc.TorrentInfo != nil {
			if pubDT, ok := ParseTorrentPubDate(tc.TorrentInfo.PubDate); ok && pubDT.Before(*cutoff) {
				skipped++
				continue
			}
		}
		fresh = append(fresh, tc)
	}
	return fresh, skipped, true
}

func trimSeenLRU(seen []string, seenAt map[string]int64, maxSeen int) ([]string, map[string]int64) {
	if len(seen) <= maxSeen {
		return seen, seenAt
	}
	dropCount := len(seen) - maxSeen
	for i := 0; i < dropCount; i++ {
		delete(seenAt, seen[i])
	}
	trimmed := make([]string, maxSeen)
	copy(trimmed, seen[dropCount:])
	return trimmed, seenAt
}
