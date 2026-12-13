package main

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/chain"
	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/notify"
)

const (
	defaultTransferNotifyDebounce = 1500 * time.Millisecond
	defaultTransferNotifyRecheck  = 3 * time.Second
	defaultTransferNotifyMaxWait  = 10 * time.Minute
)

// aggregatedTransferBatch 表示同一作品（剧集按季分组、电影按作品分组）在短窗口或整季上传队列期间合并后的入库批次。
type aggregatedTransferBatch struct {
	Key            string
	FirstAt        time.Time
	TMDBID         int
	Title          string
	Year           string
	Category       string
	MediaType      domain.MediaType
	Season         int
	VoteAverage    float64
	ResourceTerm   string
	Image          string
	FirstRelPath   domain.MediaRelPath
	DownloadHashes map[string]struct{}
	EpisodeSet     map[int]struct{}
	FileCount      int
	TotalSize      int64
	HasLocal       bool
	HasCloud       bool
	timer          *time.Timer
}

func (b *aggregatedTransferBatch) sortedEpisodes() []int {
	if len(b.EpisodeSet) == 0 {
		return nil
	}
	out := make([]int, 0, len(b.EpisodeSet))
	for ep := range b.EpisodeSet {
		if ep > 0 {
			out = append(out, ep)
		}
	}
	sort.Ints(out)
	return out
}

func (b *aggregatedTransferBatch) anyDownloadHash() string {
	for h := range b.DownloadHashes {
		if h != "" {
			return h
		}
	}
	return ""
}

// transferNotifyAggregator 将同一部剧同季（或同一部电影多文件）的密集入库与 115 排队上传入库事件
// 智能聚合成单条汇总通知，彻底根治整季入库逐集刷屏，同时保证单集追更低延迟送达。
type transferNotifyAggregator struct {
	mu             sync.Mutex
	batches        map[string]*aggregatedTransferBatch
	closed         bool
	idleDebounce   time.Duration
	recheckWait    time.Duration
	maxWait        time.Duration
	pendingChecker func(tmdbID int, title string, season int, downloadHash string) bool
	emitFn         func(ctx context.Context, batch *aggregatedTransferBatch)
}

func newTransferNotifyAggregator(
	idleDebounce, recheckWait, maxWait time.Duration,
	pendingChecker func(tmdbID int, title string, season int, downloadHash string) bool,
	emitFn func(ctx context.Context, batch *aggregatedTransferBatch),
) *transferNotifyAggregator {
	if idleDebounce <= 0 {
		idleDebounce = defaultTransferNotifyDebounce
	}
	if recheckWait <= 0 {
		recheckWait = defaultTransferNotifyRecheck
	}
	if maxWait <= 0 {
		maxWait = defaultTransferNotifyMaxWait
	}
	return &transferNotifyAggregator{
		batches:        make(map[string]*aggregatedTransferBatch),
		idleDebounce:   idleDebounce,
		recheckWait:    recheckWait,
		maxWait:        maxWait,
		pendingChecker: pendingChecker,
		emitFn:         emitFn,
	}
}

func buildTransferNotifyGroupKey(p chain.TransferCompleteEventPayload) string {
	title := strings.ToLower(strings.TrimSpace(p.Title))
	if title == "" {
		title = strings.ToLower(strings.TrimSpace(p.MediaRelPath.Base()))
	}
	year := strings.TrimSpace(p.Year)
	isTV := p.MediaType == domain.MediaTypeTV || p.Season > 0 || len(p.Episodes) > 0
	if isTV {
		if p.TMDBID > 0 {
			return fmt.Sprintf("tv:tmdb:%d:s%d", p.TMDBID, p.Season)
		}
		return fmt.Sprintf("tv:title:%s:y%s:s%d", title, year, p.Season)
	}
	if p.TMDBID > 0 {
		return fmt.Sprintf("movie:tmdb:%d", p.TMDBID)
	}
	return fmt.Sprintf("movie:title:%s:y%s", title, year)
}

func (a *transferNotifyAggregator) Add(p chain.TransferCompleteEventPayload) {
	if a == nil || a.emitFn == nil {
		return
	}
	key := buildTransferNotifyGroupKey(p)
	now := time.Now()
	sizeBytes := p.TotalSize
	if sizeBytes <= 0 {
		sizeBytes = p.FileSize
	}

	var flushNow *aggregatedTransferBatch

	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return
	}
	b, exists := a.batches[key]
	if !exists {
		b = &aggregatedTransferBatch{
			Key:            key,
			FirstAt:        now,
			TMDBID:         p.TMDBID,
			Title:          strings.TrimSpace(p.Title),
			Year:           strings.TrimSpace(p.Year),
			Category:       strings.TrimSpace(p.Category),
			MediaType:      p.MediaType,
			Season:         p.Season,
			VoteAverage:    p.VoteAverage,
			ResourceTerm:   strings.TrimSpace(p.ResourceTerm),
			Image:          strings.TrimSpace(p.Image),
			FirstRelPath:   p.MediaRelPath,
			DownloadHashes: make(map[string]struct{}),
			EpisodeSet:     make(map[int]struct{}),
		}
		a.batches[key] = b
	}
	if b.Title == "" && strings.TrimSpace(p.Title) != "" {
		b.Title = strings.TrimSpace(p.Title)
	}
	if b.Year == "" && strings.TrimSpace(p.Year) != "" {
		b.Year = strings.TrimSpace(p.Year)
	}
	if b.Category == "" && strings.TrimSpace(p.Category) != "" {
		b.Category = strings.TrimSpace(p.Category)
	}
	if b.ResourceTerm == "" && strings.TrimSpace(p.ResourceTerm) != "" {
		b.ResourceTerm = strings.TrimSpace(p.ResourceTerm)
	}
	if b.Image == "" && strings.TrimSpace(p.Image) != "" {
		b.Image = strings.TrimSpace(p.Image)
	}
	if b.VoteAverage <= 0 && p.VoteAverage > 0 {
		b.VoteAverage = p.VoteAverage
	}
	if b.FirstRelPath == "" && p.MediaRelPath != "" {
		b.FirstRelPath = p.MediaRelPath
	}
	if h := strings.ToLower(strings.TrimSpace(p.DownloadHash)); h != "" {
		b.DownloadHashes[h] = struct{}{}
	}
	for _, ep := range p.Episodes {
		if ep > 0 {
			b.EpisodeSet[ep] = struct{}{}
		}
	}
	b.FileCount++
	if sizeBytes > 0 {
		b.TotalSize += sizeBytes
	}
	if p.CloudUploaded {
		b.HasCloud = true
	} else {
		b.HasLocal = true
	}

	if b.timer != nil {
		b.timer.Stop()
		b.timer = nil
	}
	// 达到最长等待上限时先发一批阶段性汇总，防止超长百集慢速上传数小时零反馈
	if now.Sub(b.FirstAt) >= a.maxWait {
		delete(a.batches, key)
		flushNow = b
	} else {
		b.timer = time.AfterFunc(a.idleDebounce, func() {
			a.onTimer(key)
		})
	}
	a.mu.Unlock()

	if flushNow != nil {
		a.emitFn(context.Background(), flushNow)
	}
}

func (a *transferNotifyAggregator) onTimer(key string) {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return
	}
	b, ok := a.batches[key]
	if !ok {
		a.mu.Unlock()
		return
	}
	// 若同剧同季或同种子仍有活跃整理/115 上传任务尚未完成，且未到 maxWait 上限，继续等待聚合
	if a.pendingChecker != nil && time.Since(b.FirstAt) < a.maxWait {
		hasPending := false
		if len(b.DownloadHashes) > 0 {
			for h := range b.DownloadHashes {
				if a.pendingChecker(b.TMDBID, b.Title, b.Season, h) {
					hasPending = true
					break
				}
			}
		} else {
			hasPending = a.pendingChecker(b.TMDBID, b.Title, b.Season, "")
		}
		if hasPending {
			b.timer = time.AfterFunc(a.recheckWait, func() {
				a.onTimer(key)
			})
			a.mu.Unlock()
			return
		}
	}
	delete(a.batches, key)
	b.timer = nil
	a.mu.Unlock()

	a.emitFn(context.Background(), b)
}

// CloseAndFlush 在停机或解除绑定时立即发送全部已聚合但尚未到点的入库批次，确保零漏通知。
func (a *transferNotifyAggregator) CloseAndFlush() {
	if a == nil {
		return
	}
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return
	}
	a.closed = true
	pending := make([]*aggregatedTransferBatch, 0, len(a.batches))
	for k, b := range a.batches {
		if b.timer != nil {
			b.timer.Stop()
			b.timer = nil
		}
		pending = append(pending, b)
		delete(a.batches, k)
	}
	a.mu.Unlock()

	for _, b := range pending {
		a.emitFn(context.Background(), b)
	}
}

const (
	defaultTransferFailNotifyDebounce = 1500 * time.Millisecond
	defaultTransferFailNotifyMaxWait  = 30 * time.Second
)

// aggregatedTransferFailBatch 表示同一作品（剧集按季、电影按片名）在短防抖窗口内合并后的整理失败批次。
type aggregatedTransferFailBatch struct {
	Key          string
	FirstAt      time.Time
	TMDBID       int
	Title        string
	MediaType    domain.MediaType
	Season       int
	EpisodeSet   map[int]struct{}
	FileCount    int
	ReasonOrder  []string
	ReasonCounts map[string]int
	SampleFiles  []string
	seenFiles    map[string]struct{}
	timer        *time.Timer
}

func (b *aggregatedTransferFailBatch) sortedEpisodes() []int {
	if len(b.EpisodeSet) == 0 {
		return nil
	}
	out := make([]int, 0, len(b.EpisodeSet))
	for ep := range b.EpisodeSet {
		if ep > 0 {
			out = append(out, ep)
		}
	}
	sort.Ints(out)
	return out
}

// transferFailNotifyAggregator 将同作品的批量整理失败事件（如 115 风控冷却导致整季 13 集同时失败）
// 在短滑动窗口内聚合成 1 条清晰汇总卡片，彻底杜绝整理失败刷屏。
type transferFailNotifyAggregator struct {
	mu           sync.Mutex
	batches      map[string]*aggregatedTransferFailBatch
	closed       bool
	idleDebounce time.Duration
	maxWait      time.Duration
	emitFn       func(ctx context.Context, batch *aggregatedTransferFailBatch)
}

func newTransferFailNotifyAggregator(
	idleDebounce, maxWait time.Duration,
	emitFn func(ctx context.Context, batch *aggregatedTransferFailBatch),
) *transferFailNotifyAggregator {
	if idleDebounce <= 0 {
		idleDebounce = defaultTransferFailNotifyDebounce
	}
	if maxWait <= 0 {
		maxWait = defaultTransferFailNotifyMaxWait
	}
	return &transferFailNotifyAggregator{
		batches:      make(map[string]*aggregatedTransferFailBatch),
		idleDebounce: idleDebounce,
		maxWait:      maxWait,
		emitFn:       emitFn,
	}
}

func buildTransferFailNotifyGroupKey(p chain.TransferFailedEventPayload) string {
	title := strings.ToLower(strings.TrimSpace(p.Title))
	isTV := p.MediaType == domain.MediaTypeTV || p.Season > 0 || len(p.Episodes) > 0
	if isTV {
		if p.TMDBID > 0 {
			return fmt.Sprintf("fail:tv:tmdb:%d:s%d", p.TMDBID, p.Season)
		}
		if title != "" {
			return fmt.Sprintf("fail:tv:title:%s:s%d", title, p.Season)
		}
	} else {
		if p.TMDBID > 0 {
			return fmt.Sprintf("fail:movie:tmdb:%d", p.TMDBID)
		}
		if title != "" {
			return fmt.Sprintf("fail:movie:title:%s", title)
		}
	}
	if dir := strings.ToLower(strings.TrimSpace(filepath.Dir(strings.TrimSpace(p.SrcPath)))); dir != "" && dir != "." && dir != "/" {
		return "fail:dir:" + dir
	}
	return "fail:file:" + strings.ToLower(strings.TrimSpace(filepath.Base(strings.TrimSpace(p.SrcPath))))
}

func (a *transferFailNotifyAggregator) Add(p chain.TransferFailedEventPayload) {
	if a == nil || a.emitFn == nil {
		return
	}
	key := buildTransferFailNotifyGroupKey(p)
	now := time.Now()
	cleanReason := sanitizeNotificationReason(p.Reason)
	if cleanReason == "" {
		cleanReason = "执行整理时发生未知错误"
	}
	baseName := strings.TrimSpace(filepath.Base(strings.TrimSpace(p.SrcPath)))
	if baseName == "." || baseName == string(filepath.Separator) {
		baseName = ""
	}

	var flushNow *aggregatedTransferFailBatch

	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return
	}
	b, exists := a.batches[key]
	if !exists {
		b = &aggregatedTransferFailBatch{
			Key:          key,
			FirstAt:      now,
			TMDBID:       p.TMDBID,
			Title:        strings.TrimSpace(p.Title),
			MediaType:    p.MediaType,
			Season:       p.Season,
			EpisodeSet:   make(map[int]struct{}),
			ReasonCounts: make(map[string]int),
			seenFiles:    make(map[string]struct{}),
		}
		a.batches[key] = b
	}
	if b.Title == "" && strings.TrimSpace(p.Title) != "" {
		b.Title = strings.TrimSpace(p.Title)
	}
	if b.Season <= 0 && p.Season > 0 {
		b.Season = p.Season
	}
	for _, ep := range p.Episodes {
		if ep > 0 {
			b.EpisodeSet[ep] = struct{}{}
		}
	}
	b.FileCount++
	if _, seen := b.ReasonCounts[cleanReason]; !seen {
		b.ReasonOrder = append(b.ReasonOrder, cleanReason)
	}
	b.ReasonCounts[cleanReason]++
	if baseName != "" {
		if _, dup := b.seenFiles[baseName]; !dup {
			b.seenFiles[baseName] = struct{}{}
			if len(b.SampleFiles) < 3 {
				b.SampleFiles = append(b.SampleFiles, baseName)
			}
		}
	}

	if b.timer != nil {
		b.timer.Stop()
		b.timer = nil
	}
	if now.Sub(b.FirstAt) >= a.maxWait {
		delete(a.batches, key)
		flushNow = b
	} else {
		b.timer = time.AfterFunc(a.idleDebounce, func() {
			a.onTimer(key)
		})
	}
	a.mu.Unlock()

	if flushNow != nil {
		a.emitFn(context.Background(), flushNow)
	}
}

func (a *transferFailNotifyAggregator) onTimer(key string) {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return
	}
	b, ok := a.batches[key]
	if !ok {
		a.mu.Unlock()
		return
	}
	delete(a.batches, key)
	b.timer = nil
	a.mu.Unlock()

	a.emitFn(context.Background(), b)
}

// CloseAndFlush 在停机或解除绑定时立即发送所有待汇总的整理失败批次。
func (a *transferFailNotifyAggregator) CloseAndFlush() {
	if a == nil {
		return
	}
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return
	}
	a.closed = true
	pending := make([]*aggregatedTransferFailBatch, 0, len(a.batches))
	for k, b := range a.batches {
		if b.timer != nil {
			b.timer.Stop()
			b.timer = nil
		}
		pending = append(pending, b)
		delete(a.batches, k)
	}
	a.mu.Unlock()

	for _, b := range pending {
		a.emitFn(context.Background(), b)
	}
}

// buildTransferFailedNotification 渲染聚合后的整理失败通知（含纯文本与直接外显不折叠的 Telegram Rich HTML 卡片）。
func buildTransferFailedNotification(batch *aggregatedTransferFailBatch, now time.Time) domain.NotificationMessage {
	if batch == nil {
		return domain.NotificationMessage{}
	}
	name := strings.TrimSpace(batch.Title)
	if name == "" && len(batch.SampleFiles) > 0 {
		name = batch.SampleFiles[0]
	}
	if name == "" {
		name = "未知媒体文件"
	}
	eps := batch.sortedEpisodes()
	seCompact := formatCompactSeasonEpisode(batch.Season, eps)
	seLabel := formatSeasonEpisodesText(batch.Season, eps)

	var title string
	switch {
	case batch.FileCount > 1 && seCompact != "":
		title = fmt.Sprintf("⚠️ 整理失败：%s %s（共 %d 个文件）", name, seCompact, batch.FileCount)
	case batch.FileCount > 1:
		title = fmt.Sprintf("⚠️ 整理失败：%s（共 %d 个文件）", name, batch.FileCount)
	case seCompact != "":
		title = fmt.Sprintf("⚠️ 整理失败：%s %s", name, seCompact)
	default:
		title = fmt.Sprintf("⚠️ 整理失败：%s", name)
	}

	// 整理汇总失败原因（直接外显，不折叠）
	reasonLines := make([]string, 0, len(batch.ReasonOrder))
	reasonHTMLParts := make([]string, 0, len(batch.ReasonOrder))
	for _, r := range batch.ReasonOrder {
		cnt := batch.ReasonCounts[r]
		if len(batch.ReasonOrder) == 1 {
			reasonLines = append(reasonLines, r)
			reasonHTMLParts = append(reasonHTMLParts, notify.EscapeRichHTML(r))
		} else {
			line := fmt.Sprintf("• %s（%d 个）", r, cnt)
			reasonLines = append(reasonLines, line)
			reasonHTMLParts = append(reasonHTMLParts, "• "+notify.EscapeRichHTML(r)+fmt.Sprintf("（<b>%d</b> 个）", cnt))
		}
	}
	if len(reasonLines) == 0 {
		reasonLines = append(reasonLines, "执行整理时发生未知错误")
		reasonHTMLParts = append(reasonHTMLParts, "执行整理时发生未知错误")
	}

	ts := now.Format("2006-01-02 15:04:05")

	// 纯文本回退（适配所有非 Rich 渠道与经典 HTML 降级）
	var textLines []string
	if seLabel != "" {
		textLines = append(textLines, "季集："+seLabel)
	}
	if batch.FileCount > 1 {
		textLines = append(textLines, fmt.Sprintf("失败数：%d 个文件", batch.FileCount))
	}
	textLines = append(textLines, "原因："+strings.Join(reasonLines, "\n"))
	if len(batch.SampleFiles) > 0 && !(batch.FileCount == 1 && batch.SampleFiles[0] == name) {
		sampleText := strings.Join(batch.SampleFiles, "、")
		if batch.FileCount > len(batch.SampleFiles) {
			sampleText += fmt.Sprintf(" 等共 %d 个文件", batch.FileCount)
		}
		textLines = append(textLines, "文件："+sampleText)
	}
	textLines = append(textLines, "时间："+ts)

	// Telegram Rich HTML 显式卡片：严格遵守无 <h1>-<h6>、无 <blockquote>、无 <details> 折叠
	var htmlBlocks []string
	htmlBlocks = append(htmlBlocks, "<p><b>"+notify.EscapeRichHTML(title)+"</b></p>")

	var tableRows []string
	if seLabel != "" {
		tableRows = append(tableRows, "<tr><td>季集</td><td><code>"+notify.EscapeRichHTML(seLabel)+"</code></td></tr>")
	}
	if batch.FileCount > 1 {
		tableRows = append(tableRows, fmt.Sprintf("<tr><td>失败数</td><td><b>%d 个文件</b></td></tr>", batch.FileCount))
	}
	if len(tableRows) > 0 {
		htmlBlocks = append(htmlBlocks, "<table striped compact>"+strings.Join(tableRows, "")+"</table>")
	}
	htmlBlocks = append(htmlBlocks, "<hr/>")
	htmlBlocks = append(htmlBlocks, "<p><b>失败原因</b><br>"+strings.Join(reasonHTMLParts, "<br>")+"</p>")

	if len(batch.SampleFiles) > 0 && !(batch.FileCount == 1 && batch.SampleFiles[0] == name) {
		fileParts := make([]string, 0, len(batch.SampleFiles)+1)
		for _, fn := range batch.SampleFiles {
			fileParts = append(fileParts, "<code>"+notify.EscapeRichHTML(fn)+"</code>")
		}
		if batch.FileCount > len(batch.SampleFiles) {
			fileParts = append(fileParts, fmt.Sprintf("…等共 %d 个文件", batch.FileCount))
		}
		htmlBlocks = append(htmlBlocks, "<p><b>涉及文件</b><br>"+strings.Join(fileParts, "<br>")+"</p>")
	}
	htmlBlocks = append(htmlBlocks, "<footer>时间："+notify.EscapeRichHTML(ts)+"</footer>")

	return domain.NotificationMessage{
		MType:    "整理入库",
		Title:    title,
		Text:     strings.Join(textLines, "\n"),
		RichHTML: strings.Join(htmlBlocks, "\n"),
	}
}
