package logging

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

// Config 控制 NeoLog v2 日志目录、轮转配额、突发折叠与级别设置。
type Config struct {
	LogDir          string        // 日志根目录，活跃 JSONL 落盘于 <LogDir>/scopes/<scope>.jsonl
	DefaultLevel    string        // 默认最低输出级别（INFO / DEBUG / WARN / ERROR）
	RingCapacity    int           // 单板块内存环形缓冲容量（默认 2000）
	RotateMaxBytes  int64         // 单活跃文件轮转阈值（默认 10MB）
	MaxTotalBytes   int64         // 总归档磁盘配额（默认 200MB）
	BurstWindow     time.Duration // 突发重复折叠时间窗（默认 5s）
	BurstThreshold  int           // 窗口内达到该条数后启动折叠（默认 10）
	EchoStderr      bool          // 是否同步输出精简行至 stderr
	DefaultDebugTTL time.Duration // 动态切 DEBUG 的默认自动回落时长（默认 30 分钟）
}

// ScopeLevelOverride 描述单板块临时调级结果。
type ScopeLevelOverride struct {
	Scope         string     `json:"scope"`
	Level         string     `json:"level"`
	DefaultLevel  string     `json:"default_level"`
	OverrideUntil *time.Time `json:"override_until,omitempty"`
}

var scopeLabels = map[string]string{
	domain.ScopeAll:          "全局摘要",
	domain.ScopeSubscribe:    "订阅调度",
	domain.ScopeSearch:       "聚合搜索",
	domain.ScopeDownload:     "下载器",
	domain.ScopeTransfer:     "整理入库",
	domain.ScopeCloud115:     "115 与云盘",
	domain.ScopeMediaProxy:   "Neo-Warp 反代",
	domain.ScopeMetadata:     "元数据刮削",
	domain.ScopeMediaServer:  "媒体服务器",
	domain.ScopeWorkflow:     "工作流",
	domain.ScopeNotification: "消息通知",
	domain.ScopePlugin:       "插件宿主",
	domain.ScopeSystem:       "系统核心",
}

// ParseSlogLevel 将级别字符串解析为标准 slog.Level。
func ParseSlogLevel(raw string) (slog.Level, error) {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "DEBUG":
		return slog.LevelDebug, nil
	case "INFO", "":
		return slog.LevelInfo, nil
	case "WARN", "WARNING":
		return slog.LevelWarn, nil
	case "ERROR", "CRITICAL", "FATAL":
		return slog.LevelError, nil
	default:
		return slog.LevelInfo, fmt.Errorf("不支持的日志级别: %q", raw)
	}
}

func levelToString(l slog.Level) string {
	switch {
	case l <= slog.LevelDebug:
		return "DEBUG"
	case l < slog.LevelWarn:
		return "INFO"
	case l < slog.LevelError:
		return "WARN"
	default:
		return "ERROR"
	}
}

// NormalizeScope 校验并规范化日志板块名（支持 13 核心板块及 plugin:<id> 动态板块）。
func NormalizeScope(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return domain.ScopeAll, nil
	}
	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "scope:") {
		s = strings.TrimSpace(s[len("scope:"):])
		lower = strings.ToLower(s)
	}
	if _, ok := scopeLabels[lower]; ok {
		return lower, nil
	}
	if strings.HasPrefix(lower, "plugin:") {
		pluginID := strings.TrimSpace(s[len("plugin:"):])
		if pluginID == "" || strings.Contains(pluginID, "..") || strings.ContainsAny(pluginID, `/\ `) {
			return "", fmt.Errorf("非法的插件日志板块: %q", raw)
		}
		return "plugin:" + pluginID, nil
	}
	return "", fmt.Errorf("未知日志板块: %q", raw)
}

const (
	writerBufSize      = 32 * 1024              // 活跃文件批量写缓冲区大小（32KB）
	flushInterval      = 200 * time.Millisecond // 单一后台定时器刷盘周期
	reverseChunkSize   = 64 * 1024              // 逆向分块尾读默认分块大小（64KB）
	seedTailChunkSize  = 8 * 1024               // 启动恢复 Seq 尾读分块大小（8KB）
	traceIndexCapacity = 8192                   // 轻量 Trace 环形索引容量（约 ~1.5MB）
	rotatingFileSuffix = ".rotating.jsonl"
	archiveTmpSuffix   = ".jsonl.zst.tmp"
)

type logFileKind int

const (
	logFileUnknown logFileKind = iota
	logFileActive
	logFileRotating
	logFileArchive
	logFileArchiveTmp
)

func safeScopeFileStem(scope string) string {
	return strings.ReplaceAll(scope, ":", "_")
}

func scopeFromFileStem(stem string) string {
	if strings.HasPrefix(stem, "plugin_") {
		return "plugin:" + strings.TrimPrefix(stem, "plugin_")
	}
	return stem
}

func isArchiveTimestampPrefix(s string) bool {
	// 匹配 YYYYMMDD_HHMMSS
	if len(s) < 15 || s[8] != '_' {
		return false
	}
	for i := 0; i < 8; i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	for i := 9; i < 15; i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func stripArchiveTimestamp(base string) (stem string, orderKey string) {
	for i := 0; i < len(base); i++ {
		if base[i] == '.' && isArchiveTimestampPrefix(base[i+1:]) {
			return base[:i], base[i+1:]
		}
	}
	if dot := strings.LastIndexByte(base, '.'); dot > 0 {
		return base[:dot], base[dot+1:]
	}
	return base, ""
}

// parseScopeFileName 从磁盘文件名解析所属 scope、文件类型与归档排序键（精确支持含点号的 plugin:<id>）。
func parseScopeFileName(name string) (scope string, kind logFileKind, orderKey string, ok bool) {
	var base string
	switch {
	case strings.HasSuffix(name, archiveTmpSuffix):
		kind = logFileArchiveTmp
		base = strings.TrimSuffix(name, archiveTmpSuffix)
	case strings.HasSuffix(name, ".jsonl.zst"):
		kind = logFileArchive
		base = strings.TrimSuffix(name, ".jsonl.zst")
	case strings.HasSuffix(name, rotatingFileSuffix):
		kind = logFileRotating
		base = strings.TrimSuffix(name, rotatingFileSuffix)
	case strings.HasSuffix(name, ".jsonl"):
		kind = logFileActive
		base = strings.TrimSuffix(name, ".jsonl")
	default:
		return "", logFileUnknown, "", false
	}

	if base == "" {
		return "", logFileUnknown, "", false
	}
	stem := base
	if kind != logFileActive {
		stem, orderKey = stripArchiveTimestamp(base)
	}
	if stem == "" {
		return "", logFileUnknown, "", false
	}
	return scopeFromFileStem(stem), kind, orderKey, true
}

type levelEvent struct {
	tsMs int64
	seq  int64
}

type scopeRing struct {
	mu      sync.RWMutex
	cap     int
	items   []domain.LogRecord
	head    int
	size    int
	warnEv  []levelEvent // 1 小时滑动窗口内 WARN 事件(tsMs, seq)
	errorEv []levelEvent // 1 小时滑动窗口内 ERROR 事件(tsMs, seq)
}

func newScopeRing(capacity int) *scopeRing {
	return &scopeRing{
		cap:   capacity,
		items: make([]domain.LogRecord, capacity),
	}
}

func (r *scopeRing) push(rec domain.LogRecord) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.size == r.cap {
		r.items[r.head] = rec
		r.head = (r.head + 1) % r.cap
	} else {
		r.items[(r.head+r.size)%r.cap] = rec
		r.size++
	}
	cutoff := rec.TimestampMs - int64(time.Hour/time.Millisecond)
	ev := levelEvent{tsMs: rec.TimestampMs, seq: rec.Seq}
	switch rec.Level {
	case "WARN":
		r.warnEv = appendPruned(r.warnEv, ev, cutoff)
	case "ERROR":
		r.errorEv = appendPruned(r.errorEv, ev, cutoff)
	}
}

func appendPruned(evs []levelEvent, ev levelEvent, cutoff int64) []levelEvent {
	evs = append(evs, ev)
	i := 0
	for i < len(evs) && evs[i].tsMs < cutoff {
		i++
	}
	if i > 0 {
		evs = append(evs[:0], evs[i:]...)
	}
	return evs
}

func (r *scopeRing) counts1h(nowMs, ackSeq, ackMs int64) (warnCnt, errCnt, total int) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	cutoff := nowMs - int64(time.Hour/time.Millisecond)
	unacked := func(ev levelEvent) bool {
		if ev.tsMs < cutoff {
			return false
		}
		if ackSeq > 0 {
			return ev.seq > ackSeq
		}
		if ackMs > 0 {
			return ev.tsMs > ackMs
		}
		return true
	}
	for _, ev := range r.warnEv {
		if unacked(ev) {
			warnCnt++
		}
	}
	for _, ev := range r.errorEv {
		if unacked(ev) {
			errCnt++
		}
	}
	return warnCnt, errCnt, r.size
}

func (r *scopeRing) snapshotDesc() []domain.LogRecord {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]domain.LogRecord, 0, r.size)
	for i := r.size - 1; i >= 0; i-- {
		pos := (r.head + i) % r.cap
		out = append(out, r.items[pos])
	}
	return out
}

func (r *scopeRing) clearAndCollectSeqs() []int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.size == 0 && len(r.warnEv) == 0 && len(r.errorEv) == 0 {
		return nil
	}
	seqs := make([]int64, 0, r.size)
	for i := 0; i < r.size; i++ {
		pos := (r.head + i) % r.cap
		seqs = append(seqs, r.items[pos].Seq)
		r.items[pos] = domain.LogRecord{}
	}
	r.head = 0
	r.size = 0
	r.warnEv = nil
	r.errorEv = nil
	return seqs
}

type scopeFileWriter struct {
	mu            sync.Mutex
	path          string
	file          *os.File
	buf           *bufio.Writer
	written       int64
	activeCounter *atomic.Int64
	minSeq        int64
	maxSeq        int64
	minTsMs       int64
	maxTsMs       int64
	dirtyHistory  bool
}

type archiveFileMeta struct {
	path     string
	scope    string
	kind     logFileKind
	orderKey string
	size     int64
	modTime  time.Time
	minSeq   int64
	maxSeq   int64
	minTsMs  int64
	maxTsMs  int64
	hasMeta  bool
}

type traceIndexSlot struct {
	traceID string
	scope   string
	seq     int64
	tsMs    int64
}

// traceScopeIndex 维护最近 N 条带 trace_id 日志的环形索引（O(1) 写入/淘汰，内存受控于 ~1.5MB）。
type traceScopeIndex struct {
	mu      sync.RWMutex
	cap     int
	slots   []traceIndexSlot
	head    int
	count   int
	evicted bool
	byTrace map[string]map[string]int
}

func newTraceScopeIndex(capacity int) *traceScopeIndex {
	if capacity <= 0 {
		capacity = traceIndexCapacity
	}
	return &traceScopeIndex{
		cap:     capacity,
		slots:   make([]traceIndexSlot, capacity),
		byTrace: make(map[string]map[string]int, 512),
	}
}

func (idx *traceScopeIndex) add(traceID, scope string, seq, tsMs int64) {
	if idx == nil || traceID == "" || scope == "" {
		return
	}
	idx.mu.Lock()
	defer idx.mu.Unlock()

	if idx.count == idx.cap {
		idx.evicted = true
		old := idx.slots[idx.head]
		if old.traceID != "" {
			idx.decRefLocked(old.traceID, old.scope)
		}
	} else {
		idx.count++
	}

	idx.slots[idx.head] = traceIndexSlot{
		traceID: traceID,
		scope:   scope,
		seq:     seq,
		tsMs:    tsMs,
	}
	idx.head = (idx.head + 1) % idx.cap

	scopes := idx.byTrace[traceID]
	if scopes == nil {
		scopes = make(map[string]int, 2)
		idx.byTrace[traceID] = scopes
	}
	scopes[scope]++
}

func (idx *traceScopeIndex) decRefLocked(traceID, scope string) {
	scopes := idx.byTrace[traceID]
	if scopes == nil {
		return
	}
	cnt := scopes[scope]
	if cnt <= 1 {
		delete(scopes, scope)
	} else {
		scopes[scope] = cnt - 1
	}
	if len(scopes) == 0 {
		delete(idx.byTrace, traceID)
	}
}

func (idx *traceScopeIndex) lookup(traceID string) (scopeCounts map[string]int, oldestSeq int64, evicted bool) {
	if idx == nil || traceID == "" {
		return nil, 0, true
	}
	idx.mu.RLock()
	defer idx.mu.RUnlock()

	evicted = idx.evicted
	if idx.count > 0 {
		start := 0
		if idx.count == idx.cap {
			start = idx.head
		}
		for i := 0; i < idx.count; i++ {
			slot := idx.slots[(start+i)%idx.cap]
			if slot.traceID != "" && slot.seq > 0 {
				oldestSeq = slot.seq
				break
			}
		}
	}

	src := idx.byTrace[traceID]
	if len(src) == 0 {
		return nil, oldestSeq, evicted
	}
	scopeCounts = make(map[string]int, len(src))
	for sc, cnt := range src {
		scopeCounts[sc] = cnt
	}
	return scopeCounts, oldestSeq, evicted
}

func (idx *traceScopeIndex) clearScope(scope string) {
	if idx == nil {
		return
	}
	idx.mu.Lock()
	defer idx.mu.Unlock()

	if scope == domain.ScopeAll {
		clear(idx.slots)
		idx.head = 0
		idx.count = 0
		idx.evicted = false
		clear(idx.byTrace)
		return
	}
	for i := range idx.slots {
		s := &idx.slots[i]
		if s.traceID != "" && s.scope == scope {
			idx.decRefLocked(s.traceID, s.scope)
			*s = traceIndexSlot{}
		}
	}
}

var zstdEncoderPool = sync.Pool{
	New: func() any {
		enc, err := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedDefault))
		if err != nil {
			return nil
		}
		return enc
	},
}

type levelOverride struct {
	level slog.Level
	until time.Time // 零值表示永久覆盖（无 TTL）
}

type burstKey struct {
	scope       string
	level       string
	templateKey string
}

type burstBucket struct {
	windowStart time.Time
	count       int
	suppressed  int
	lastRec     domain.LogRecord
}

type logSubscriber struct {
	id     uint64
	scope  string
	filter func(domain.LogRecord) bool
	ch     chan domain.LogRecord
}

// Manager 是 NeoLog v2 核心日志管理器。
type Manager struct {
	cfg            Config
	scopesDir      string
	defaultLevel   slog.Level
	rotateMaxBytes atomic.Int64
	nextSeq        atomic.Int64
	nextSubID      atomic.Uint64
	nextRotSeq     atomic.Uint64
	closed         atomic.Bool
	hadPreExisting bool

	ringsMu sync.RWMutex
	rings   map[string]*scopeRing

	filesMu sync.Mutex
	files   map[string]*scopeFileWriter

	diskMu          sync.RWMutex
	activeCounters  map[string]*atomic.Int64
	archiveCounters map[string]*atomic.Int64
	archives        map[string]*archiveFileMeta

	traceIdx *traceScopeIndex

	levelMu        sync.RWMutex
	levelOverrides map[string]levelOverride

	ackMu         sync.RWMutex
	globalAckSeq  int64
	globalAckMs   int64
	ackSeqByScope map[string]int64
	ackMsByScope  map[string]int64

	burstMu sync.Mutex
	bursts  map[burstKey]*burstBucket

	subMu sync.RWMutex
	subs  map[uint64]*logSubscriber

	stopCh   chan struct{}
	wg       sync.WaitGroup
	rotateWg sync.WaitGroup

	// testMetrics 仅用于同包单元/性能验证观测早停、逆向尾读与索引跳扫次数。
	testMetrics struct {
		zstDecodeCount atomic.Int64
		diskReadCount  atomic.Int64
	}
}

// NewManager 初始化 NeoLog v2 管理器并启动突发折叠冲刷及批量落盘定时任务。
func NewManager(cfg Config) (*Manager, error) {
	if cfg.RingCapacity < 100 {
		cfg.RingCapacity = 2000
	}
	if cfg.RotateMaxBytes <= 0 {
		cfg.RotateMaxBytes = 10 * 1024 * 1024 // 10MB
	}
	if cfg.MaxTotalBytes <= 0 {
		cfg.MaxTotalBytes = 200 * 1024 * 1024 // 200MB
	}
	if cfg.BurstWindow <= 0 {
		cfg.BurstWindow = 5 * time.Second
	}
	if cfg.BurstThreshold <= 0 {
		cfg.BurstThreshold = 10
	}
	if cfg.DefaultDebugTTL <= 0 {
		cfg.DefaultDebugTTL = 30 * time.Minute
	}
	defLvl, err := ParseSlogLevel(cfg.DefaultLevel)
	if err != nil {
		defLvl = slog.LevelInfo
	}

	scopesDir := ""
	if strings.TrimSpace(cfg.LogDir) != "" {
		scopesDir = filepath.Join(cfg.LogDir, "scopes")
		if err := os.MkdirAll(scopesDir, 0o755); err != nil {
			return nil, fmt.Errorf("创建日志目录失败: %w", err)
		}
	}

	m := &Manager{
		cfg:             cfg,
		scopesDir:       scopesDir,
		defaultLevel:    defLvl,
		rings:           make(map[string]*scopeRing, 16),
		files:           make(map[string]*scopeFileWriter, 16),
		activeCounters:  make(map[string]*atomic.Int64, 16),
		archiveCounters: make(map[string]*atomic.Int64, 16),
		archives:        make(map[string]*archiveFileMeta, 32),
		traceIdx:        newTraceScopeIndex(traceIndexCapacity),
		levelOverrides:  make(map[string]levelOverride),
		ackSeqByScope:   make(map[string]int64),
		ackMsByScope:    make(map[string]int64),
		bursts:          make(map[burstKey]*burstBucket),
		subs:            make(map[uint64]*logSubscriber),
		stopCh:          make(chan struct{}),
	}
	m.rotateMaxBytes.Store(cfg.RotateMaxBytes)

	m.loadAckState()
	m.initDiskAndSeedSeq()

	for _, sc := range domain.CoreLogScopes() {
		m.rings[sc] = newScopeRing(cfg.RingCapacity)
	}

	// 启动后台周期性冲刷突发折叠桶（保证窗口结束及时落盘被折叠的计数）
	m.wg.Add(1)
	go m.burstFlushLoop()

	// 启动单一后台批量刷盘定时器（200ms 周期，消除每条日志 syscall 抖动）
	if m.scopesDir != "" {
		m.wg.Add(1)
		go m.flushLoop()
	}

	return m, nil
}

func (m *Manager) flushLoop() {
	defer m.wg.Done()
	ticker := time.NewTicker(flushInterval)
	defer ticker.Stop()
	for {
		select {
		case <-m.stopCh:
			return
		case <-ticker.C:
			_ = m.Flush()
		}
	}
}

// Flush 强制将全部活跃板块写入缓冲区中尚未落盘的数据同步刷入操作系统文件。
func (m *Manager) Flush() error {
	if m == nil || m.scopesDir == "" {
		return nil
	}
	m.filesMu.Lock()
	writers := make([]*scopeFileWriter, 0, len(m.files))
	for _, w := range m.files {
		writers = append(writers, w)
	}
	m.filesMu.Unlock()

	var errs []error
	for _, w := range writers {
		w.mu.Lock()
		if w.file != nil && w.buf != nil && w.buf.Buffered() > 0 {
			if err := w.buf.Flush(); err != nil {
				errs = append(errs, err)
			}
		}
		w.mu.Unlock()
	}
	return errors.Join(errs...)
}

func (m *Manager) burstFlushLoop() {
	defer m.wg.Done()
	interval := m.cfg.BurstWindow / 2
	if interval < 100*time.Millisecond {
		interval = 100 * time.Millisecond
	}
	if interval > 2*time.Second {
		interval = 2 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-m.stopCh:
			return
		case <-ticker.C:
			m.flushExpiredBursts(false)
		}
	}
}

// Close 执行停机优雅排空：冲刷全部折叠日志、刷盘关闭文件句柄并等待异步压缩完成，受 ctx 超时控制。
func (m *Manager) Close(ctx context.Context) error {
	if m == nil || !m.closed.CompareAndSwap(false, true) {
		return nil
	}
	close(m.stopCh)

	done := make(chan struct{})
	go func() {
		m.wg.Wait()
		m.flushExpiredBursts(true)
		close(done)
	}()

	select {
	case <-done:
	case <-ctx.Done():
	}

	m.filesMu.Lock()
	var errs []error
	for k, w := range m.files {
		w.mu.Lock()
		if w.buf != nil {
			if err := w.buf.Flush(); err != nil {
				errs = append(errs, err)
			}
			w.buf = nil
		}
		if w.file != nil {
			if err := w.file.Close(); err != nil {
				errs = append(errs, err)
			}
			w.file = nil
		}
		w.mu.Unlock()
		delete(m.files, k)
	}
	m.filesMu.Unlock()

	rotDone := make(chan struct{})
	go func() {
		m.rotateWg.Wait()
		close(rotDone)
	}()
	select {
	case <-rotDone:
	case <-ctx.Done():
		if err := ctx.Err(); err != nil {
			errs = append(errs, err)
		}
	}

	m.subMu.Lock()
	for id, sub := range m.subs {
		close(sub.ch)
		delete(m.subs, id)
	}
	m.subMu.Unlock()

	return errors.Join(errs...)
}

// SetScopeLevel 免重启动态调整单板块日志级别；若调为 DEBUG 且 ttl == 0，默认 30 分钟后自动回落。
func (m *Manager) SetScopeLevel(scope string, levelStr string, ttl time.Duration) (ScopeLevelOverride, error) {
	normScope, err := NormalizeScope(scope)
	if err != nil {
		return ScopeLevelOverride{}, err
	}
	lvl, err := ParseSlogLevel(levelStr)
	if err != nil {
		return ScopeLevelOverride{}, err
	}

	m.levelMu.Lock()
	defer m.levelMu.Unlock()

	// 若调回默认级别且未指定 TTL，直接移除覆盖
	if lvl == m.defaultLevel && ttl <= 0 {
		delete(m.levelOverrides, normScope)
		return ScopeLevelOverride{
			Scope:        normScope,
			Level:        levelToString(m.defaultLevel),
			DefaultLevel: levelToString(m.defaultLevel),
		}, nil
	}

	if ttl == 0 && lvl <= slog.LevelDebug {
		ttl = m.cfg.DefaultDebugTTL
	}
	var until time.Time
	var untilPtr *time.Time
	if ttl > 0 {
		until = time.Now().UTC().Add(ttl)
		u := until
		untilPtr = &u
	}
	m.levelOverrides[normScope] = levelOverride{
		level: lvl,
		until: until,
	}
	return ScopeLevelOverride{
		Scope:         normScope,
		Level:         levelToString(lvl),
		DefaultLevel:  levelToString(m.defaultLevel),
		OverrideUntil: untilPtr,
	}, nil
}

// EffectiveLevel 查询板块当前生效级别（到期自动回落至默认级别）。
func (m *Manager) EffectiveLevel(scope string) (slog.Level, *time.Time) {
	m.levelMu.RLock()
	ov, ok := m.levelOverrides[scope]
	m.levelMu.RUnlock()
	if !ok {
		return m.defaultLevel, nil
	}
	if !ov.until.IsZero() && time.Now().UTC().After(ov.until) {
		m.levelMu.Lock()
		// 双重检查并清理过期覆写
		if cur, still := m.levelOverrides[scope]; still && !cur.until.IsZero() && time.Now().UTC().After(cur.until) {
			delete(m.levelOverrides, scope)
			m.levelMu.Unlock()
			return m.defaultLevel, nil
		}
		m.levelMu.Unlock()
	}
	var untilPtr *time.Time
	if !ov.until.IsZero() {
		u := ov.until
		untilPtr = &u
	}
	return ov.level, untilPtr
}

// Logger 返回绑定到指定板块的标准 Go *slog.Logger。
func (m *Manager) Logger(scope string) *slog.Logger {
	norm, err := NormalizeScope(scope)
	if err != nil {
		norm = domain.ScopeSystem
	}
	return slog.New(m.NewSlogHandler(norm))
}

// EmitDirect 直接写入一条结构化日志（供子进程 stdout/stderr 管道或测试调用）。
func (m *Manager) EmitDirect(ctx context.Context, scope string, level slog.Level, msg string, fields map[string]any) {
	norm, err := NormalizeScope(scope)
	if err != nil {
		norm = domain.ScopeSystem
	}
	effLvl, _ := m.EffectiveLevel(norm)
	if level < effLvl {
		return
	}
	m.ingestRecord(ctx, norm, level, msg, fields)
}

func (m *Manager) ingestRecord(ctx context.Context, scope string, level slog.Level, rawMsg string, rawFields map[string]any) {
	if m == nil || m.closed.Load() {
		return
	}
	now := time.Now().UTC()
	lvlStr := levelToString(level)

	// 从 context 自动提取 trace_id 与 span_ms，同时兼容 fields 中传入 span_ms / elapsed_ms
	traceID := TraceIDFromContext(ctx)
	spanMs := SpanMsFromContext(ctx)
	if rawFields != nil {
		if v, ok := rawFields["trace_id"].(string); ok && v != "" {
			traceID = v
		}
		if v, ok := extractPositiveInt64(rawFields["span_ms"]); ok {
			spanMs = v
		} else if spanMs == 0 {
			if v, ok := extractPositiveInt64(rawFields["elapsed_ms"]); ok {
				spanMs = v
			}
		}
	}

	// 强制深度脱敏出口
	msg := RedactString(rawMsg)
	fields := RedactFields(rawFields)

	rec := domain.LogRecord{
		TimestampMs: now.UnixMilli(),
		Timestamp:   now.Format(time.RFC3339Nano),
		Level:       lvlStr,
		Scope:       scope,
		Message:     msg,
		TraceID:     traceID,
		SpanMs:      spanMs,
		Fields:      fields,
	}

	// Burst Guard 5s 窗口突发重复折叠检查
	templateKey := msg
	if fields != nil {
		if tk, ok := fields["template_key"].(string); ok && tk != "" {
			templateKey = tk
		}
	}
	if !m.checkBurstGuard(scope, lvlStr, templateKey, now, rec) {
		return
	}

	m.dispatchRecord(rec)
}

// checkBurstGuard 判断该事件是否放行。同 (scope, level, template_key) 在 5s 窗内超过 10 条自动折叠。
func (m *Manager) checkBurstGuard(scope, lvlStr, templateKey string, now time.Time, rec domain.LogRecord) bool {
	key := burstKey{scope: scope, level: lvlStr, templateKey: templateKey}

	var flushed *domain.LogRecord
	allow := true

	m.burstMu.Lock()
	b, ok := m.bursts[key]
	if !ok {
		m.bursts[key] = &burstBucket{
			windowStart: now,
			count:       1,
			lastRec:     rec,
		}
	} else if now.Sub(b.windowStart) >= m.cfg.BurstWindow {
		// 旧窗口到期：若有被抑制计数则冲刷一条折叠汇总
		if b.suppressed > 0 {
			summary := b.lastRec
			summary.SuppressedCount = b.suppressed
			summary.TimestampMs = now.UnixMilli()
			summary.Timestamp = now.Format(time.RFC3339Nano)
			flushed = &summary
		}
		b.windowStart = now
		b.count = 1
		b.suppressed = 0
		b.lastRec = rec
	} else {
		b.count++
		b.lastRec = rec
		if b.count > m.cfg.BurstThreshold {
			b.suppressed++
			allow = false
		}
	}
	m.burstMu.Unlock()

	if flushed != nil {
		m.dispatchRecord(*flushed)
	}
	return allow
}

func (m *Manager) flushExpiredBursts(forceAll bool) {
	now := time.Now().UTC()
	var toEmit []domain.LogRecord

	m.burstMu.Lock()
	for k, b := range m.bursts {
		if !forceAll && now.Sub(b.windowStart) < m.cfg.BurstWindow {
			continue
		}
		if b.suppressed > 0 {
			summary := b.lastRec
			summary.SuppressedCount = b.suppressed
			summary.TimestampMs = now.UnixMilli()
			summary.Timestamp = now.Format(time.RFC3339Nano)
			toEmit = append(toEmit, summary)
		}
		delete(m.bursts, k)
	}
	m.burstMu.Unlock()

	for _, rec := range toEmit {
		m.dispatchRecord(rec)
	}
}

func (m *Manager) dispatchRecord(rec domain.LogRecord) {
	rec.Seq = m.nextSeq.Add(1)

	// 写入轻量 Trace 环形索引（仅记录原始归属板块，查询时避开庞大的 all 镜像文件）
	if rec.TraceID != "" {
		m.traceIdx.add(rec.TraceID, rec.Scope, rec.Seq, rec.TimestampMs)
	}

	// 决定目标落盘与内存缓冲板块（含高频降噪与异常镜像规则）
	targets := m.targetScopesFor(rec)
	for _, target := range targets {
		ring := m.getOrCreateRing(target)
		ring.push(rec)
		m.writeScopeLine(target, rec)
	}

	if m.cfg.EchoStderr {
		_, _ = fmt.Fprintf(os.Stderr, "%s | %-5s | %-11s | %s\n",
			time.UnixMilli(rec.TimestampMs).Local().Format("2006-01-02 15:04:05"),
			rec.Level, rec.Scope, rec.Message,
		)
	}

	// 广播给事件驱动 SSE 订阅者
	m.broadcast(targets, rec)
}

// targetScopesFor 实现计划 10.1 的精准隔离与高频降噪镜像规则：
// - 本板块必写入
// - plugin:<id> 同时汇总进 plugin 板块
// - DEBUG 级别日志仅留本板块（不镜像进 all，防排查或空转巡检刷屏全局摘要）
// - metadata 与 mediaproxy 仅将 WARN/ERROR 镜像进 all，彻底防刷屏
// - 其他板块 INFO/WARN/ERROR 默认镜像进 all
// - 非插件全局 ERROR 镜像进 system
func (m *Manager) targetScopesFor(rec domain.LogRecord) []string {
	seen := make(map[string]bool, 4)
	var out []string
	add := func(s string) {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}

	isDebug := rec.Level == "DEBUG"
	isWarnOrErr := rec.Level == "WARN" || rec.Level == "ERROR"
	isPluginScope := rec.Scope == domain.ScopePlugin || strings.HasPrefix(rec.Scope, "plugin:")

	add(rec.Scope)
	if strings.HasPrefix(rec.Scope, "plugin:") {
		add(domain.ScopePlugin)
	}

	switch rec.Scope {
	case domain.ScopeAll:
		// 已添加
	case domain.ScopeMetadata, domain.ScopeMediaProxy:
		// 高频降噪：仅 WARN/ERROR 镜像进 all
		if isWarnOrErr {
			add(domain.ScopeAll)
		}
	default:
		if isDebug {
			// DEBUG 仅留本板块，绝不污染全局摘要 all
		} else if isPluginScope {
			if isWarnOrErr {
				add(domain.ScopeAll)
			}
		} else {
			add(domain.ScopeAll)
		}
	}

	if rec.Level == "ERROR" && !isPluginScope && rec.Scope != domain.ScopeSystem {
		add(domain.ScopeSystem)
	}
	return out
}

func extractPositiveInt64(v any) (int64, bool) {
	switch n := v.(type) {
	case int64:
		return n, n > 0
	case int:
		return int64(n), n > 0
	case int32:
		return int64(n), n > 0
	case uint64:
		if n > 0 {
			return int64(n), true
		}
	case float64:
		if n > 0 {
			return int64(n), true
		}
	}
	return 0, false
}

func (m *Manager) getOrCreateRing(scope string) *scopeRing {
	m.ringsMu.RLock()
	r, ok := m.rings[scope]
	m.ringsMu.RUnlock()
	if ok {
		return r
	}
	m.ringsMu.Lock()
	defer m.ringsMu.Unlock()
	if r, ok = m.rings[scope]; ok {
		return r
	}
	r = newScopeRing(m.cfg.RingCapacity)
	m.rings[scope] = r
	return r
}

func (m *Manager) getScopeCountersLocked(scope string) (active *atomic.Int64, archive *atomic.Int64) {
	active = m.activeCounters[scope]
	if active == nil {
		active = &atomic.Int64{}
		m.activeCounters[scope] = active
	}
	archive = m.archiveCounters[scope]
	if archive == nil {
		archive = &atomic.Int64{}
		m.archiveCounters[scope] = archive
	}
	return active, archive
}

func (m *Manager) getActiveCounter(scope string) *atomic.Int64 {
	m.diskMu.RLock()
	c := m.activeCounters[scope]
	m.diskMu.RUnlock()
	if c != nil {
		return c
	}
	m.diskMu.Lock()
	c, _ = m.getScopeCountersLocked(scope)
	m.diskMu.Unlock()
	return c
}

func (m *Manager) getOrCreateWriter(scope string) (*scopeFileWriter, error) {
	if m.scopesDir == "" {
		return nil, nil
	}
	m.filesMu.Lock()
	defer m.filesMu.Unlock()
	if w, ok := m.files[scope]; ok {
		return w, nil
	}
	path := filepath.Join(m.scopesDir, safeScopeFileStem(scope)+".jsonl")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	var sz int64
	if st, err := f.Stat(); err == nil {
		sz = st.Size()
	}
	w := &scopeFileWriter{
		path:          path,
		file:          f,
		buf:           bufio.NewWriterSize(f, writerBufSize),
		written:       sz,
		activeCounter: m.getActiveCounter(scope),
		dirtyHistory:  sz > 0,
	}
	m.files[scope] = w
	return w, nil
}

func (m *Manager) writeScopeLine(scope string, rec domain.LogRecord) {
	line, err := json.Marshal(rec)
	if err != nil {
		return
	}
	line = append(line, '\n')

	for attempt := 0; attempt < 2; attempt++ {
		w, err := m.getOrCreateWriter(scope)
		if err != nil || w == nil {
			return
		}
		w.mu.Lock()
		if w.file == nil {
			// 可能刚被 ClearScope 关闭并从 m.files 移除，释放锁后重试重建 writer
			w.mu.Unlock()
			if m.closed.Load() {
				return
			}
			continue
		}
		n, err := w.buf.Write(line)
		if err != nil {
			w.mu.Unlock()
			return
		}
		w.written += int64(n)
		if w.activeCounter != nil {
			w.activeCounter.Add(int64(n))
		}
		if w.minSeq == 0 || rec.Seq < w.minSeq {
			w.minSeq = rec.Seq
		}
		if rec.Seq > w.maxSeq {
			w.maxSeq = rec.Seq
		}
		if w.minTsMs == 0 || rec.TimestampMs < w.minTsMs {
			w.minTsMs = rec.TimestampMs
		}
		if rec.TimestampMs > w.maxTsMs {
			w.maxTsMs = rec.TimestampMs
		}

		// 仅在关键错误（ERROR/FATAL）或缓冲区满 32KB 时立即刷盘；其余交由 200ms 后台定时器批量落盘
		if rec.Level == "ERROR" || w.buf.Buffered() >= writerBufSize {
			_ = w.buf.Flush()
		}
		if w.written >= m.RotateMaxBytes() {
			m.rotateLocked(scope, w)
		}
		w.mu.Unlock()
		return
	}
}

// SetRotateMaxBytes 运行期动态调整单活跃日志文件轮转阈值（字节，下限 1MB，上限 200MB）。
func (m *Manager) SetRotateMaxBytes(bytes int64) {
	if m == nil || bytes <= 0 {
		return
	}
	const minBytes = 1 * 1024 * 1024
	const maxBytes = 200 * 1024 * 1024
	if bytes < minBytes {
		bytes = minBytes
	}
	if bytes > maxBytes {
		bytes = maxBytes
	}
	m.rotateMaxBytes.Store(bytes)
}

// RotateMaxBytes 返回当前生效的单活跃日志文件轮转阈值（字节）。
func (m *Manager) RotateMaxBytes() int64 {
	if m == nil {
		return 10 * 1024 * 1024
	}
	if v := m.rotateMaxBytes.Load(); v > 0 {
		return v
	}
	if m.cfg.RotateMaxBytes > 0 {
		return m.cfg.RotateMaxBytes
	}
	return 10 * 1024 * 1024
}

// ClearScope 清空指定板块（或 scope=="all" 时清空全部板块）的内存环形缓冲区、突发折叠桶与磁盘活跃/归档日志文件，
// 并确保清理后后续新日志写入能够自动重建活跃文件正常落盘。
func (m *Manager) ClearScope(scope string) (int, error) {
	if m == nil {
		return 0, nil
	}
	normScope, err := NormalizeScope(scope)
	if err != nil {
		return 0, err
	}

	clearAll := normScope == domain.ScopeAll

	// 1. 清空突发折叠桶，防止已清理的旧突发记录随后被后台冲刷回刚清空的板块
	m.burstMu.Lock()
	if clearAll {
		clear(m.bursts)
	} else {
		for k := range m.bursts {
			if k.scope == normScope {
				delete(m.bursts, k)
			}
		}
	}
	m.burstMu.Unlock()

	// 2. 清空内存环形缓冲及 1h WARN/ERROR 滑动计数
	var cleared int
	if clearAll {
		m.ringsMu.RLock()
		rings := make([]*scopeRing, 0, len(m.rings))
		for _, r := range m.rings {
			rings = append(rings, r)
		}
		m.ringsMu.RUnlock()

		seen := make(map[int64]struct{})
		for _, r := range rings {
			for _, seq := range r.clearAndCollectSeqs() {
				seen[seq] = struct{}{}
			}
		}
		cleared = len(seen)
	} else {
		m.ringsMu.RLock()
		r, ok := m.rings[normScope]
		m.ringsMu.RUnlock()
		if ok {
			cleared = len(r.clearAndCollectSeqs())
		}
	}

	// 3. 同步清理轻量 Trace 环形索引
	m.traceIdx.clearScope(normScope)

	// 4. 关闭并移除对应 writer 句柄，等待异步轮转压缩完成后删除对应文件与磁盘账本
	m.filesMu.Lock()
	defer m.filesMu.Unlock()

	closeWriter := func(k string, w *scopeFileWriter) {
		w.mu.Lock()
		if w.file != nil {
			_ = w.file.Close()
			w.file = nil
		}
		w.buf = nil
		w.written = 0
		w.minSeq, w.maxSeq, w.minTsMs, w.maxTsMs = 0, 0, 0, 0
		w.dirtyHistory = false
		if w.activeCounter != nil {
			w.activeCounter.Store(0)
		}
		w.mu.Unlock()
		delete(m.files, k)
	}

	if clearAll {
		for k, w := range m.files {
			closeWriter(k, w)
		}
	} else if w, ok := m.files[normScope]; ok {
		closeWriter(normScope, w)
	}

	// 等待正在后台进行的异步压缩结束，彻底消除删除文件与后台压缩间的竞态
	m.rotateWg.Wait()

	var errs []error
	if m.scopesDir != "" {
		entries, rerr := os.ReadDir(m.scopesDir)
		if rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
			errs = append(errs, rerr)
		} else {
			for _, e := range entries {
				if e.IsDir() {
					continue
				}
				name := e.Name()
				fileScope, kind, _, parsed := parseScopeFileName(name)
				if !parsed {
					continue
				}
				if clearAll || (fileScope == normScope && (kind == logFileActive || kind == logFileRotating || kind == logFileArchive || kind == logFileArchiveTmp)) {
					if rmErr := os.Remove(filepath.Join(m.scopesDir, name)); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
						errs = append(errs, rmErr)
					}
				}
			}
		}
	}

	m.diskMu.Lock()
	if clearAll {
		for _, c := range m.activeCounters {
			c.Store(0)
		}
		for _, c := range m.archiveCounters {
			c.Store(0)
		}
		clear(m.archives)
	} else {
		actC, archC := m.getScopeCountersLocked(normScope)
		actC.Store(0)
		archC.Store(0)
		for p, meta := range m.archives {
			if meta.scope == normScope {
				delete(m.archives, p)
			}
		}
	}
	m.diskMu.Unlock()

	if m.ackUntil(normScope) == (ackWatermark{}) {
		// 仅确保触发确认位点并清空红黄告警计数（保留日志内容）
	}
	_ = clearAll
	m.markAcked(normScope)
	return cleared, errors.Join(errs...)
}

type ackWatermark struct {
	seq int64
	ms  int64
}

type persistedAckState struct {
	GlobalMs int64            `json:"global_ms"`
	ScopesMs map[string]int64 `json:"scopes_ms,omitempty"`
}

func (m *Manager) ackStateFilePath() string {
	if m == nil || m.scopesDir == "" {
		return ""
	}
	return filepath.Join(m.scopesDir, "ack_state.json")
}

func (m *Manager) loadAckState() {
	p := m.ackStateFilePath()
	if p == "" {
		return
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return
	}
	var st persistedAckState
	if json.Unmarshal(raw, &st) != nil {
		return
	}
	m.ackMu.Lock()
	m.globalAckMs = st.GlobalMs
	for sc, ms := range st.ScopesMs {
		if ms > 0 {
			m.ackMsByScope[sc] = ms
		}
	}
	m.ackMu.Unlock()
}

func (m *Manager) saveAckStateLocked() {
	p := m.ackStateFilePath()
	if p == "" {
		return
	}
	st := persistedAckState{
		GlobalMs: m.globalAckMs,
		ScopesMs: make(map[string]int64, len(m.ackMsByScope)),
	}
	for k, v := range m.ackMsByScope {
		if v > 0 {
			st.ScopesMs[k] = v
		}
	}
	if b, err := json.Marshal(st); err == nil {
		_ = os.WriteFile(p, b, 0o644)
	}
}

func (m *Manager) ackUntil(scope string) ackWatermark {
	if m == nil {
		return ackWatermark{}
	}
	m.ackMu.RLock()
	defer m.ackMu.RUnlock()
	w := ackWatermark{
		seq: m.globalAckSeq,
		ms:  m.globalAckMs,
	}
	if sSeq := m.ackSeqByScope[scope]; sSeq > w.seq {
		w.seq = sSeq
	}
	if sMs := m.ackMsByScope[scope]; sMs > w.ms {
		w.ms = sMs
	}
	return w
}

func (m *Manager) markAcked(normScope string) int64 {
	ackSeq := m.nextSeq.Load()
	ackMs := time.Now().UTC().UnixMilli()
	m.ackMu.Lock()
	if normScope == domain.ScopeAll {
		if ackSeq > m.globalAckSeq {
			m.globalAckSeq = ackSeq
		}
		if ackMs > m.globalAckMs {
			m.globalAckMs = ackMs
		}
		for sc := range m.rings {
			if ackSeq > m.ackSeqByScope[sc] {
				m.ackSeqByScope[sc] = ackSeq
			}
			if ackMs > m.ackMsByScope[sc] {
				m.ackMsByScope[sc] = ackMs
			}
		}
	} else {
		if ackSeq > m.ackSeqByScope[normScope] {
			m.ackSeqByScope[normScope] = ackSeq
		}
		if ackMs > m.ackMsByScope[normScope] {
			m.ackMsByScope[normScope] = ackMs
		}
	}
	m.saveAckStateLocked()
	m.ackMu.Unlock()
	return ackMs
}

// AckScope 将指定板块（或 scope=="all" 时全部板块）的近期 1h 红黄告警标为已读（消除角标红点），完整保留历史日志记录。
func (m *Manager) AckScope(scope string) (int64, error) {
	if m == nil {
		return 0, nil
	}
	normScope, err := NormalizeScope(scope)
	if err != nil {
		return 0, err
	}
	return m.markAcked(normScope), nil
}

func (m *Manager) rotateLocked(scope string, w *scopeFileWriter) {
	if w.buf != nil {
		_ = w.buf.Flush()
	}
	var rotatedSize int64
	if w.file != nil {
		if st, err := w.file.Stat(); err == nil {
			rotatedSize = st.Size()
		} else {
			rotatedSize = w.written
		}
		_ = w.file.Close()
		w.file = nil
	}
	w.buf = nil

	ts := time.Now().UTC().Format("20060102_150405.000000")
	rotSeq := m.nextRotSeq.Add(1)
	stem := safeScopeFileStem(scope)
	orderKey := fmt.Sprintf("%s_%06d", ts, rotSeq)
	rotatingPath := filepath.Join(m.scopesDir, fmt.Sprintf("%s.%s%s", stem, orderKey, rotatingFileSuffix))
	zstPath := filepath.Join(m.scopesDir, fmt.Sprintf("%s.%s.jsonl.zst", stem, orderKey))

	minSeq, maxSeq, minTsMs, maxTsMs := w.minSeq, w.maxSeq, w.minTsMs, w.maxTsMs
	hasExactMeta := !w.dirtyHistory && minSeq > 0 && maxSeq > 0

	renameErr := os.Rename(w.path, rotatingPath)
	if renameErr != nil {
		_ = os.Remove(w.path)
	}

	// 锁内仅重建新活跃文件句柄，立即释放写锁，将 zstd 压缩与配额裁剪放到锁外后台执行
	f, err := os.OpenFile(w.path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err == nil {
		w.file = f
		w.buf = bufio.NewWriterSize(f, writerBufSize)
	}
	w.written = 0
	w.minSeq, w.maxSeq, w.minTsMs, w.maxTsMs = 0, 0, 0, 0
	w.dirtyHistory = false
	if w.activeCounter != nil {
		w.activeCounter.Store(0)
	}

	if renameErr == nil {
		m.recordRotatingArchive(scope, rotatingPath, orderKey, rotatedSize, minSeq, maxSeq, minTsMs, maxTsMs, hasExactMeta)
		m.rotateWg.Add(1)
		go m.compressRotatedArchiveAsync(scope, rotatingPath, zstPath, orderKey, rotatedSize, minSeq, maxSeq, minTsMs, maxTsMs, hasExactMeta)
	}
}

func (m *Manager) recordRotatingArchive(scope, rotatingPath, orderKey string, size, minSeq, maxSeq, minTsMs, maxTsMs int64, hasMeta bool) {
	m.diskMu.Lock()
	_, archC := m.getScopeCountersLocked(scope)
	archC.Add(size)
	m.archives[rotatingPath] = &archiveFileMeta{
		path:     rotatingPath,
		scope:    scope,
		kind:     logFileRotating,
		orderKey: orderKey,
		size:     size,
		modTime:  time.Now().UTC(),
		minSeq:   minSeq,
		maxSeq:   maxSeq,
		minTsMs:  minTsMs,
		maxTsMs:  maxTsMs,
		hasMeta:  hasMeta,
	}
	m.diskMu.Unlock()
}

func (m *Manager) compressRotatedArchiveAsync(scope, rotatingPath, zstPath, orderKey string, rotatedSize, minSeq, maxSeq, minTsMs, maxTsMs int64, hasMeta bool) {
	defer m.rotateWg.Done()
	tmpPath := zstPath + ".tmp"
	if err := compressFileToZstd(rotatingPath, tmpPath); err != nil {
		_ = os.Remove(tmpPath)
		return
	}
	if err := os.Rename(tmpPath, zstPath); err != nil {
		_ = os.Remove(tmpPath)
		return
	}
	var zstSize int64
	var modTime time.Time
	if st, err := os.Stat(zstPath); err == nil {
		zstSize = st.Size()
		modTime = st.ModTime()
	} else {
		modTime = time.Now().UTC()
	}
	_ = os.Remove(rotatingPath)

	m.diskMu.Lock()
	_, archC := m.getScopeCountersLocked(scope)
	if _, existed := m.archives[rotatingPath]; existed {
		delete(m.archives, rotatingPath)
		archC.Add(zstSize - rotatedSize)
	} else {
		archC.Add(zstSize)
	}
	m.archives[zstPath] = &archiveFileMeta{
		path:     zstPath,
		scope:    scope,
		kind:     logFileArchive,
		orderKey: orderKey,
		size:     zstSize,
		modTime:  modTime,
		minSeq:   minSeq,
		maxSeq:   maxSeq,
		minTsMs:  minTsMs,
		maxTsMs:  maxTsMs,
		hasMeta:  hasMeta,
	}
	m.diskMu.Unlock()

	m.enforceQuota()
}

func compressFileToZstd(srcPath, dstPath string) error {
	in, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}

	var enc *zstd.Encoder
	if v := zstdEncoderPool.Get(); v != nil {
		enc = v.(*zstd.Encoder)
		enc.Reset(out)
	} else {
		enc, err = zstd.NewWriter(out, zstd.WithEncoderLevel(zstd.SpeedDefault))
		if err != nil {
			_ = out.Close()
			_ = os.Remove(dstPath)
			return err
		}
	}
	putBack := func() {
		enc.Reset(nil)
		zstdEncoderPool.Put(enc)
	}

	if _, err := io.Copy(enc, in); err != nil {
		_ = enc.Close()
		putBack()
		_ = out.Close()
		_ = os.Remove(dstPath)
		return err
	}
	if err := enc.Close(); err != nil {
		putBack()
		_ = out.Close()
		_ = os.Remove(dstPath)
		return err
	}
	putBack()
	return out.Close()
}

// enforceQuota 检查日志总磁盘占用；超过 MaxTotalBytes 时仅删除最旧的 .jsonl.zst 归档文件。
func (m *Manager) enforceQuota() {
	if m.scopesDir == "" || m.cfg.MaxTotalBytes <= 0 {
		return
	}
	m.diskMu.Lock()
	var total int64
	for _, c := range m.activeCounters {
		total += c.Load()
	}
	for _, c := range m.archiveCounters {
		total += c.Load()
	}
	if total <= m.cfg.MaxTotalBytes {
		m.diskMu.Unlock()
		return
	}

	archives := make([]*archiveFileMeta, 0, len(m.archives))
	for _, meta := range m.archives {
		if meta.kind == logFileArchive {
			archives = append(archives, meta)
		}
	}
	sort.Slice(archives, func(i, j int) bool {
		if archives[i].modTime.Equal(archives[j].modTime) {
			if archives[i].orderKey != "" && archives[j].orderKey != "" && archives[i].orderKey != archives[j].orderKey {
				return archives[i].orderKey < archives[j].orderKey
			}
			return archives[i].path < archives[j].path
		}
		return archives[i].modTime.Before(archives[j].modTime)
	})

	var toRemove []archiveFileMeta
	for _, arch := range archives {
		if total <= m.cfg.MaxTotalBytes {
			break
		}
		toRemove = append(toRemove, *arch)
		delete(m.archives, arch.path)
		if c := m.archiveCounters[arch.scope]; c != nil {
			c.Add(-arch.size)
		}
		total -= arch.size
	}
	m.diskMu.Unlock()

	for _, item := range toRemove {
		_ = os.Remove(item.path)
	}
}

// Subscribe 注册非阻塞实时日志流订阅者（供 Fetch-SSE 使用）。
func (m *Manager) Subscribe(scope string, filter func(domain.LogRecord) bool) (<-chan domain.LogRecord, func()) {
	norm, err := NormalizeScope(scope)
	if err != nil {
		norm = domain.ScopeAll
	}
	id := m.nextSubID.Add(1)
	sub := &logSubscriber{
		id:     id,
		scope:  norm,
		filter: filter,
		ch:     make(chan domain.LogRecord, 256),
	}
	m.subMu.Lock()
	m.subs[id] = sub
	m.subMu.Unlock()

	var once sync.Once
	return sub.ch, func() {
		once.Do(func() {
			m.subMu.Lock()
			if s, ok := m.subs[id]; ok {
				delete(m.subs, id)
				close(s.ch)
			}
			m.subMu.Unlock()
		})
	}
}

func (m *Manager) broadcast(targets []string, rec domain.LogRecord) {
	targetSet := make(map[string]bool, len(targets))
	for _, t := range targets {
		targetSet[t] = true
	}

	m.subMu.RLock()
	defer m.subMu.RUnlock()
	for _, sub := range m.subs {
		if !targetSet[sub.scope] {
			continue
		}
		if sub.filter != nil && !sub.filter(rec) {
			continue
		}
		select {
		case sub.ch <- rec:
		default:
			select {
			case <-sub.ch:
			default:
			}
			select {
			case sub.ch <- rec:
			default:
			}
		}
	}
}

// ==================== Go 标准 log/slog.Handler 适配 ====================

type slogHandler struct {
	mgr    *Manager
	scope  string
	attrs  []slog.Attr
	groups []string
}

// NewSlogHandler 返回标准 log/slog.Handler，自动把每条 slog 记录写入对应 NeoLog v2 板块。
func (m *Manager) NewSlogHandler(scope string) slog.Handler {
	return &slogHandler{
		mgr:   m,
		scope: scope,
	}
}

func (h *slogHandler) Enabled(ctx context.Context, level slog.Level) bool {
	sc := h.scope
	if ctxScope := ScopeFromContext(ctx); ctxScope != "" {
		if norm, err := NormalizeScope(ctxScope); err == nil {
			sc = norm
		}
	}
	eff, _ := h.mgr.EffectiveLevel(sc)
	return level >= eff
}

func (h *slogHandler) Handle(ctx context.Context, r slog.Record) error {
	sc := h.scope
	if ctxScope := ScopeFromContext(ctx); ctxScope != "" {
		if norm, err := NormalizeScope(ctxScope); err == nil {
			sc = norm
		}
	}
	fields := make(map[string]any, len(h.attrs)+r.NumAttrs())
	prefix := ""
	if len(h.groups) > 0 {
		prefix = strings.Join(h.groups, ".") + "."
	}
	for _, a := range h.attrs {
		addAttr(fields, prefix, a)
	}
	r.Attrs(func(a slog.Attr) bool {
		addAttr(fields, prefix, a)
		return true
	})
	h.mgr.ingestRecord(ctx, sc, r.Level, r.Message, fields)
	return nil
}

func addAttr(dst map[string]any, prefix string, a slog.Attr) {
	a.Value = a.Value.Resolve()
	if a.Equal(slog.Attr{}) {
		return
	}
	key := prefix + a.Key
	if a.Value.Kind() == slog.KindGroup {
		subPrefix := key + "."
		for _, ga := range a.Value.Group() {
			addAttr(dst, subPrefix, ga)
		}
		return
	}
	dst[key] = a.Value.Any()
}

func (h *slogHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	cp := make([]slog.Attr, len(h.attrs), len(h.attrs)+len(attrs))
	copy(cp, h.attrs)
	cp = append(cp, attrs...)
	return &slogHandler{mgr: h.mgr, scope: h.scope, attrs: cp, groups: h.groups}
}

func (h *slogHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	cp := make([]string, len(h.groups), len(h.groups)+1)
	copy(cp, h.groups)
	cp = append(cp, name)
	return &slogHandler{mgr: h.mgr, scope: h.scope, attrs: h.attrs, groups: cp}
}
