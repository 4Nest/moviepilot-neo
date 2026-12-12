package main

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/chain"
	"github.com/4Nest/moviepilot-neo-go/internal/domain"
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
