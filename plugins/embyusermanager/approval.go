package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

const (
	ApprovalDataKey    = "approval_requests"
	MaxApprovalHistory = 200
)

// ApprovalRecord 严格兼容存量 plugindata["approval_requests"] 的 JSON 字段契约。
type ApprovalRecord struct {
	ID           string   `json:"id"`
	Status       string   `json:"status"` // pending | approved | manual | rejected
	Username     string   `json:"username"`
	Title        string   `json:"title"`
	Year         string   `json:"year"`
	Type         string   `json:"type"` // 电影 | 电视剧
	Season       *int     `json:"season"`
	Vote         *float64 `json:"vote"`
	Overview     string   `json:"overview"`
	Poster       string   `json:"poster"`
	Backdrop     string   `json:"backdrop"`
	TMDBID       *int     `json:"tmdbid"`
	DoubanID     *string  `json:"doubanid"`
	BangumiID    *int     `json:"bangumiid"`
	AniListID    *int     `json:"anilistid"`
	IMDBID       *string  `json:"imdbid"`
	TVDBID       *int     `json:"tvdbid"`
	MediaSource  *string  `json:"media_source"`
	MediaID      *string  `json:"media_id"`
	MediaIDRaw   *string  `json:"mediaid"`
	EpisodeGroup *string  `json:"episode_group"`
	TotalEpisode *int     `json:"total_episode"`
	BestVersion  int      `json:"best_version"`
	CreatedAt    string   `json:"created_at"`
	HandledAt    *string  `json:"handled_at"`
	HandledBy    *string  `json:"handled_by"`
	SubscribeID  *int64   `json:"subscribe_id"`
	TGSource     *string  `json:"tg_source"`
	TGChatID     *string  `json:"tg_chat_id"`
	TGMessageID  *string  `json:"tg_message_id"`
}

func randomHexID(numBytes int) string {
	b := make([]byte, numBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func nowStr() string {
	return time.Now().Format("2006-01-02 15:04:05")
}

func normalizeMediaType(raw any) string {
	text := strings.TrimSpace(fmt.Sprintf("%v", raw))
	switch strings.ToLower(text) {
	case "电影", "movie":
		return "电影"
	default:
		return "电视剧"
	}
}

func buildApprovalDedupKey(r ApprovalRecord) string {
	mtype := normalizeMediaType(r.Type)
	seasonPart := "M"
	if mtype == "电视剧" && r.Season != nil {
		seasonPart = fmt.Sprintf("S%d", *r.Season)
	}
	if r.TMDBID != nil && *r.TMDBID > 0 {
		return fmt.Sprintf("tmdb:%d:%s", *r.TMDBID, seasonPart)
	}
	if r.DoubanID != nil && strings.TrimSpace(*r.DoubanID) != "" {
		return fmt.Sprintf("douban:%s:%s", strings.TrimSpace(*r.DoubanID), seasonPart)
	}
	if r.BangumiID != nil && *r.BangumiID > 0 {
		return fmt.Sprintf("bangumi:%d:%s", *r.BangumiID, seasonPart)
	}
	if r.AniListID != nil && *r.AniListID > 0 {
		return fmt.Sprintf("anilist:%d:%s", *r.AniListID, seasonPart)
	}
	if r.MediaSource != nil && r.MediaID != nil && *r.MediaSource != "" && *r.MediaID != "" {
		return fmt.Sprintf("%s:%s:%s", *r.MediaSource, *r.MediaID, seasonPart)
	}
	if r.MediaIDRaw != nil && *r.MediaIDRaw != "" {
		return fmt.Sprintf("raw:%s:%s", *r.MediaIDRaw, seasonPart)
	}
	return fmt.Sprintf("title:%s:%s:%s", strings.ToLower(strings.TrimSpace(r.Title)), strings.TrimSpace(r.Year), seasonPart)
}

// formatApprovalMessage 生成 Telegram 订阅审批卡片标题与正文（精确控制简介 <=340 字符）。
func formatApprovalMessage(r ApprovalRecord) (string, string) {
	status := r.Status
	if status == "" {
		status = "pending"
	}
	username := strings.TrimSpace(r.Username)
	if username == "" {
		username = "-"
	}
	title := strings.TrimSpace(r.Title)
	if title == "" {
		title = "未知媒体"
	}
	year := strings.TrimSpace(r.Year)
	contentLine := title
	if year != "" {
		contentLine = fmt.Sprintf("%s (%s)", title, year)
	}
	mtype := normalizeMediaType(r.Type)
	typeDisplay := "电影"
	if mtype == "电视剧" {
		typeDisplay = "剧集"
	}
	actorSuffix := ""
	if r.HandledBy != nil && strings.TrimSpace(*r.HandledBy) != "" {
		actorSuffix = fmt.Sprintf("（操作人：%s）", strings.TrimSpace(*r.HandledBy))
	}

	lines := []string{
		"",
		"👤 申请人：" + username,
		"📌 内容：" + contentLine,
		"📦 类型：" + typeDisplay,
	}
	if mtype == "电视剧" && r.Season != nil {
		lines = append(lines, fmt.Sprintf("🧩 季度：第 %d 季", *r.Season))
	}
	if r.Vote != nil && *r.Vote > 0 {
		lines = append(lines, fmt.Sprintf("⭐ 评分：%.1f", math.Round(*r.Vote*10)/10))
	}
	if overview := strings.TrimSpace(r.Overview); overview != "" {
		runes := []rune(overview)
		trimmed := overview
		if len(runes) > 340 {
			trimmed = strings.TrimRight(string(runes[:339]), " \t\n") + "…"
		}
		lines = append(lines, "", "📝 简介：", trimmed)
	}

	var footer string
	switch status {
	case "approved":
		subPart := ""
		if r.SubscribeID != nil && *r.SubscribeID > 0 {
			subPart = fmt.Sprintf(" #%d", *r.SubscribeID)
		}
		footer = fmt.Sprintf("✅ 已通过并提交 MoviePilot%s%s", subPart, actorSuffix)
	case "manual":
		footer = fmt.Sprintf("📦 已标记手动入库%s", actorSuffix)
	case "rejected":
		footer = fmt.Sprintf("❌ 已拒绝申请%s", actorSuffix)
	default:
		footer = "⚠️ 通过后将立即提交到 MoviePilot。"
	}
	lines = append(lines, "", footer)
	return "🔔 新订阅审批", strings.Join(lines, "\n")
}

// buildApprovalButtons 构造三按钮审批键盘（callback_data 严格控制 <= 64 字节上限）。
func buildApprovalButtons(reqID string) [][]pluginsdk.NotifyButton {
	return [][]pluginsdk.NotifyButton{
		{
			{Text: "通过并提交 MP", CallbackData: fmt.Sprintf("[PLUGIN]EmbyUserManager|sub_approve:%s", reqID)},
			{Text: "标记手动入库", CallbackData: fmt.Sprintf("[PLUGIN]EmbyUserManager|sub_manual:%s", reqID)},
		},
		{
			{Text: "拒绝申请", CallbackData: fmt.Sprintf("[PLUGIN]EmbyUserManager|sub_reject:%s", reqID)},
		},
	}
}

func (p *EmbyUserManagerPlugin) loadApprovals(ctx context.Context) []ApprovalRecord {
	p.mu.RLock()
	host := p.host
	p.mu.RUnlock()
	if host == nil {
		return []ApprovalRecord{}
	}
	var raw []ApprovalRecord
	found, err := host.KVGet(ctx, ApprovalDataKey, &raw)
	if err != nil || !found {
		return []ApprovalRecord{}
	}
	items := make([]ApprovalRecord, 0, len(raw))
	for _, it := range raw {
		if strings.TrimSpace(it.ID) != "" {
			items = append(items, it)
		}
	}
	sort.SliceStable(items, func(i, j int) bool {
		return items[i].CreatedAt > items[j].CreatedAt
	})
	return items
}

func (p *EmbyUserManagerPlugin) saveApprovals(ctx context.Context, items []ApprovalRecord) {
	p.mu.RLock()
	host := p.host
	p.mu.RUnlock()
	if host == nil {
		return
	}
	var pending, handled []ApprovalRecord
	for _, it := range items {
		if it.Status == "pending" {
			pending = append(pending, it)
		} else {
			handled = append(handled, it)
		}
	}
	sort.SliceStable(pending, func(i, j int) bool {
		return pending[i].CreatedAt > pending[j].CreatedAt
	})
	sort.SliceStable(handled, func(i, j int) bool {
		ti := itTime(handled[i])
		tj := itTime(handled[j])
		return ti > tj
	})
	if len(handled) > MaxApprovalHistory {
		handled = handled[:MaxApprovalHistory]
	}
	merged := append(pending, handled...)
	sort.SliceStable(merged, func(i, j int) bool {
		return merged[i].CreatedAt > merged[j].CreatedAt
	})
	_ = host.KVSet(ctx, ApprovalDataKey, merged)
}

func itTime(r ApprovalRecord) string {
	if r.HandledAt != nil && *r.HandledAt != "" {
		return *r.HandledAt
	}
	return r.CreatedAt
}

func (p *EmbyUserManagerPlugin) sendApprovalTelegramCard(ctx context.Context, r ApprovalRecord) (source, chatID, msgID string) {
	cfg := p.getConfig()
	if !cfg.ApprovalNotifyTelegram {
		return "", "", ""
	}
	p.mu.RLock()
	host := p.host
	p.mu.RUnlock()
	if host == nil {
		return "", "", ""
	}
	title, text := formatApprovalMessage(r)
	poster := strings.TrimSpace(r.Poster)
	if poster == "" {
		poster = strings.TrimSpace(r.Backdrop)
	}
	res, err := host.SendMessage(ctx, pluginsdk.NotifyMessageRequest{
		Channel: "telegram",
		MType:   "订阅",
		Title:   title,
		Text:    text,
		Image:   poster,
		UserID:  cfg.ApprovalTGChatID,
		ChatID:  cfg.ApprovalTGChatID,
		Buttons: buildApprovalButtons(r.ID),
	})
	if err != nil || res == nil || !res.Success {
		return "", "", ""
	}
	return res.Source, res.ChatID, res.MessageID
}

func (p *EmbyUserManagerPlugin) syncApprovalTelegramCard(ctx context.Context, r ApprovalRecord, cbSource, cbChatID, cbMsgID string) {
	p.mu.RLock()
	host := p.host
	p.mu.RUnlock()
	if host == nil {
		return
	}
	source := cbSource
	if source == "" && r.TGSource != nil {
		source = *r.TGSource
	}
	chatID := cbChatID
	if chatID == "" && r.TGChatID != nil {
		chatID = *r.TGChatID
	}
	msgID := cbMsgID
	if msgID == "" && r.TGMessageID != nil {
		msgID = *r.TGMessageID
	}
	if chatID == "" || msgID == "" {
		return
	}
	title, text := formatApprovalMessage(r)
	_ = host.EditMessage(ctx, pluginsdk.NotifyMessageRequest{
		Channel:   "telegram",
		Source:    source,
		Title:     title,
		Text:      text,
		ChatID:    chatID,
		UserID:    chatID,
		MessageID: msgID,
		Buttons:   nil, // 清空已操作按钮
	})
}

func (p *EmbyUserManagerPlugin) executeApprovalAction(
	ctx context.Context,
	reqID string,
	action string,
	actor string,
	cbSource, cbChatID, cbMsgID string,
) (bool, string, *ApprovalRecord) {
	act := strings.ToLower(strings.TrimSpace(action))
	if act != "approve" && act != "manual" && act != "reject" && act != "delete" {
		return false, "不支持的审批动作", nil
	}

	p.approvalLock.Lock()
	items := p.loadApprovals(ctx)
	targetIdx := -1
	for i := range items {
		if items[i].ID == reqID {
			targetIdx = i
			break
		}
	}
	if targetIdx < 0 {
		p.approvalLock.Unlock()
		return false, "未找到对应的订阅审批记录", nil
	}

	record := items[targetIdx]
	if act == "delete" {
		items = append(items[:targetIdx], items[targetIdx+1:]...)
		p.saveApprovals(ctx, items)
		p.approvalLock.Unlock()
		return true, fmt.Sprintf("已移除审批记录《%s》", record.Title), &record
	}

	if record.Status != "pending" {
		p.approvalLock.Unlock()
		p.syncApprovalTelegramCard(ctx, record, cbSource, cbChatID, cbMsgID)
		return true, fmt.Sprintf("该申请已处理（当前状态：%s）", record.Status), &record
	}

	p.mu.RLock()
	host := p.host
	p.mu.RUnlock()

	now := nowStr()
	actorCopy := actor
	var actionMsg string

	switch act {
	case "approve":
		if host == nil {
			p.approvalLock.Unlock()
			return false, "宿主客户端未就绪", &record
		}
		mtype := normalizeMediaType(record.Type)
		var season *int
		if mtype == "电视剧" {
			season = record.Season
		}
		addReq := pluginsdk.AddSubscribeRequest{
			Title:         record.Title,
			Year:          record.Year,
			Type:          mtype,
			TMDBID:        record.TMDBID,
			IMDBID:        strVal(record.IMDBID),
			TVDBID:        record.TVDBID,
			DoubanID:      strVal(record.DoubanID),
			BangumiID:     record.BangumiID,
			AniListID:     record.AniListID,
			MediaIDRaw:    strVal(record.MediaIDRaw),
			MediaSource:   strVal(record.MediaSource),
			MediaID:       strVal(record.MediaID),
			EpisodeGroup:  strVal(record.EpisodeGroup),
			Season:        season,
			Poster:        record.Poster,
			Backdrop:      record.Backdrop,
			Vote:          record.Vote,
			Description:   record.Overview,
			TotalEpisode:  record.TotalEpisode,
			BestVersion:   record.BestVersion,
			Username:      record.Username,
			ExistOK:       true,
			OwnerScope:    true,
			SkipIntercept: true,
		}
		res, err := host.AddSubscribe(ctx, addReq)
		if err != nil || res == nil || !res.Success || res.SubscribeID <= 0 {
			reason := "提交 MoviePilot 订阅失败"
			if err != nil {
				reason = err.Error()
			} else if res != nil && res.Message != "" {
				reason = res.Message
			}
			p.approvalLock.Unlock()
			return false, "提交订阅失败：" + reason, &record
		}
		sid := res.SubscribeID
		record.Status = "approved"
		record.SubscribeID = &sid
		record.HandledAt = &now
		record.HandledBy = &actorCopy
		actionMsg = fmt.Sprintf("已通过并提交 MoviePilot：《%s》", record.Title)

	case "manual":
		if host != nil {
			_ = host.AddSubscribeHistory(ctx, pluginsdk.AddSubscribeRequest{
				Title:        record.Title,
				Year:         record.Year,
				Type:         normalizeMediaType(record.Type),
				TMDBID:       record.TMDBID,
				IMDBID:       strVal(record.IMDBID),
				TVDBID:       record.TVDBID,
				DoubanID:     strVal(record.DoubanID),
				BangumiID:    record.BangumiID,
				AniListID:    record.AniListID,
				MediaIDRaw:   strVal(record.MediaIDRaw),
				MediaSource:  strVal(record.MediaSource),
				MediaID:      strVal(record.MediaID),
				EpisodeGroup: strVal(record.EpisodeGroup),
				Season:       record.Season,
				Poster:       record.Poster,
				Backdrop:     record.Backdrop,
				Vote:         record.Vote,
				Description:  record.Overview,
				TotalEpisode: record.TotalEpisode,
				BestVersion:  record.BestVersion,
				Username:     record.Username,
			})
		}
		record.Status = "manual"
		record.HandledAt = &now
		record.HandledBy = &actorCopy
		actionMsg = fmt.Sprintf("已标记手动入库：《%s》", record.Title)

	default: // reject
		record.Status = "rejected"
		record.HandledAt = &now
		record.HandledBy = &actorCopy
		actionMsg = fmt.Sprintf("已拒绝申请：《%s》", record.Title)
	}

	items[targetIdx] = record
	p.saveApprovals(ctx, items)
	p.approvalLock.Unlock()

	p.syncApprovalTelegramCard(ctx, record, cbSource, cbChatID, cbMsgID)
	return true, actionMsg, &record
}

func strPtr(s string) *string {
	v := strings.TrimSpace(s)
	if v == "" {
		return nil
	}
	return &v
}

func strVal(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func safeIntPtr(v any) *int {
	if v == nil {
		return nil
	}
	switch x := v.(type) {
	case int:
		n := x
		return &n
	case int64:
		n := int(x)
		return &n
	case float64:
		n := int(x)
		return &n
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return nil
		}
		if n, err := strconv.Atoi(s); err == nil {
			return &n
		}
	}
	return nil
}

func safeFloatPtr(v any) *float64 {
	if v == nil {
		return nil
	}
	switch x := v.(type) {
	case float64:
		f := x
		return &f
	case int:
		f := float64(x)
		return &f
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return nil
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return &f
		}
	}
	return nil
}
