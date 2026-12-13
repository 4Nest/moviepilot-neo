package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/strm"
)

func (s *Server) currentStrmRuntimeConfig(r *http.Request) StrmRuntimeConfig {
	return LoadStrmRuntimeConfig(r.Context(), s.deps.DB, s.deps.DefaultStrmRoot, s.deps.DefaultRedirectBaseURL)
}

func (s *Server) handleCloudStrmOverview(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	rtCfg := s.currentStrmRuntimeConfig(r)

	var totalStrm, miReady, miPending, miFailed int64
	if s.deps.DB != nil {
		totalStrm, _ = s.deps.DB.CountStrmRecords(ctx)
		miReady, miPending, miFailed, _ = s.deps.DB.CountStrmRecordMediaInfoStats(ctx)
	}

	var genStatus strm.GenerateStatus
	if s.deps.StrmGenerator != nil {
		genStatus = s.deps.StrmGenerator.Status()
	}

	sampleURL := ""
	if s.deps.StrmWriter != nil {
		sampleRel, _ := domain.NewMediaRelPath("电影/外语电影/沙丘2 (2024) {tmdb-693134}/沙丘2 (2024) - [2160p] WEB-DL.H265.mkv")
		if qTpl, hasParam := r.URL.Query()["template"]; hasParam {
			tpl := strings.TrimSpace(qTpl[0])
			effBase := ResolveEffectiveRedirectBaseURL(ctx, s.deps.DB, tpl, s.deps.DefaultRedirectBaseURL)
			sampleURL = s.deps.StrmWriter.PreviewRedirectURL(effBase, tpl, strm.WriteInput{
				MediaRelPath: sampleRel,
				StorageSlug:  "u115",
				PickCode:     "ea1b2c3d4e5f",
				CloudPath:    "/media/电影/外语电影/沙丘2 (2024) {tmdb-693134}/沙丘2 (2024) - [2160p] WEB-DL.H265.mkv",
			})
		} else {
			s.deps.StrmWriter.UpdateConfig(s.deps.StrmWriter.Projector(), rtCfg.EffectiveRedirectURL, rtCfg.StrmURLTemplate)
			sampleURL = s.deps.StrmWriter.BuildRedirectURL(strm.WriteInput{
				MediaRelPath: sampleRel,
				StorageSlug:  "u115",
				PickCode:     "ea1b2c3d4e5f",
				CloudPath:    "/media/电影/外语电影/沙丘2 (2024) {tmdb-693134}/沙丘2 (2024) - [2160p] WEB-DL.H265.mkv",
			})
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"data": map[string]any{
			"config":            rtCfg,
			"mappings":          rtCfg.EffectiveMappings,
			"custom_mappings":   rtCfg.CustomMappings,
			"total_strm":        totalStrm,
			"mediainfo_ready":   miReady,
			"mediainfo_pending": miPending,
			"mediainfo_failed":  miFailed,
			"sample_strm_url":   sampleURL,
			"generate_status":   genStatus,
		},
	})
}

func (s *Server) handleCloudStrmSaveMappings(w http.ResponseWriter, r *http.Request) {
	if s.deps.DB == nil {
		writeDetailError(w, http.StatusInternalServerError, "数据库未初始化")
		return
	}
	var req struct {
		CustomMappings  []strm.SyncMapping `json:"custom_mappings"`
		StagingPrefixes []string           `json:"staging_prefixes"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeDetailError(w, http.StatusBadRequest, "STRM 映射参数无效")
		return
	}
	ctx := r.Context()
	// 合并写回 U115StrmConfig，保留原有其他字段
	merged := make(map[string]any)
	if raw, ok, err := s.deps.DB.GetConfig(ctx, U115StrmConfigKey); err == nil && ok && raw != nil {
		if m, isM := raw.(map[string]any); isM {
			for k, v := range m {
				merged[k] = v
			}
		} else if b, merr := json.Marshal(raw); merr == nil {
			_ = json.Unmarshal(b, &merged)
		}
	}
	rtCfg := s.currentStrmRuntimeConfig(r)
	effectiveStaging := rtCfg.StagingPrefixes
	if len(req.StagingPrefixes) > 0 {
		effectiveStaging = req.StagingPrefixes
	}
	cleanCustom := make([]strm.SyncMapping, 0, len(req.CustomMappings))
	for i, m := range req.CustomMappings {
		cDir := normalizeCloudDir(m.CloudDir)
		if cDir == "" {
			continue
		}
		if strm.IsStagingCloudPath(cDir, effectiveStaging) {
			writeJSON(w, http.StatusOK, APIResponse{
				Success: false,
				Message: fmt.Sprintf("禁止将中转目录 %s 添加为 STRM 同步目录", cDir),
			})
			return
		}
		strmDir := strings.TrimSpace(m.StrmDir)
		if strmDir == "" {
			strmDir = DeriveMirrorStrmDir(rtCfg.StrmOutputDir, "/media", cDir)
		}
		name := strings.TrimSpace(m.Name)
		if name == "" {
			name = cDir
		}
		slug := strings.TrimSpace(m.StorageSlug)
		if slug == "" {
			slug = "u115"
		}
		id := strings.TrimSpace(m.ID)
		if id == "" {
			id = fmt.Sprintf("custom-%d", i+1)
		}
		cleanCustom = append(cleanCustom, strm.SyncMapping{
			ID:          id,
			Name:        name,
			Source:      "custom",
			StorageSlug: slug,
			CloudDir:    cDir,
			StrmDir:     strmDir,
			Enabled:     m.Enabled,
			AutoSync:    m.AutoSync,
		})
	}
	merged["custom_mappings"] = cleanCustom
	if len(req.StagingPrefixes) > 0 {
		merged["staging_prefixes"] = req.StagingPrefixes
	}
	if err := s.deps.DB.SetConfig(ctx, U115StrmConfigKey, merged); err != nil {
		writeDetailError(w, http.StatusInternalServerError, "保存 STRM 映射失败")
		return
	}
	if s.deps.Bus != nil {
		s.deps.Bus.Publish(ctx, domain.EventConfigUpdated, map[string]any{"key": U115StrmConfigKey})
	}
	updated := s.currentStrmRuntimeConfig(r)
	writeJSON(w, http.StatusOK, APIResponse{
		Success: true,
		Message: "STRM 同步映射已保存并热生效",
		Data:    updated,
	})
}

func (s *Server) handleCloudStrmGenerate(w http.ResponseWriter, r *http.Request) {
	if s.deps.StrmGenerator == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "STRM 生成器未初始化"})
		return
	}
	var req struct {
		CloudDir    string `json:"cloud_dir"`
		StrmDir     string `json:"strm_dir"`
		StorageSlug string `json:"storage_slug"`
		Mode        string `json:"mode"` // incremental | overwrite | sync_clean
		Sync        bool   `json:"sync"` // 可选同步执行（单测/小目录）
	}
	_ = decodeJSONBody(r, &req)

	rtCfg := s.currentStrmRuntimeConfig(r)
	mode := strm.GenerateMode(strings.ToLower(strings.TrimSpace(req.Mode)))
	switch mode {
	case strm.GenerateModeIncremental, strm.GenerateModeOverwrite, strm.GenerateModeSyncClean:
	default:
		mode = strm.GenerateModeIncremental
	}

	var targets []strm.SyncMapping
	if cDir := normalizeCloudDir(req.CloudDir); cDir != "" {
		if strm.IsStagingCloudPath(cDir, rtCfg.StagingPrefixes) {
			writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "拒绝为中转目录生成 STRM：" + cDir})
			return
		}
		strmDir := strings.TrimSpace(req.StrmDir)
		if strmDir == "" {
			for _, m := range rtCfg.EffectiveMappings {
				if strings.EqualFold(normalizeCloudDir(m.CloudDir), cDir) && strings.TrimSpace(m.StrmDir) != "" {
					strmDir = m.StrmDir
					break
				}
			}
		}
		if strmDir == "" {
			strmDir = DeriveMirrorStrmDir(rtCfg.StrmOutputDir, "/media", cDir)
		}
		slug := strings.TrimSpace(req.StorageSlug)
		if slug == "" {
			slug = "u115"
		}
		targets = []strm.SyncMapping{{
			ID:          "adhoc",
			Name:        cDir,
			Source:      "custom",
			StorageSlug: slug,
			CloudDir:    cDir,
			StrmDir:     strmDir,
			Enabled:     true,
			AutoSync:    true,
		}}
	} else {
		for _, m := range rtCfg.EffectiveMappings {
			if m.Enabled && strings.TrimSpace(m.CloudDir) != "" {
				targets = append(targets, m)
			}
		}
	}
	if len(targets) == 0 {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "没有可用的 115 目录映射，请先配置整理目录或自定义监控目录"})
		return
	}

	genReq := strm.GenerateRequest{
		Mappings:        targets,
		Mode:            mode,
		StagingPrefixes: rtCfg.StagingPrefixes,
	}
	var (
		status strm.GenerateStatus
		err    error
	)
	if req.Sync {
		status, err = s.deps.StrmGenerator.RunSync(r.Context(), genReq)
	} else {
		status, err = s.deps.StrmGenerator.StartAsync(r.Context(), genReq)
	}
	if err != nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: err.Error(), Data: status})
		return
	}
	msg := fmt.Sprintf("已启动 STRM 扫描生成（共 %d 个目录映射）", len(targets))
	if req.Sync {
		msg = fmt.Sprintf("STRM 扫描生成完成：新建 %d / 更新 %d / 未变 %d", status.Created, status.Updated, status.Unchanged)
	}
	writeJSON(w, http.StatusOK, APIResponse{
		Success: true,
		Message: msg,
		Data:    status,
	})
}

func (s *Server) handleCloudStrmGenerateStatus(w http.ResponseWriter, _ *http.Request) {
	var status strm.GenerateStatus
	if s.deps.StrmGenerator != nil {
		status = s.deps.StrmGenerator.Status()
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Data: status})
}

func (s *Server) handleCloudStrmGenerateCancel(w http.ResponseWriter, _ *http.Request) {
	if s.deps.StrmGenerator == nil || !s.deps.StrmGenerator.Cancel() {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "当前没有运行中的 STRM 生成任务"})
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Message: "已发送取消指令"})
}

func (s *Server) handleCloudStrmRewrite(w http.ResponseWriter, r *http.Request) {
	if s.deps.StrmWriter == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "STRM 写入器未初始化"})
		return
	}
	var req struct {
		StrmURLTemplate *string `json:"strm_url_template"`
		SaveTemplate    bool    `json:"save_template"`
	}
	_ = decodeJSONBody(r, &req)
	ctx := r.Context()

	if req.SaveTemplate && req.StrmURLTemplate != nil && s.deps.DB != nil {
		merged := make(map[string]any)
		if raw, ok, err := s.deps.DB.GetConfig(ctx, U115StrmConfigKey); err == nil && ok && raw != nil {
			if m, isM := raw.(map[string]any); isM {
				for k, v := range m {
					merged[k] = v
				}
			} else if b, merr := json.Marshal(raw); merr == nil {
				_ = json.Unmarshal(b, &merged)
			}
		}
		merged["strm_url_template"] = strings.TrimSpace(*req.StrmURLTemplate)
		if err := s.deps.DB.SetConfig(ctx, U115StrmConfigKey, merged); err != nil {
			writeDetailError(w, http.StatusInternalServerError, "保存 STRM 格式配置失败")
			return
		}
		if s.deps.Bus != nil {
			s.deps.Bus.Publish(ctx, domain.EventConfigUpdated, map[string]any{"key": U115StrmConfigKey})
		}
	}

	rtCfg := s.currentStrmRuntimeConfig(r)
	effectiveTpl := rtCfg.StrmURLTemplate
	effectiveBase := rtCfg.EffectiveRedirectURL
	if !req.SaveTemplate && req.StrmURLTemplate != nil {
		effectiveTpl = strings.TrimSpace(*req.StrmURLTemplate)
		effectiveBase = ResolveEffectiveRedirectBaseURL(ctx, s.deps.DB, effectiveTpl, s.deps.DefaultRedirectBaseURL)
	}
	s.deps.StrmWriter.UpdateConfig(s.deps.StrmWriter.Projector(), effectiveBase, effectiveTpl)

	stats, err := s.deps.StrmWriter.RewriteExistingKeepMtime(ctx)
	if err != nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: fmt.Sprintf("批量转换 STRM 失败: %v", err)})
		return
	}

	sampleRel, _ := domain.NewMediaRelPath("电影/外语电影/沙丘2 (2024) {tmdb-693134}/沙丘2 (2024) - [2160p] WEB-DL.H265.mkv")
	sampleURL := s.deps.StrmWriter.BuildRedirectURL(strm.WriteInput{
		MediaRelPath: sampleRel,
		StorageSlug:  "u115",
		PickCode:     "ea1b2c3d4e5f",
		CloudPath:    "/media/电影/外语电影/沙丘2 (2024) {tmdb-693134}/沙丘2 (2024) - [2160p] WEB-DL.H265.mkv",
	})

	writeJSON(w, http.StatusOK, APIResponse{
		Success: true,
		Message: fmt.Sprintf("存量 STRM 转换完成（保留修改时间）：更新 %d / 未变 %d / 缺失 %d / 失败 %d",
			stats.Updated, stats.Unchanged, stats.SkippedMissing, stats.Failed),
		Data: map[string]any{
			"stats":           stats,
			"sample_strm_url": sampleURL,
		},
	})
}

func (s *Server) handleCloudStrmMediaInfoBackfill(w http.ResponseWriter, r *http.Request) {
	if s.deps.DB == nil || s.deps.StrmProber == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "MediaInfo 探测器未初始化"})
		return
	}
	var req struct {
		Limit int `json:"limit"`
	}
	_ = decodeJSONBody(r, &req)
	limit := req.Limit
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	ctx := r.Context()
	pending, err := s.deps.DB.ListPendingMediaInfoStrms(ctx, limit)
	if err != nil {
		writeDetailError(w, http.StatusInternalServerError, "查询待补全 STRM 列表失败")
		return
	}
	probed, failed := 0, 0
	for i := range pending {
		rec := pending[i]
		if _, perr := s.deps.StrmProber.BackfillCloudMediaInfo(ctx, &rec); perr != nil {
			failed++
			continue
		}
		probed++
	}
	writeJSON(w, http.StatusOK, APIResponse{
		Success: true,
		Message: fmt.Sprintf("P2 MediaInfo 补全完成：成功 %d 条，失败 %d 条", probed, failed),
		Data: map[string]any{
			"total_checked": len(pending),
			"probed":        probed,
			"failed":        failed,
		},
	})
}

func (s *Server) handleCloudStrmRecordAction(w http.ResponseWriter, r *http.Request) {
	if s.deps.DB == nil {
		writeDetailError(w, http.StatusInternalServerError, "数据库未初始化")
		return
	}
	var req struct {
		ID       int64  `json:"id"`
		StrmPath string `json:"strm_path"`
		Action   string `json:"action"` // preview | heal | probe | delete
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeDetailError(w, http.StatusBadRequest, "操作参数无效")
		return
	}
	ctx := r.Context()
	var (
		rec *domain.StrmRecord
		err error
	)
	if req.ID > 0 {
		rec, err = s.deps.DB.GetStrmByID(ctx, req.ID)
	} else if strings.TrimSpace(req.StrmPath) != "" {
		rec, err = s.deps.DB.GetStrmByPath(ctx, strings.TrimSpace(req.StrmPath))
	}
	if err != nil || rec == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "未找到对应的 STRM 记录"})
		return
	}

	switch strings.ToLower(strings.TrimSpace(req.Action)) {
	case "preview":
		content := ""
		exists := false
		if raw, rerr := os.ReadFile(rec.StrmPath); rerr == nil {
			content = strings.TrimSpace(string(raw))
			exists = true
		}
		companions := listSiblingLocalCompanions(rec.StrmPath)
		var mi *domain.StrmMediaInfo
		if rec.MediaRelPath != "" {
			mi, _ = s.deps.DB.GetStrmMediaInfoByRelPath(ctx, rec.MediaRelPath)
		}
		writeJSON(w, http.StatusOK, APIResponse{
			Success: true,
			Data: map[string]any{
				"record":     rec,
				"exists":     exists,
				"content":    content,
				"companions": companions,
				"mediainfo":  mi,
			},
		})
	case "heal":
		if s.deps.PlayHealth == nil {
			writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "自愈引擎未初始化"})
			return
		}
		res, herr := s.deps.PlayHealth.Heal(ctx, rec.StrmPath)
		if herr != nil {
			writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: herr.Error()})
			return
		}
		msg := "云端文件健康"
		switch res.Action {
		case "refreshed_pickcode":
			msg = "已刷新 pick_code 并原子重建 STRM"
		case "dead_link":
			msg = "云端源文件已不存在（判定为死链）"
		}
		writeJSON(w, http.StatusOK, APIResponse{Success: true, Message: msg, Data: res})
	case "probe":
		if s.deps.StrmProber == nil {
			writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "MediaInfo 探测器未初始化"})
			return
		}
		mi, perr := s.deps.StrmProber.BackfillCloudMediaInfo(ctx, rec)
		if perr != nil {
			writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: perr.Error()})
			return
		}
		writeJSON(w, http.StatusOK, APIResponse{Success: true, Message: "MediaInfo 探测已更新", Data: mi})
	case "delete":
		if s.deps.StrmWriter == nil {
			writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "STRM 写入器未初始化"})
			return
		}
		if derr := s.deps.StrmWriter.SafeDeleteStrm(ctx, rec.StrmPath); derr != nil {
			writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: derr.Error()})
			return
		}
		writeJSON(w, http.StatusOK, APIResponse{Success: true, Message: "已安全删除 STRM（伴生字幕与 NFO 已保护保留）"})
	default:
		writeDetailError(w, http.StatusBadRequest, "不支持的操作类型")
	}
}

func listSiblingLocalCompanions(strmPath string) []string {
	dir := filepath.Dir(strmPath)
	stem := strings.TrimSuffix(filepath.Base(strmPath), filepath.Ext(strmPath))
	if stem == "" {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		name := ent.Name()
		if !strm.IsProtectedCompanionPath(name) {
			continue
		}
		if len(name) > len(stem) && strings.EqualFold(name[:len(stem)], stem) {
			out = append(out, name)
		}
	}
	return out
}
