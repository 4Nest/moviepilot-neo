package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
	"github.com/dlclark/regexp2"
)

// SeedCleanerPlugin 实现 SeedCleaner 保种删种管家 Go 外挂插件。
type SeedCleanerPlugin struct {
	mu         sync.RWMutex
	cfg        Config
	host       *pluginsdk.HostClient
	runLock    sync.Mutex
	lastDryRun *CleanRunResult
}

// NewPlugin 创建默认未启用自动清理的 SeedCleaner 插件实例。
func NewPlugin() *SeedCleanerPlugin {
	return &SeedCleanerPlugin{
		cfg: DefaultConfig(),
	}
}

func (p *SeedCleanerPlugin) Manifest() pluginsdk.Manifest {
	return pluginsdk.Manifest{
		APIVersion:       pluginsdk.CurrentAPIVersion,
		Runtime:          pluginsdk.RuntimeBinary,
		ID:               "SeedCleaner",
		StorageNamespace: "SeedCleaner",
		Name:             "保种删种管家",
		Version:          "2.0.0",
		MinCoreVersion:   "2.0.0",
		Description:      "多维条件与 10 维正则清理规则、已上 115 云端安全锁、Dry-Run 模拟预演与磁盘低水位贪心应急保盘。",
		Author:           "4Nest",
		AuthorURL:        "https://github.com/4Nest",
		Icon:             "clean.png",
		Label:            "下载器,保种,清理",
		Order:            20,
		AuthLevel:        1,
		Binary:           "seedcleaner",
		Permissions: []string{
			pluginsdk.PermKVRead,
			pluginsdk.PermKVWrite,
			pluginsdk.PermConfigRead,
			pluginsdk.PermConfigWrite,
			pluginsdk.PermDownloaderRead,
			pluginsdk.PermDownloaderWrite,
			pluginsdk.PermTransferRead,
			pluginsdk.PermNotifySend,
			pluginsdk.PermUIESM,
		},
		Resources: pluginsdk.ResourcesSpec{MaxMemoryMB: 512},
		UI: pluginsdk.UISpec{
			Mode:          pluginsdk.RenderModeHybrid,
			ESMEntry:      "ui/dist/index.mjs",
			MountProtocol: pluginsdk.MountProtocolLegacyReact,
		},
	}
}

func (p *SeedCleanerPlugin) Init(_ context.Context, host *pluginsdk.HostClient, req pluginsdk.InitRequest) (*pluginsdk.InitResponse, error) {
	p.mu.Lock()
	p.host = host
	p.cfg = mergeConfigFromMap(DefaultConfig(), req.Config)
	enabled := p.cfg.Enabled
	nav := p.sidebarNavLocked()
	crons := p.cronJobsLocked()
	p.mu.Unlock()

	pluginsdk.LogInfo("SeedCleaner 插件已初始化", map[string]any{
		"enabled": enabled,
		"rules":   len(p.getConfig().Rules),
	})
	return &pluginsdk.InitResponse{
		OK:         true,
		Enabled:    enabled,
		SidebarNav: nav,
		CronJobs:   crons,
	}, nil
}

func (p *SeedCleanerPlugin) RuntimeStatus(_ context.Context) (bool, []pluginsdk.SidebarNavItem, []pluginsdk.CronJobSpec) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.cfg.Enabled, p.sidebarNavLocked(), p.cronJobsLocked()
}

func (p *SeedCleanerPlugin) sidebarNavLocked() []pluginsdk.SidebarNavItem {
	if !p.cfg.Enabled {
		return nil
	}
	return []pluginsdk.SidebarNavItem{
		{
			NavKey:     "main",
			Title:      "保种管家",
			Icon:       "broom",
			Section:    "organize",
			Permission: "manage",
			Order:      20,
		},
	}
}

func (p *SeedCleanerPlugin) cronJobsLocked() []pluginsdk.CronJobSpec {
	if !p.cfg.Enabled || strings.TrimSpace(p.cfg.Cron) == "" {
		return nil
	}
	return []pluginsdk.CronJobSpec{
		{
			ID:     "SeedCleanerInspect",
			Name:   "保种删种管家定时巡检",
			Expr:   p.cfg.Cron,
			Action: "/run",
		},
	}
}

func (p *SeedCleanerPlugin) OnCron(ctx context.Context, _ string) error {
	if !p.getConfig().Enabled {
		return nil
	}
	res := p.RunCleanup(ctx, false)
	if !res.Success {
		return fmt.Errorf("%s", res.Message)
	}
	return nil
}

func (p *SeedCleanerPlugin) Stop(_ context.Context) error {
	pluginsdk.LogInfo("SeedCleaner 插件正在停止")
	return nil
}

func (p *SeedCleanerPlugin) getConfig() Config {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.cfg
}

func (p *SeedCleanerPlugin) HandleAction(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	switch {
	case req.Action == "/config" && req.Method == http.MethodGet:
		return pluginsdk.OK(p.getConfig())
	case req.Action == "/config" && (req.Method == http.MethodPost || req.Method == http.MethodPut):
		return p.apiSaveConfig(ctx, req)
	case req.Action == "/overview" && req.Method == http.MethodGet:
		return p.apiOverview(ctx)
	case req.Action == "/templates" && req.Method == http.MethodGet:
		return pluginsdk.OK(PresetTemplates())
	case req.Action == "/templates/import" && req.Method == http.MethodPost:
		return p.apiImportTemplates(ctx, req)
	case req.Action == "/regex/test" && req.Method == http.MethodPost:
		return p.apiRegexTest(req)
	case req.Action == "/dry-run" && req.Method == http.MethodGet:
		p.mu.RLock()
		last := p.lastDryRun
		p.mu.RUnlock()
		if last != nil {
			return pluginsdk.JSON(http.StatusOK, pluginsdk.APIResponse{Success: last.Success, Message: last.Message, Data: last})
		}
		empty := CleanRunResult{
			Success:    true,
			DryRun:     true,
			Message:    "尚未执行 Dry-Run 模拟预演",
			Candidates: []CleanCandidate{},
			Deleted:    []CleanCandidate{},
			Failed:     []CleanCandidate{},
			Errors:     []string{},
		}
		return pluginsdk.JSON(http.StatusOK, pluginsdk.APIResponse{Success: true, Message: empty.Message, Data: empty})
	case req.Action == "/dry-run" && req.Method == http.MethodPost:
		res := p.RunCleanup(ctx, true)
		p.mu.Lock()
		cp := res
		p.lastDryRun = &cp
		p.mu.Unlock()
		return pluginsdk.JSON(http.StatusOK, pluginsdk.APIResponse{Success: res.Success, Message: res.Message, Data: res})
	case req.Action == "/run" && req.Method == http.MethodPost:
		res := p.RunCleanup(ctx, false)
		return pluginsdk.JSON(http.StatusOK, pluginsdk.APIResponse{Success: res.Success, Message: res.Message, Data: res})
	case req.Action == "/history" && req.Method == http.MethodGet:
		return p.apiHistory(ctx)
	case req.Action == "/history" && req.Method == http.MethodDelete:
		return p.apiClearHistory(ctx)
	default:
		return nil
	}
}

func (p *SeedCleanerPlugin) apiSaveConfig(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	var raw map[string]any
	if err := req.DecodeJSON(&raw); err != nil || raw == nil {
		return pluginsdk.Fail("配置格式不正确")
	}
	next := mergeConfigFromMap(DefaultConfig(), raw)
	p.mu.Lock()
	p.cfg = next
	host := p.host
	p.mu.Unlock()

	if host != nil {
		if err := host.ConfigSave(ctx, configToMap(next)); err != nil {
			return pluginsdk.Fail("保存配置到宿主失败：" + err.Error())
		}
	}
	return pluginsdk.OK(next, "保种管家配置已保存")
}

func (p *SeedCleanerPlugin) apiOverview(ctx context.Context) *pluginsdk.ActionResponse {
	views, errs := p.collectSnapshots(ctx, false)
	cfg := p.getConfig()
	thresholdBytes := cfg.DiskGuard.FreeSpaceThresholdGB * GiB

	items := make([]map[string]any, 0, len(views))
	for _, v := range views {
		var seedingCount int
		var totalSize int64
		for _, t := range v.Torrents {
			if t.State == "seeding" || t.State == "stalled" || t.State == "paused" {
				seedingCount++
			}
			totalSize += t.Size
		}
		var freeGB any
		var totalGB any
		lowSpace := false
		if v.FreeSpace != nil {
			freeGB = roundTo(*v.FreeSpace/GiB, 2)
			lowSpace = *v.FreeSpace < thresholdBytes
		}
		if v.TotalSpace != nil {
			totalGB = roundTo(*v.TotalSpace/GiB, 2)
		}
		items = append(items, map[string]any{
			"name":           v.Name,
			"type":           v.Type,
			"torrent_count":  len(v.Torrents),
			"seeding_count":  seedingCount,
			"total_size":     totalSize,
			"total_size_gb":  roundTo(float64(totalSize)/GiB, 2),
			"free_space":     v.FreeSpace,
			"free_space_gb":  freeGB,
			"total_space":    v.TotalSpace,
			"total_space_gb": totalGB,
			"download_speed": v.DownloadSpeed,
			"upload_speed":   v.UploadSpeed,
			"low_space":      lowSpace,
		})
	}
	return pluginsdk.OK(map[string]any{
		"downloaders": items,
		"errors":      errs,
	})
}

func (p *SeedCleanerPlugin) apiImportTemplates(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	var body struct {
		ID  string   `json:"id"`
		IDs []string `json:"ids"`
	}
	if err := req.DecodeJSON(&body); err != nil {
		return pluginsdk.Fail("请求参数解析失败")
	}
	requested := make(map[string]struct{})
	for _, id := range body.IDs {
		if s := strings.TrimSpace(id); s != "" {
			requested[s] = struct{}{}
		}
	}
	if s := strings.TrimSpace(body.ID); s != "" {
		requested[s] = struct{}{}
	}
	if len(requested) == 0 {
		return pluginsdk.Fail("请选择要导入的规则模板")
	}

	cfg := p.getConfig()
	existing := make(map[string]struct{}, len(cfg.Rules))
	for _, r := range cfg.Rules {
		existing[r.ID] = struct{}{}
	}

	var imported []string
	for _, tpl := range PresetTemplates() {
		if _, want := requested[tpl.ID]; !want {
			continue
		}
		if _, dup := existing[tpl.Rule.ID]; dup {
			continue
		}
		cfg.Rules = append(cfg.Rules, tpl.Rule)
		existing[tpl.Rule.ID] = struct{}{}
		imported = append(imported, tpl.Name)
	}
	if len(imported) == 0 {
		return pluginsdk.Fail("所选模板不存在或已导入", cfg)
	}
	cfg = NormalizeConfig(cfg)
	p.mu.Lock()
	p.cfg = cfg
	host := p.host
	p.mu.Unlock()
	if host != nil {
		_ = host.ConfigSave(ctx, configToMap(cfg))
	}
	return pluginsdk.OK(cfg, "已导入："+strings.Join(imported, "、"))
}

func (p *SeedCleanerPlugin) apiRegexTest(req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	var body struct {
		Pattern string `json:"pattern"`
		Text    string `json:"text"`
	}
	if err := req.DecodeJSON(&body); err != nil {
		return pluginsdk.Fail("请求格式不正确")
	}
	if body.Pattern == "" {
		return pluginsdk.Fail("请输入正则表达式")
	}
	if len([]rune(body.Pattern)) > MaxRegexPatternLength {
		msg := fmt.Sprintf("正则表达式长度不能超过 %d 个字符", MaxRegexPatternLength)
		return pluginsdk.Fail(msg, map[string]any{"valid": false, "matched": false, "error": msg})
	}
	if len([]rune(body.Text)) > MaxRegexTextLength {
		msg := fmt.Sprintf("测试样本文本长度不能超过 %d 个字符", MaxRegexTextLength)
		return pluginsdk.Fail(msg, map[string]any{"valid": false, "matched": false, "error": msg})
	}

	re, err := regexp2.Compile(body.Pattern, regexp2.IgnoreCase|regexp2.Unicode)
	if err != nil {
		friendly := fmt.Sprintf("正则表达式语法错误：%v", err)
		return pluginsdk.OK(map[string]any{"valid": false, "matched": false, "error": friendly}, friendly)
	}
	re.MatchTimeout = RegexMatchTimeout
	match, err := re.FindStringMatch(body.Text)
	if err != nil {
		friendly := fmt.Sprintf("正则匹配超时或异常：%v", err)
		return pluginsdk.OK(map[string]any{"valid": false, "matched": false, "error": friendly}, friendly)
	}
	if match == nil {
		return pluginsdk.OK(map[string]any{
			"valid":   true,
			"matched": false,
			"match":   "",
			"groups":  []string{},
			"error":   "",
		})
	}
	groups := make([]string, 0)
	allGroups := match.Groups()
	for i := 1; i < len(allGroups); i++ {
		groups = append(groups, allGroups[i].String())
	}
	return pluginsdk.OK(map[string]any{
		"valid":   true,
		"matched": true,
		"match":   match.String(),
		"groups":  groups,
		"error":   "",
	})
}

func (p *SeedCleanerPlugin) apiHistory(ctx context.Context) *pluginsdk.ActionResponse {
	history := p.loadHistory(ctx)
	return pluginsdk.OK(history)
}

func (p *SeedCleanerPlugin) apiClearHistory(ctx context.Context) *pluginsdk.ActionResponse {
	p.mu.RLock()
	host := p.host
	p.mu.RUnlock()
	if host != nil {
		_ = host.KVSet(ctx, "history", []HistoryEntry{})
	}
	return pluginsdk.OK([]HistoryEntry{}, "清理历史已清空")
}

// RunCleanup 执行完整巡检（dryRun=true 仅预演不删种；dryRun=false 真删、写 200 条历史并发报告）。
func (p *SeedCleanerPlugin) RunCleanup(ctx context.Context, dryRun bool) CleanRunResult {
	if !p.runLock.TryLock() {
		return CleanRunResult{
			Success:    false,
			DryRun:     dryRun,
			Message:    "已有一次清理任务正在执行",
			Candidates: []CleanCandidate{},
			Deleted:    []CleanCandidate{},
			Failed:     []CleanCandidate{},
			Errors:     []string{},
		}
	}
	defer p.runLock.Unlock()

	views, collectErrs := p.collectSnapshots(ctx, true)
	cfg := p.getConfig()
	engine := NewCleanEngine(cfg)
	plan := engine.Plan(views)
	plan.Errors = append(collectErrs, plan.Errors...)

	for _, e := range plan.Errors {
		if strings.Contains(e, "非法正则") {
			return CleanRunResult{
				Success:        false,
				DryRun:         dryRun,
				Message:        "存在非法正则，已停止本次清理",
				Candidates:     plan.Candidates,
				CandidateCount: plan.CandidateCount,
				TotalSize:      plan.TotalSize,
				TotalSizeGB:    plan.TotalSizeGB,
				ScannedCount:   plan.ScannedCount,
				Deleted:        []CleanCandidate{},
				Failed:         []CleanCandidate{},
				Errors:         plan.Errors,
			}
		}
	}

	p.mu.RLock()
	host := p.host
	p.mu.RUnlock()

	deleter := func(downloader, hash string, deleteFiles bool) (bool, error) {
		if host == nil {
			return false, fmt.Errorf("宿主客户端未连接")
		}
		ok, msg, err := host.DeleteTorrent(ctx, pluginsdk.DeleteTorrentRequest{
			Downloader:  downloader,
			Hash:        hash,
			DeleteFiles: deleteFiles,
		})
		if err != nil {
			return false, err
		}
		if !ok && msg != "" {
			return false, fmt.Errorf("%s", msg)
		}
		return ok, nil
	}

	result := engine.Execute(plan, deleter, dryRun)
	if !dryRun && (len(result.Deleted) > 0 || len(result.Failed) > 0) {
		p.recordHistory(ctx, result)
	}
	if !dryRun && len(result.Deleted) > 0 && cfg.Notify {
		p.notifyResult(ctx, result)
	}
	return result
}

func (p *SeedCleanerPlugin) collectSnapshots(ctx context.Context, checkTransferred bool) ([]DownloaderView, []string) {
	p.mu.RLock()
	host := p.host
	cfg := p.cfg
	p.mu.RUnlock()

	if host == nil {
		return nil, []string{"宿主客户端未就绪"}
	}
	rawSnapshots, err := host.ListDownloaders(ctx)
	if err != nil {
		return nil, []string{"获取下载器列表失败：" + err.Error()}
	}

	var errs []string
	activeSaveDirs := make(map[string]struct{})
	var validRaw []pluginsdk.DownloaderSnapshot
	for _, snap := range rawSnapshots {
		dt := strings.ToLower(strings.TrimSpace(snap.Type))
		if dt != "qbittorrent" && dt != "transmission" {
			continue
		}
		if snap.Error != "" {
			errs = append(errs, fmt.Sprintf("下载器 %s 采集失败：%s", snap.Name, snap.Error))
			continue
		}
		if checkTransferred {
			for _, rawT := range snap.Torrents {
				normSave := NormalizePath(firstString(rawT, "save_path", "downloadDir", "download_dir", "savePath"))
				if normSave != "" && normSave != "/" {
					activeSaveDirs[normSave] = struct{}{}
				}
			}
		}
		validRaw = append(validRaw, snap)
	}

	var safetyIndex *TransferSafetyIndex
	if checkTransferred {
		safetyItems, sErr := host.ListTransferSafetyItems(ctx)
		if sErr != nil {
			pluginsdk.LogWarn("批量查询已上云安全索引失败，本轮将所有种子视作未上云保护", map[string]any{"error": sErr.Error()})
			errs = append(errs, "查询整理上云安全索引失败："+sErr.Error())
		} else {
			safetyIndex = BuildTransferSafetyIndex(safetyItems, activeSaveDirs)
		}
	}

	engine := NewCleanEngine(cfg)
	now := time.Now()
	views := make([]DownloaderView, 0, len(validRaw))
	for _, snap := range validRaw {
		torrents := make([]NormalizedTorrent, 0, len(snap.Torrents))
		for _, rawT := range snap.Torrents {
			torrents = append(torrents, engine.NormalizeTorrent(rawT, snap.Name, safetyIndex, now))
		}
		views = append(views, DownloaderView{
			Name:          snap.Name,
			Type:          strings.ToLower(snap.Type),
			FreeSpace:     snap.FreeSpace,
			TotalSpace:    snap.TotalSpace,
			DownloadSpeed: snap.DownloadSpeed,
			UploadSpeed:   snap.UploadSpeed,
			Torrents:      torrents,
		})
	}
	return views, errs
}

func (p *SeedCleanerPlugin) loadHistory(ctx context.Context) []HistoryEntry {
	p.mu.RLock()
	host := p.host
	p.mu.RUnlock()
	if host == nil {
		return []HistoryEntry{}
	}
	var history []HistoryEntry
	found, err := host.KVGet(ctx, "history", &history)
	if err != nil || !found || history == nil {
		return []HistoryEntry{}
	}
	return history
}

func (p *SeedCleanerPlugin) recordHistory(ctx context.Context, res CleanRunResult) {
	p.mu.RLock()
	host := p.host
	p.mu.RUnlock()
	if host == nil {
		return
	}
	current := p.loadHistory(ctx)
	ts := time.Now().Format("2006-01-02 15:04:05")
	entries := make([]HistoryEntry, 0, len(res.Deleted)+len(res.Failed))
	for _, item := range res.Deleted {
		entries = append(entries, HistoryEntry{Time: ts, Status: "success", CleanCandidate: item})
	}
	for _, item := range res.Failed {
		entries = append(entries, HistoryEntry{Time: ts, Status: "failed", CleanCandidate: item})
	}
	merged := append(entries, current...)
	if len(merged) > MaxHistoryItems {
		merged = merged[:MaxHistoryItems]
	}
	_ = host.KVSet(ctx, "history", merged)
}

func (p *SeedCleanerPlugin) notifyResult(ctx context.Context, res CleanRunResult) {
	p.mu.RLock()
	host := p.host
	p.mu.RUnlock()
	if host == nil {
		return
	}
	var totalBytes int64
	ruleCounts := make(map[string]int)
	for _, item := range res.Deleted {
		totalBytes += item.Size
		rn := item.RuleName
		if rn == "" {
			rn = "未知规则"
		}
		ruleCounts[rn]++
	}
	names := make([]string, 0, len(ruleCounts))
	for n := range ruleCounts {
		names = append(names, n)
	}
	sort.Strings(names)
	parts := make([]string, 0, len(names))
	for _, n := range names {
		parts = append(parts, fmt.Sprintf("%s %d 项", n, ruleCounts[n]))
	}
	text := fmt.Sprintf("成功清理 %d 个种子，释放约 %.2fGB；失败 %d 个。\n%s",
		len(res.Deleted), float64(totalBytes)/GiB, len(res.Failed), strings.Join(parts, "；"))
	_, _ = host.SendMessage(ctx, pluginsdk.NotifyMessageRequest{
		MType: "插件",
		Title: "保种删种管家清理报告",
		Text:  text,
	})
}

// UISchema 返回标准声明式 JSON UI Schema（模式 A 零前端构建兜底 + 模式 B ESM 共用结构）。
func (p *SeedCleanerPlugin) UISchema(ctx context.Context) (*pluginsdk.UISchema, error) {
	cfg := p.getConfig()
	history := p.loadHistory(ctx)
	enabledRules := 0
	for _, r := range cfg.Rules {
		if r.Enabled {
			enabledRules++
		}
	}

	stateText := "已停用"
	stateTone := "warning"
	if cfg.Enabled {
		stateText = "运行中"
		stateTone = "success"
	}

	return &pluginsdk.UISchema{
		SchemaVersion: pluginsdk.UISchemaVersion,
		PluginID:      "SeedCleaner",
		Title:         "保种删种管家",
		Subtitle:      "跨 qB/TR 统一种子快照 · 115 已上云强制安全锁 · 10 维正则与磁盘低水位贪心应急保盘",
		RenderMode:    pluginsdk.RenderModeHybrid,
		ESMEntry:      "/api/v1/plugin/assets/SeedCleaner/ui/dist/index.mjs",
		KPIs: []pluginsdk.KPICard{
			{ID: "state", Label: "巡检状态", Value: stateText, Hint: "Cron: " + cfg.Cron, Tone: stateTone},
			{ID: "rules", Label: "活跃清理规则", Value: fmt.Sprintf("%d / %d", enabledRules, len(cfg.Rules)), Tone: "info"},
			{ID: "protect_tags", Label: "全局保护标签", Value: fmt.Sprintf("%d", len(cfg.ProtectTags)), Hint: strings.Join(cfg.ProtectTags, ", "), Tone: "neutral"},
			{ID: "history_count", Label: "最近清理历史", Value: fmt.Sprintf("%d", len(history)), Unit: "条", Tone: "neutral"},
		},
		HeaderActions: []pluginsdk.UIActionButton{
			{ID: "dry_run", Label: "Dry-Run 模拟预演", Variant: "secondary", Icon: "play", Action: "/dry-run", Method: "POST", OpensDryRunView: true},
			{
				ID:             "run_now",
				Label:          "立即执行清理",
				Variant:        "danger",
				Icon:           "trash-2",
				Action:         "/run",
				Method:         "POST",
				ConfirmTitle:   "确认执行真实删种清理？",
				ConfirmMessage: "将严格校验 115 已上云安全锁与全局保护标签后执行删除，建议先运行 Dry-Run 预演核对。",
				RefreshAfter:   true,
			},
		},
		Tabs: []pluginsdk.UITab{
			{
				ID:    "overview",
				Label: "下载器概况与基础策略",
				Icon:  "hard-drive",
				Sections: []pluginsdk.UISection{
					{
						ID:         "downloaders",
						Title:      "下载器磁盘与做种概况",
						Kind:       pluginsdk.SectionKindCardGrid,
						DataAction: "/overview",
						DataPath:   "data.downloaders",
						EmptyText:  "未检测到已启用的 qBittorrent / Transmission 下载器",
					},
					{
						ID:           "global_form",
						Title:        "全局保护与磁盘低水位应急保盘",
						Kind:         pluginsdk.SectionKindForm,
						DataAction:   "/config",
						DataPath:     "data",
						SubmitAction: "/config",
						SubmitMethod: "POST",
						Fields: []pluginsdk.UIFormField{
							{Key: "enabled", Label: "启用定时巡检", Type: "boolean", Default: false},
							{Key: "cron", Label: "巡检 Cron 表达式", Type: "cron", Default: "*/30 * * * *"},
							{Key: "notify", Label: "清理完成后发送通知", Type: "boolean", Default: true},
							{Key: "only_completed", Label: "仅允许清理已完成种子", Type: "boolean", Default: true},
							{Key: "protect_tags", Label: "全局保护标签", Type: "tags", Default: []string{"保种", "辅种", "勿删", "keep"}, ColSpan: 2},
							{Key: "global_exclude_regex", Label: "全局名称排除正则", Type: "regex", Placeholder: "如 -(HDArea|WiKi|FRDS)$", ColSpan: 2},
							{Key: "disk_guard.enabled", Label: "开启磁盘低水位应急清盘", Type: "boolean", Default: false},
							{Key: "disk_guard.free_space_threshold_gb", Label: "触发阈值 (GB)", Type: "number", Default: 50},
							{Key: "disk_guard.target_free_space_gb", Label: "目标释放水位 (GB)", Type: "number", Default: 100},
							{Key: "disk_guard.min_protect_hours", Label: "新种最短保护 (小时)", Type: "number", Default: 72},
							{
								Key: "disk_guard.sort_by", Label: "贪心淘汰排序", Type: "select", Default: "oldest_seeding",
								Options: []pluginsdk.UIOption{
									{Label: "做种最久优先", Value: "oldest_seeding"},
									{Label: "体积最大优先", Value: "largest_size"},
									{Label: "上传最慢优先", Value: "lowest_upspeed"},
									{Label: "分享率最高优先", Value: "highest_ratio"},
								},
							},
							{Key: "disk_guard.delete_files", Label: "应急清盘同时删除源文件", Type: "boolean", Default: true},
						},
					},
				},
			},
			{
				ID:    "rules",
				Label: "清理规则与模板",
				Icon:  "sliders",
				Badge: fmt.Sprintf("%d", len(cfg.Rules)),
				Sections: []pluginsdk.UISection{
					{
						ID:         "rules_table",
						Title:      "10 维正则与数值清理规则表",
						Kind:       pluginsdk.SectionKindRuleTable,
						DataAction: "/config",
						DataPath:   "data.rules",
						Columns: []pluginsdk.UITableColumn{
							{Key: "name", Label: "规则名称", Type: "text"},
							{Key: "enabled", Label: "启用", Type: "boolean"},
							{Key: "metric_logic", Label: "指标逻辑", Type: "badge"},
							{Key: "require_transferred", Label: "需已上115", Type: "boolean"},
							{Key: "delete_files", Label: "删源文件", Type: "boolean"},
							{Key: "max_delete_per_run", Label: "单轮上限", Type: "number", Mono: true},
						},
						EmptyText: "暂无清理规则，可从下方预设模板一键导入",
					},
				},
			},
			{
				ID:    "dry_run",
				Label: "Dry-Run 预演",
				Icon:  "flask-conical",
				Sections: []pluginsdk.UISection{
					{
						ID:         "dry_run_table",
						Title:      "命中候选种子清单（不触发真实删种）",
						Kind:       pluginsdk.SectionKindDryRunTable,
						DataAction: "/dry-run",
						DataPath:   "data.candidates",
						Columns: []pluginsdk.UITableColumn{
							{Key: "downloader", Label: "下载器", Type: "badge"},
							{Key: "name", Label: "种子名称", Type: "text"},
							{Key: "size_gb", Label: "体积 (GB)", Type: "number", Mono: true},
							{Key: "ratio", Label: "分享率", Type: "number", Mono: true},
							{Key: "seeding_hours", Label: "做种 (h)", Type: "number", Mono: true},
							{Key: "cloud_uploaded", Label: "已上115", Type: "boolean"},
							{Key: "rule_name", Label: "命中规则", Type: "badge"},
							{Key: "reason", Label: "详细原因", Type: "text"},
						},
						EmptyText: "点击「Dry-Run 模拟预演」查看当前命中的候选种子",
					},
				},
			},
			{
				ID:    "history",
				Label: "历史记录与日志",
				Icon:  "history",
				Sections: []pluginsdk.UISection{
					{
						ID:         "history_table",
						Title:      "最近清理历史（最多 200 条）",
						Kind:       pluginsdk.SectionKindDataTable,
						DataAction: "/history",
						DataPath:   "data",
						Actions: []pluginsdk.UIActionButton{
							{
								ID:             "clear_history",
								Label:          "清空历史",
								Variant:        "ghost",
								Action:         "/history",
								Method:         "DELETE",
								ConfirmTitle:   "清空清理历史？",
								ConfirmMessage: "此操作仅清除记录，不会影响下载器中的任何种子。",
								RefreshAfter:   true,
							},
						},
						Columns: []pluginsdk.UITableColumn{
							{Key: "time", Label: "时间", Type: "datetime", Mono: true},
							{Key: "status", Label: "结果", Type: "badge"},
							{Key: "downloader", Label: "下载器", Type: "badge"},
							{Key: "name", Label: "种子名称", Type: "text"},
							{Key: "size_gb", Label: "体积 (GB)", Type: "number", Mono: true},
							{Key: "rule_name", Label: "规则", Type: "badge"},
							{Key: "reason", Label: "原因", Type: "text"},
						},
						EmptyText: "暂无历史清理记录",
					},
					{
						ID:       "plugin_logs",
						Title:    "插件实时日志",
						Kind:     pluginsdk.SectionKindLogStream,
						LogScope: "plugin:SeedCleaner",
					},
				},
			},
		},
	}, nil
}

func mergeConfigFromMap(base Config, raw map[string]any) Config {
	if len(raw) == 0 {
		return NormalizeConfig(base)
	}
	mergedMap := configToMap(base)
	for k, v := range raw {
		if k == "disk_guard" {
			if sub, ok := v.(map[string]any); ok {
				baseGuard, _ := mergedMap["disk_guard"].(map[string]any)
				if baseGuard == nil {
					baseGuard = map[string]any{}
				}
				for gk, gv := range sub {
					baseGuard[gk] = gv
				}
				mergedMap["disk_guard"] = baseGuard
				continue
			}
		}
		if k == "protect_tags" {
			mergedMap["protect_tags"] = extractStringSlice(v)
			continue
		}
		mergedMap[k] = v
	}
	// 兼容旧规则字段里的逗号字符串 states / downloaders 与空串可空数字
	if rawRules, ok := mergedMap["rules"].([]any); ok {
		cleanRules := make([]any, 0, len(rawRules))
		for _, item := range rawRules {
			rm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			clean := make(map[string]any, len(rm))
			for rk, rv := range rm {
				switch rk {
				case "downloaders", "states":
					clean[rk] = extractStringSlice(rv)
				case "min_ratio", "max_ratio", "min_seeding_hours", "min_added_hours", "min_size_gb", "max_size_gb", "max_upspeed_kbps":
					if s, isStr := rv.(string); isStr && strings.TrimSpace(s) == "" {
						clean[rk] = nil
					} else {
						clean[rk] = rv
					}
				default:
					clean[rk] = rv
				}
			}
			cleanRules = append(cleanRules, clean)
		}
		mergedMap["rules"] = cleanRules
	}

	b, err := json.Marshal(mergedMap)
	if err != nil {
		return NormalizeConfig(base)
	}
	var out Config
	if err := json.Unmarshal(b, &out); err != nil {
		return NormalizeConfig(base)
	}
	return NormalizeConfig(out)
}

func configToMap(cfg Config) map[string]any {
	b, _ := json.Marshal(cfg)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	if m == nil {
		m = map[string]any{}
	}
	return m
}
