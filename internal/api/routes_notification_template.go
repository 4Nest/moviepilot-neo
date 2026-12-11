package api

import (
	"context"
	"crypto/rand"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/notify"
)

func (s *Server) registerNotificationTemplateRoutes() {
	s.mux.HandleFunc("GET /api/v1/system/notification/template/{template_type}", s.RequireAdmin(s.handleGetNotificationTemplate))
	s.mux.HandleFunc("POST /api/v1/system/notification/template/validate", s.RequireAdmin(s.handleValidateNotificationTemplate))
	s.mux.HandleFunc("POST /api/v1/system/notification/template/transpile", s.RequireAdmin(s.handleTranspileNotificationTemplate))
	s.mux.HandleFunc("POST /api/v1/system/notification/template/test", s.RequireInteractiveAdmin(s.handleTestNotificationTemplate))
	s.mux.HandleFunc("POST /api/v1/system/notification/template/{template_type}", s.RequireInteractiveAdmin(s.handleSaveNotificationTemplate))
}

func (s *Server) loadNotificationTemplatesMap(ctx context.Context) (map[string]any, bool) {
	if s.deps.DB == nil {
		return map[string]any{}, false
	}
	raw, ok, err := s.deps.DB.GetConfig(ctx, "NotificationTemplates")
	if err != nil || !ok || raw == nil {
		return map[string]any{}, false
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return map[string]any{}, false
	}
	return notify.RepairLegacyNotificationTemplates(m)
}

// handleGetNotificationTemplate 实现 GET /api/v1/system/notification/template/{template_type}。
func (s *Server) handleGetNotificationTemplate(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tplType := strings.TrimSpace(r.PathValue("template_type"))
	if !notify.IsValidTemplateType(tplType) {
		writeDetailError(w, http.StatusUnprocessableEntity, "未知通知模板："+tplType)
		return
	}

	templates, repaired := s.loadNotificationTemplatesMap(ctx)
	if repaired && s.deps.DB != nil {
		_ = s.deps.DB.SetConfig(ctx, "NotificationTemplates", templates)
	}

	rawTemplate, exists := templates[tplType]
	if !exists || rawTemplate == nil || strings.TrimSpace(fmt.Sprint(rawTemplate)) == "" {
		rawTemplate = notify.DefaultNotificationTemplate(tplType)
	}

	plainTemplate, richHTML := notify.SplitNotificationTemplateParts(rawTemplate)
	richIsGenerated := false
	if strings.TrimSpace(richHTML) == "" {
		richHTML = notify.TranspilePlainTemplateToRichHTML(tplType, plainTemplate)
		richIsGenerated = strings.TrimSpace(richHTML) != ""
	}

	rawStr := ""
	if sVal, ok := rawTemplate.(string); ok {
		rawStr = sVal
	} else {
		rawStr = plainTemplate
	}

	writeJSON(w, http.StatusOK, APIResponse{
		Success: true,
		Data: map[string]any{
			"template_type":     tplType,
			"plain_template":    plainTemplate,
			"rich_html":         richHTML,
			"rich_is_generated": richIsGenerated,
			"raw_template":      rawStr,
		},
	})
}

// handleValidateNotificationTemplate 实现 POST /api/v1/system/notification/template/validate。
func (s *Server) handleValidateNotificationTemplate(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var req struct {
		TemplateType   string `json:"template_type"`
		PlainTemplate  string `json:"plain_template"`
		RichHTML       string `json:"rich_html"`
		RandomizeImage bool   `json:"randomize_image"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeDetailError(w, http.StatusBadRequest, "模板校验请求体格式无效")
		return
	}
	tplType := strings.TrimSpace(req.TemplateType)
	if !notify.IsValidTemplateType(tplType) {
		writeDetailError(w, http.StatusUnprocessableEntity, "未知通知模板："+tplType)
		return
	}

	pool := s.loadCachedMediaImagePool(ctx)
	picker := func(mediaKind string) (string, string) {
		return s.pickCachedMediaImages(pool, mediaKind, req.RandomizeImage)
	}

	result := notify.ValidateNotificationTemplateDraft(tplType, req.PlainTemplate, req.RichHTML, picker)
	writeJSON(w, http.StatusOK, APIResponse{
		Success: true,
		Data:    result,
	})
}

// handleTranspileNotificationTemplate 实现 POST /api/v1/system/notification/template/transpile。
func (s *Server) handleTranspileNotificationTemplate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		TemplateType  string `json:"template_type"`
		PlainTemplate string `json:"plain_template"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeDetailError(w, http.StatusBadRequest, "模板转译请求体格式无效")
		return
	}
	tplType := strings.TrimSpace(req.TemplateType)
	if !notify.IsValidTemplateType(tplType) {
		writeDetailError(w, http.StatusUnprocessableEntity, "未知通知模板："+tplType)
		return
	}
	plainRaw := strings.TrimSpace(req.PlainTemplate)
	if plainRaw == "" {
		writeDetailError(w, http.StatusUnprocessableEntity, "普通模板不能为空")
		return
	}
	if len(plainRaw) > notify.TemplateMaxLength {
		writeDetailError(w, http.StatusUnprocessableEntity, fmt.Sprintf("通知模板 %s 长度超过上限（%d 字符）", tplType, notify.TemplateMaxLength))
		return
	}
	if _, err := notify.MergeNotificationTemplateParts(plainRaw, "", false); err != nil {
		writeDetailError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	richHTML := notify.TranspilePlainTemplateToRichHTML(tplType, plainRaw)
	if strings.TrimSpace(richHTML) == "" {
		writeDetailError(w, http.StatusUnprocessableEntity, "普通模板格式无效，无法转译为 Rich Message 模板")
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{
		Success: true,
		Data: map[string]any{
			"rich_html": richHTML,
		},
	})
}

// handleSaveNotificationTemplate 实现 POST /api/v1/system/notification/template/{template_type}。
func (s *Server) handleSaveNotificationTemplate(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tplType := strings.TrimSpace(r.PathValue("template_type"))
	if !notify.IsValidTemplateType(tplType) {
		writeDetailError(w, http.StatusUnprocessableEntity, "未知通知模板："+tplType)
		return
	}
	var req struct {
		PlainTemplate string `json:"plain_template"`
		RichHTML      string `json:"rich_html"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeDetailError(w, http.StatusBadRequest, "模板保存请求体格式无效")
		return
	}

	// 与 validate 走完全一致的权威门禁（零缓存图检查）
	validation := notify.ValidateNotificationTemplateDraft(tplType, req.PlainTemplate, req.RichHTML, nil)
	if errDetail := notify.FormatValidationErrorSummary(validation, true); errDetail != "" {
		writeDetailError(w, http.StatusUnprocessableEntity, errDetail)
		return
	}

	merged, err := notify.MergeNotificationTemplateParts(req.PlainTemplate, req.RichHTML, true)
	if err != nil {
		writeDetailError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}

	if s.deps.DB == nil {
		writeDetailError(w, http.StatusInternalServerError, "数据库未初始化")
		return
	}

	s.tplSaveMu.Lock()
	templates, _ := s.loadNotificationTemplatesMap(ctx)
	templates[tplType] = merged
	saveErr := s.deps.DB.SetConfig(ctx, "NotificationTemplates", templates)
	s.tplSaveMu.Unlock()

	if saveErr != nil {
		writeDetailError(w, http.StatusInternalServerError, "保存通知模板失败")
		return
	}
	if s.deps.Bus != nil {
		s.deps.Bus.Publish(ctx, domain.EventConfigUpdated, map[string]any{
			"key": "NotificationTemplates",
		})
	}
	writeJSON(w, http.StatusOK, APIResponse{
		Success: true,
		Message: "模板保存成功",
		Data: map[string]any{
			"template_type": tplType,
			"raw_template":  merged,
		},
	})
}

// handleTestNotificationTemplate 实现 POST /api/v1/system/notification/template/test。
func (s *Server) handleTestNotificationTemplate(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var req struct {
		TemplateType  string `json:"template_type"`
		PlainTemplate string `json:"plain_template"`
		RichHTML      string `json:"rich_html"`
		MediaKind     string `json:"media_kind"`
		Mode          string `json:"mode"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeDetailError(w, http.StatusBadRequest, "模板测试请求体格式无效")
		return
	}
	tplType := strings.TrimSpace(req.TemplateType)
	if !notify.IsValidTemplateType(tplType) {
		writeDetailError(w, http.StatusUnprocessableEntity, "未知通知模板："+tplType)
		return
	}
	mediaKind := strings.ToLower(strings.TrimSpace(req.MediaKind))
	if mediaKind == "" {
		mediaKind = "movie"
	}
	if mediaKind != "movie" && mediaKind != "tv" {
		writeDetailError(w, http.StatusUnprocessableEntity, "media_kind 仅支持 movie 或 tv")
		return
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" {
		mode = "rich"
	}
	if mode != "plain" && mode != "rich" {
		writeDetailError(w, http.StatusUnprocessableEntity, "mode 仅支持 plain 或 rich")
		return
	}

	// 与 validate 共享同一门禁
	checkRich := mode == "rich"
	richForCheck := ""
	if checkRich {
		richForCheck = req.RichHTML
	}
	validation := notify.ValidateNotificationTemplateDraft(tplType, req.PlainTemplate, richForCheck, nil)
	if errDetail := notify.FormatValidationErrorSummary(validation, checkRich); errDetail != "" {
		writeDetailError(w, http.StatusUnprocessableEntity, errDetail)
		return
	}

	// 合并未保存草稿
	effRich := ""
	if mode == "rich" {
		effRich = req.RichHTML
	}
	merged, err := notify.MergeNotificationTemplateParts(req.PlainTemplate, effRich, mode == "rich")
	if err != nil {
		writeDetailError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}

	// 脱敏样例 + 本地缓存随机海报
	pool := s.loadCachedMediaImagePool(ctx)
	bd, ps := s.pickCachedMediaImages(pool, mediaKind, true)
	sample := notify.BuildTemplateTestSample(tplType, mediaKind, bd, ps)

	rendered, err := notify.RenderNotificationTemplate(merged, sample.Context)
	if err != nil {
		writeDetailError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}

	if s.deps.Notifier == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "通知分发器未初始化"})
		return
	}

	targets := s.selectEnabledTemplateTestChannels(ctx, tplType, mode)
	if len(targets) == 0 {
		if mode == "rich" {
			writeJSON(w, http.StatusOK, APIResponse{
				Success: false,
				Message: "未找到已启用的 Telegram 通知渠道，无法发送 Rich Message 测试",
			})
			return
		}
		writeJSON(w, http.StatusOK, APIResponse{
			Success: false,
			Message: "未找到已启用的通知渠道，请先启用至少一个通知渠道",
		})
		return
	}

	imgURL := strings.TrimSpace(rendered.Image)
	if imgURL == "" {
		imgURL = sample.ImageURL
	}
	linkURL := strings.TrimSpace(rendered.Link)
	if linkURL == "" {
		linkURL = sample.TorrentLink
	}
	richHTMLToSend := ""
	richMDToSend := ""
	forcePlain := mode == "plain"
	if !forcePlain {
		richHTMLToSend = rendered.RichHTML
		richMDToSend = rendered.RichMarkdown
	}

	var sentChannels []string
	var errMsgs []string
	for _, target := range targets {
		msg := domain.NotificationMessage{
			Channel:      target.driverName,
			MType:        notify.NotificationCategoryForTemplate(tplType),
			Title:        rendered.Title,
			Text:         rendered.Text,
			Image:        imgURL,
			Link:         linkURL,
			ParseMode:    rendered.ParseMode,
			RichHTML:     richHTMLToSend,
			RichMarkdown: richMDToSend,
			ForcePlain:   forcePlain,
		}
		if _, sendErr := s.deps.Notifier.Send(ctx, msg); sendErr != nil {
			errMsgs = append(errMsgs, fmt.Sprintf("%s：%s", target.displayName, sendErr.Error()))
			continue
		}
		sentChannels = append(sentChannels, target.displayName)
	}

	if len(sentChannels) > 0 {
		modeLabel := "Rich Message"
		if mode == "plain" {
			modeLabel = "普通模板"
		}
		writeJSON(w, http.StatusOK, APIResponse{
			Success: true,
			Message: fmt.Sprintf("已发送%s测试（%s）至：%s", modeLabel, sample.SampleLabel, strings.Join(sentChannels, "、")),
			Data: map[string]any{
				"sent_channels": sentChannels,
				"mode":          mode,
				"sample_label":  sample.SampleLabel,
			},
		})
		return
	}

	errText := strings.Join(errMsgs, "；")
	if errText == "" {
		errText = "测试通知发送失败"
	}
	writeJSON(w, http.StatusOK, APIResponse{
		Success: false,
		Message: errText,
	})
}

type templateTestChannelTarget struct {
	driverName  string
	displayName string
	channelType string
	switches    []string
}

func (s *Server) selectEnabledTemplateTestChannels(ctx context.Context, tplType, mode string) []templateTestChannelTarget {
	registered := make(map[string]bool)
	if s.deps.Notifier != nil {
		for _, ch := range s.deps.Notifier.Channels() {
			registered[strings.ToLower(strings.TrimSpace(ch))] = true
		}
	}

	var enabled []templateTestChannelTarget
	if s.deps.DB != nil {
		if raw, ok, err := s.deps.DB.GetConfig(ctx, "Notifications"); err == nil && ok && raw != nil {
			if arr, ok := raw.([]any); ok {
				for _, it := range arr {
					m, ok := it.(map[string]any)
					if !ok {
						continue
					}
					if en, exists := m["enabled"]; exists {
						if b, isBool := en.(bool); isBool && !b {
							continue
						}
					}
					tp := strings.ToLower(strings.TrimSpace(asStringAny(m["type"])))
					if tp == "tg" {
						tp = "telegram"
					}
					name := strings.TrimSpace(asStringAny(m["name"]))
					drvName := name
					if drvName == "" {
						drvName = tp
					}
					if drvName == "" || !registered[strings.ToLower(drvName)] {
						continue
					}
					var sws []string
					if swArr, ok := m["switchs"].([]any); ok {
						for _, sw := range swArr {
							if swStr := strings.TrimSpace(asStringAny(sw)); swStr != "" {
								sws = append(sws, swStr)
							}
						}
					}
					disp := name
					if disp == "" {
						disp = drvName
					}
					enabled = append(enabled, templateTestChannelTarget{
						driverName:  strings.ToLower(drvName),
						displayName: disp,
						channelType: tp,
						switches:    sws,
					})
				}
			}
		}
	}

	// 兼容直接向 Notifier 注册驱动但未写 Notifications 配置表的测试/精简部署场景
	if len(enabled) == 0 && s.deps.Notifier != nil {
		for _, ch := range s.deps.Notifier.Channels() {
			low := strings.ToLower(strings.TrimSpace(ch))
			tp := low
			if strings.Contains(low, "telegram") || low == "tg" {
				tp = "telegram"
			}
			enabled = append(enabled, templateTestChannelTarget{
				driverName:  low,
				displayName: ch,
				channelType: tp,
			})
		}
	}

	if len(enabled) == 0 {
		return nil
	}

	if mode == "rich" {
		var tgOnly []templateTestChannelTarget
		for _, item := range enabled {
			if item.channelType == "telegram" {
				tgOnly = append(tgOnly, item)
			}
		}
		if len(tgOnly) == 0 {
			return nil
		}
		enabled = tgOnly
	}

	wantCat := notify.NotificationCategoryForTemplate(tplType)
	if wantCat != "" {
		var matched []templateTestChannelTarget
		for _, item := range enabled {
			if len(item.switches) == 0 {
				matched = append(matched, item)
				continue
			}
			for _, sw := range item.switches {
				if sw == wantCat {
					matched = append(matched, item)
					break
				}
			}
		}
		if len(matched) > 0 {
			return matched
		}
	}
	return enabled
}

// ==================== 本地 DB 已缓存真实 TMDB 海报随机抽取（零改表） ====================

type cachedMediaImageEntry struct {
	mediaKind   string // "movie" | "tv" | ""
	backdropURL string
	posterURL   string
}

func (s *Server) resolveTMDBImageDomain(ctx context.Context) string {
	domainName := "image.tmdb.org"
	if s.deps.Config != nil {
		if v := strings.TrimSpace(s.deps.Config.GetString(ctx, "TMDB_IMAGE_DOMAIN", "")); v != "" {
			domainName = v
		}
	}
	domainName = strings.TrimPrefix(domainName, "https://")
	domainName = strings.TrimPrefix(domainName, "http://")
	domainName = strings.TrimRight(domainName, "/")
	if domainName == "" {
		return "image.tmdb.org"
	}
	return domainName
}

func normalizeCachedImageURL(raw, tmdbDomain string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	low := strings.ToLower(s)
	if strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://") {
		if u, err := url.Parse(s); err == nil && u.Host != "" {
			return s
		}
		return ""
	}
	if strings.HasPrefix(s, "//") {
		if strings.HasPrefix(s, "///") {
			return ""
		}
		cand := "https:" + s
		if u, err := url.Parse(cand); err == nil && u.Host != "" {
			return cand
		}
		return ""
	}
	cleaned := strings.TrimLeft(s, "/")
	if cleaned == "" {
		return ""
	}
	if strings.HasPrefix(cleaned, "t/p/") {
		return fmt.Sprintf("https://%s/%s", tmdbDomain, cleaned)
	}
	return fmt.Sprintf("https://%s/t/p/original/%s", tmdbDomain, cleaned)
}

func classifyMediaKindFromDBType(rawType string) string {
	s := strings.ToLower(strings.TrimSpace(rawType))
	switch s {
	case "电影", "movie":
		return "movie"
	case "电视剧", "剧集", "tv":
		return "tv"
	default:
		if strings.Contains(s, "剧") || strings.Contains(s, "tv") {
			return "tv"
		}
		if strings.Contains(s, "电影") || strings.Contains(s, "movie") {
			return "movie"
		}
		return ""
	}
}

func (s *Server) loadCachedMediaImagePool(ctx context.Context) []cachedMediaImageEntry {
	if s.deps.DB == nil {
		return nil
	}
	tmdbDomain := s.resolveTMDBImageDomain(ctx)
	seen := make(map[string]bool)
	var pool []cachedMediaImageEntry

	addEntry := func(rawType, rawBackdrop, rawPoster string) {
		bd := normalizeCachedImageURL(rawBackdrop, tmdbDomain)
		ps := normalizeCachedImageURL(rawPoster, tmdbDomain)
		if bd == "" && ps == "" {
			return
		}
		key := bd + "|" + ps
		if seen[key] {
			return
		}
		seen[key] = true
		pool = append(pool, cachedMediaImageEntry{
			mediaKind:   classifyMediaKindFromDBType(rawType),
			backdropURL: bd,
			posterURL:   ps,
		})
	}

	queries := []struct {
		sql         string
		hasTwoImgs  bool
	}{
		{`SELECT COALESCE(type,''), COALESCE(backdrop,''), COALESCE(poster,'') FROM subscribe WHERE COALESCE(backdrop,'') != '' OR COALESCE(poster,'') != '' ORDER BY id DESC LIMIT 120`, true},
		{`SELECT COALESCE(type,''), COALESCE(backdrop,''), COALESCE(poster,'') FROM subscribehistory WHERE COALESCE(backdrop,'') != '' OR COALESCE(poster,'') != '' ORDER BY id DESC LIMIT 120`, true},
		{`SELECT COALESCE(type,''), COALESCE(image,''), COALESCE(poster,'') FROM downloadhistory WHERE COALESCE(image,'') != '' OR COALESCE(poster,'') != '' ORDER BY id DESC LIMIT 120`, true},
		{`SELECT COALESCE(type,''), COALESCE(image,''), '' FROM transferhistory WHERE COALESCE(image,'') != '' ORDER BY id DESC LIMIT 120`, false},
	}

	for _, q := range queries {
		rows, err := s.deps.DB.Query(ctx, q.sql)
		if err != nil {
			continue
		}
		for rows.Next() {
			var tp, img1, img2 string
			if scanErr := rows.Scan(&tp, &img1, &img2); scanErr == nil {
				addEntry(tp, img1, img2)
			}
		}
		_ = rows.Close()
	}

	// 确定性排序，确保非随机预览每次稳定
	sort.SliceStable(pool, func(i, j int) bool {
		if pool[i].mediaKind != pool[j].mediaKind {
			return pool[i].mediaKind < pool[j].mediaKind
		}
		if pool[i].backdropURL != pool[j].backdropURL {
			return pool[i].backdropURL < pool[j].backdropURL
		}
		return pool[i].posterURL < pool[j].posterURL
	})
	return pool
}

func (s *Server) pickCachedMediaImages(pool []cachedMediaImageEntry, mediaKind string, randomize bool) (string, string) {
	if len(pool) == 0 {
		return "", ""
	}
	want := strings.ToLower(strings.TrimSpace(mediaKind))
	var typed []cachedMediaImageEntry
	for _, it := range pool {
		if it.mediaKind == want {
			typed = append(typed, it)
		}
	}
	candidates := typed
	if len(candidates) == 0 {
		candidates = pool
	}

	var withBackdrop []cachedMediaImageEntry
	for _, it := range candidates {
		if it.backdropURL != "" {
			withBackdrop = append(withBackdrop, it)
		}
	}
	effective := withBackdrop
	if len(effective) == 0 {
		effective = candidates
	}
	if len(effective) == 0 {
		return "", ""
	}

	if !randomize {
		return effective[0].backdropURL, effective[0].posterURL
	}

	s.tplImgMu.Lock()
	if s.tplLastImg == nil {
		s.tplLastImg = make(map[string]string)
	}
	lastURL := s.tplLastImg[want]
	s.tplImgMu.Unlock()

	pickPool := effective
	if len(effective) > 1 && lastURL != "" {
		filtered := make([]cachedMediaImageEntry, 0, len(effective))
		for _, it := range effective {
			u := it.backdropURL
			if u == "" {
				u = it.posterURL
			}
			if u != lastURL {
				filtered = append(filtered, it)
			}
		}
		if len(filtered) > 0 {
			pickPool = filtered
		}
	}

	idx := 0
	if len(pickPool) > 1 {
		if n, err := rand.Int(rand.Reader, big.NewInt(int64(len(pickPool)))); err == nil {
			idx = int(n.Int64())
		}
	}
	chosen := pickPool[idx]
	chosenURL := chosen.backdropURL
	if chosenURL == "" {
		chosenURL = chosen.posterURL
	}
	s.tplImgMu.Lock()
	if s.tplLastImg == nil {
		s.tplLastImg = make(map[string]string)
	}
	s.tplLastImg[want] = chosenURL
	s.tplImgMu.Unlock()

	return chosen.backdropURL, chosen.posterURL
}

func asStringAny(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}
