package logging

import (
	"archive/zip"
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

// DiskUsage 统计日志目录（活跃 .jsonl + 归档 .jsonl.zst）的总磁盘占用与各板块分项占用。
func (m *Manager) DiskUsage() (totalBytes int64, quotaMB int64, perScope map[string]int64) {
	perScope = make(map[string]int64)
	if m == nil {
		return 0, 200, perScope
	}
	quotaMB = m.cfg.MaxTotalBytes / (1024 * 1024)
	if quotaMB <= 0 {
		quotaMB = 200
	}
	if m.scopesDir == "" {
		return 0, quotaMB, perScope
	}
	entries, err := os.ReadDir(m.scopesDir)
	if err != nil {
		return 0, quotaMB, perScope
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasSuffix(name, ".jsonl") && !strings.HasSuffix(name, ".jsonl.zst") {
			continue
		}
		info, ierr := e.Info()
		if ierr != nil {
			continue
		}
		sz := info.Size()
		totalBytes += sz
		stem := name
		if strings.HasSuffix(stem, ".jsonl.zst") {
			stem = strings.TrimSuffix(stem, ".jsonl.zst")
			if dot := strings.IndexByte(stem, '.'); dot > 0 {
				stem = stem[:dot]
			}
		} else {
			stem = strings.TrimSuffix(stem, ".jsonl")
		}
		if strings.HasPrefix(stem, "plugin_") {
			stem = "plugin:" + strings.TrimPrefix(stem, "plugin_")
		}
		perScope[stem] += sz
	}
	return totalBytes, quotaMB, perScope
}

// ScopesStatus 返回全部 13 核心板块及已注册插件板块的状态、当前级别、磁盘体积与 1h 红黄告警计数。
func (m *Manager) ScopesStatus() []domain.LogScopeStatus {
	nowMs := time.Now().UTC().UnixMilli()
	_, _, perScopeBytes := m.DiskUsage()
	seen := make(map[string]bool)
	ordered := make([]string, 0, 16)
	for _, sc := range domain.CoreLogScopes() {
		seen[sc] = true
		ordered = append(ordered, sc)
	}

	m.ringsMu.RLock()
	var extras []string
	for sc := range m.rings {
		if !seen[sc] {
			extras = append(extras, sc)
		}
	}
	m.ringsMu.RUnlock()
	sort.Strings(extras)
	ordered = append(ordered, extras...)

	out := make([]domain.LogScopeStatus, 0, len(ordered))
	for _, sc := range ordered {
		lvl, until := m.EffectiveLevel(sc)
		ring := m.getOrCreateRing(sc)
		ack := m.ackUntil(sc)
		warnCnt, errCnt, total := ring.counts1h(nowMs, ack.seq, ack.ms)
		label := scopeLabels[sc]
		if label == "" {
			label = sc
		}
		out = append(out, domain.LogScopeStatus{
			Scope:          sc,
			Label:          label,
			Level:          levelToString(lvl),
			DefaultLevel:   levelToString(m.defaultLevel),
			OverrideUntil:  until,
			ErrorCount1h:   errCnt,
			WarningCount1h: warnCnt,
			TotalBuffered:  total,
			FileSize:       perScopeBytes[sc],
		})
	}
	return out
}

// MatchRecord 判断单条日志是否符合结构化查询过滤条件。
func MatchRecord(rec domain.LogRecord, params domain.LogQueryParams) bool {
	if params.Level != "" {
		reqLvl, err := ParseSlogLevel(params.Level)
		recLvl, _ := ParseSlogLevel(rec.Level)
		if err == nil && recLvl < reqLvl {
			return false
		}
	}
	if params.TraceID != "" && rec.TraceID != params.TraceID {
		return false
	}
	if params.Keyword != "" {
		kw := strings.ToLower(params.Keyword)
		matched := strings.Contains(strings.ToLower(rec.Message), kw) ||
			strings.Contains(strings.ToLower(rec.TraceID), kw)
		if !matched && len(rec.Fields) > 0 {
			if raw, err := json.Marshal(rec.Fields); err == nil {
				matched = strings.Contains(strings.ToLower(string(raw)), kw)
			}
		}
		if !matched {
			return false
		}
	}
	if !matchField(rec.Fields, "site", params.Site) {
		return false
	}
	if !matchField(rec.Fields, "sub_id", params.SubID) {
		return false
	}
	if !matchField(rec.Fields, "wf_id", params.WorkflowID) {
		return false
	}
	if !matchField(rec.Fields, "transfer_id", params.TransferID) {
		return false
	}
	if !matchField(rec.Fields, "pick_code", params.PickCode) {
		return false
	}
	return true
}

func matchField(fields map[string]any, key, want string) bool {
	if want == "" {
		return true
	}
	if len(fields) == 0 {
		return false
	}
	v, ok := fields[key]
	if !ok {
		return false
	}
	return strings.EqualFold(fmt.Sprint(v), want)
}

// QueryResult 表示倒序游标分页查询结果。
type QueryResult struct {
	Items      []domain.LogRecord `json:"items"`
	HasMore    bool               `json:"has_more"`
	NextCursor int64              `json:"next_cursor,omitempty"`
	Scope      string             `json:"scope"`
}

// Query 按板块与结构化字段执行倒序毫秒游标分页查询（优先内存环缓冲，不足时回溯活跃与 .zst 归档）。
func (m *Manager) Query(params domain.LogQueryParams) (QueryResult, error) {
	normScope, err := NormalizeScope(params.Scope)
	if err != nil {
		return QueryResult{}, err
	}
	limit := params.Limit
	if limit <= 0 {
		limit = 200
	}
	if limit > 1000 {
		limit = 1000
	}

	ring := m.getOrCreateRing(normScope)
	memDesc := ring.snapshotDesc()

	seenSeq := make(map[int64]bool, limit+16)
	results := make([]domain.LogRecord, 0, limit+1)

	collect := func(recs []domain.LogRecord) bool {
		for _, rec := range recs {
			if seenSeq[rec.Seq] {
				continue
			}
			if params.BeforeSeq > 0 && rec.Seq >= params.BeforeSeq {
				continue
			}
			if params.AfterSeq > 0 && rec.Seq <= params.AfterSeq {
				continue
			}
			if !MatchRecord(rec, params) {
				continue
			}
			seenSeq[rec.Seq] = true
			results = append(results, rec)
			if len(results) > limit {
				return true
			}
		}
		return false
	}

	full := collect(memDesc)
	if !full && m.scopesDir != "" {
		// 倒序读取磁盘活跃 .jsonl 及归档 .jsonl.zst
		diskFiles := m.listScopeFilesNewestFirst(normScope)
		for _, fp := range diskFiles {
			recs, err := readLogFileDesc(fp)
			if err != nil {
				continue
			}
			if collect(recs) {
				break
			}
		}
	}

	hasMore := false
	if len(results) > limit {
		hasMore = true
		results = results[:limit]
	}
	var nextCursor int64
	if len(results) > 0 {
		nextCursor = results[len(results)-1].Seq
	}
	return QueryResult{
		Items:      results,
		HasMore:    hasMore,
		NextCursor: nextCursor,
		Scope:      normScope,
	}, nil
}

// StreamInitial 为 SSE 连接补发初始记录（支持 Last-Event-ID / after_seq 断点续传，返回正序列表）。
func (m *Manager) StreamInitial(params domain.LogQueryParams, afterSeq int64, initialLimit int) ([]domain.LogRecord, error) {
	if initialLimit <= 0 && afterSeq <= 0 {
		return nil, nil
	}
	if initialLimit <= 0 {
		initialLimit = 200
	}
	params.AfterSeq = afterSeq
	params.Limit = initialLimit
	res, err := m.Query(params)
	if err != nil {
		return nil, err
	}
	// Query 返回倒序，SSE 推流按 seq 正序发出
	items := res.Items
	for i, j := 0, len(items)-1; i < j; i, j = i+1, j-1 {
		items[i], items[j] = items[j], items[i]
	}
	return items, nil
}

// QueryByTraceID 跨全部板块聚合同一 trace_id 的完整链路日志（按 seq 正序返回，供任务树折叠展示）。
func (m *Manager) QueryByTraceID(traceID string, limit int) []domain.LogRecord {
	if strings.TrimSpace(traceID) == "" {
		return nil
	}
	if limit <= 0 || limit > 2000 {
		limit = 500
	}

	seen := make(map[int64]bool)
	var matched []domain.LogRecord

	m.ringsMu.RLock()
	rings := make([]*scopeRing, 0, len(m.rings))
	for _, r := range m.rings {
		rings = append(rings, r)
	}
	m.ringsMu.RUnlock()

	for _, r := range rings {
		for _, rec := range r.snapshotDesc() {
			if rec.TraceID == traceID && !seen[rec.Seq] {
				seen[rec.Seq] = true
				matched = append(matched, rec)
			}
		}
	}

	// 兜底扫盘（查找已滚出内存环缓冲的历史 trace_id）
	if len(matched) < limit && m.scopesDir != "" {
		entries, err := os.ReadDir(m.scopesDir)
		if err == nil {
			for _, e := range entries {
				if e.IsDir() {
					continue
				}
				recs, err := readLogFileDesc(filepath.Join(m.scopesDir, e.Name()))
				if err != nil {
					continue
				}
				for _, rec := range recs {
					if rec.TraceID == traceID && !seen[rec.Seq] {
						seen[rec.Seq] = true
						matched = append(matched, rec)
					}
				}
			}
		}
	}

	sort.Slice(matched, func(i, j int) bool {
		if matched[i].Seq != matched[j].Seq {
			return matched[i].Seq < matched[j].Seq
		}
		return matched[i].TimestampMs < matched[j].TimestampMs
	})
	if len(matched) > limit {
		matched = matched[:limit]
	}
	return matched
}

// WritePlainTextLog 导出指定板块最近纯文本 .log 视图（兼容旧 /system/logging 与纯文本下载）。
func (m *Manager) WritePlainTextLog(w io.Writer, scope string, limit int) error {
	res, err := m.Query(domain.LogQueryParams{Scope: scope, Limit: limit})
	if err != nil {
		return err
	}
	for i := len(res.Items) - 1; i >= 0; i-- {
		rec := res.Items[i]
		line := formatPlainLogLine(rec)
		if _, err := io.WriteString(w, line+"\n"); err != nil {
			return err
		}
	}
	return nil
}

func formatPlainLogLine(rec domain.LogRecord) string {
	ts := time.UnixMilli(rec.TimestampMs).Local().Format("2006-01-02 15:04:05")
	extra := ""
	if rec.TraceID != "" {
		extra += " trace=" + rec.TraceID
	}
	if rec.SpanMs > 0 {
		extra += " span=" + strconv.FormatInt(rec.SpanMs, 10) + "ms"
	}
	if rec.SuppressedCount > 0 {
		extra += fmt.Sprintf(" (折叠重复 %d 条)", rec.SuppressedCount)
	}
	return fmt.Sprintf("%s | %-5s | %-11s | %s%s", ts, rec.Level, rec.Scope, rec.Message, extra)
}

// WriteDiagnosticZip 将目标板块的活跃 JSONL、已归档 .zst（解压后）与纯文本摘要打包为标准 .zip 诊断包。
func (m *Manager) WriteDiagnosticZip(w io.Writer, target string) error {
	scope := domain.ScopeAll
	raw := strings.TrimSpace(target)
	if raw != "" && !strings.EqualFold(raw, "moviepilot") && !strings.EqualFold(raw, "all") {
		if norm, err := NormalizeScope(raw); err == nil {
			scope = norm
		} else {
			// 兼容旧格式直接传 <plugin_id>
			if norm2, err2 := NormalizeScope("plugin:" + raw); err2 == nil {
				scope = norm2
			}
		}
	}

	zw := zip.NewWriter(w)
	defer zw.Close()

	// 1. 写入脱敏人类可读纯文本 .log
	txtEntry, err := zw.Create(safeScopeFileStem(scope) + ".log")
	if err != nil {
		return err
	}
	if err := m.WritePlainTextLog(txtEntry, scope, 1000); err != nil {
		return err
	}

	// 2. 写入磁盘活跃 .jsonl 与已归档 .jsonl.zst（自动解压为 .jsonl 便于排障直接打开）
	if m.scopesDir != "" {
		files := m.listScopeFilesNewestFirst(scope)
		for _, fp := range files {
			base := filepath.Base(fp)
			if strings.HasSuffix(base, ".zst") {
				entryName := strings.TrimSuffix(base, ".zst")
				ze, err := zw.Create(entryName)
				if err != nil {
					return err
				}
				f, err := os.Open(fp)
				if err != nil {
					continue
				}
				dec, err := zstd.NewReader(f)
				if err == nil {
					_, _ = io.Copy(ze, dec)
					dec.Close()
				}
				_ = f.Close()
			} else {
				ze, err := zw.Create(base)
				if err != nil {
					return err
				}
				f, err := os.Open(fp)
				if err == nil {
					_, _ = io.Copy(ze, f)
					_ = f.Close()
				}
			}
		}
	}
	return nil
}

func (m *Manager) listScopeFilesNewestFirst(scope string) []string {
	if m.scopesDir == "" {
		return nil
	}
	stem := safeScopeFileStem(scope)
	activePath := filepath.Join(m.scopesDir, stem+".jsonl")
	entries, err := os.ReadDir(m.scopesDir)
	if err != nil {
		return nil
	}
	type fileMeta struct {
		path    string
		modTime time.Time
		active  bool
	}
	var list []fileMeta
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if name == stem+".jsonl" {
			info, _ := e.Info()
			var mt time.Time
			if info != nil {
				mt = info.ModTime()
			}
			list = append(list, fileMeta{path: activePath, modTime: mt, active: true})
		} else if strings.HasPrefix(name, stem+".") && strings.HasSuffix(name, ".jsonl.zst") {
			info, _ := e.Info()
			var mt time.Time
			if info != nil {
				mt = info.ModTime()
			}
			list = append(list, fileMeta{path: filepath.Join(m.scopesDir, name), modTime: mt})
		}
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].active != list[j].active {
			return list[i].active
		}
		return list[i].modTime.After(list[j].modTime)
	})
	out := make([]string, len(list))
	for i, item := range list {
		out[i] = item.path
	}
	return out
}

func readLogFileDesc(path string) ([]domain.LogRecord, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var reader io.Reader = f
	if strings.HasSuffix(path, ".zst") {
		dec, err := zstd.NewReader(f)
		if err != nil {
			return nil, err
		}
		defer dec.Close()
		reader = dec
	}

	var recs []domain.LogRecord
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 0, 64*1024), 2*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var rec domain.LogRecord
		if err := json.Unmarshal([]byte(line), &rec); err == nil {
			recs = append(recs, rec)
		}
	}
	for i, j := 0, len(recs)-1; i < j; i, j = i+1, j-1 {
		recs[i], recs[j] = recs[j], recs[i]
	}
	return recs, scanner.Err()
}
