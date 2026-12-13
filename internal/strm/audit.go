package strm

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

// DefaultLibraryPartitions 定义 12 个标准子库分区，用于 StrmAudit 12 子库分区死链审计与清理。
var DefaultLibraryPartitions = []string{
	"电影/华语电影",
	"电影/外语电影",
	"电影/动画电影",
	"电影/4K原盘",
	"电视剧/国产剧",
	"电视剧/欧美剧",
	"电视剧/日韩剧",
	"电视剧/动漫番剧",
	"纪录片",
	"综艺",
	"儿童",
	"其他",
}

// CloudExistenceChecker 窄回调接口（由 L4 装配 cloud115 查询），避免 L2 兄弟包互导。
type CloudExistenceChecker func(ctx context.Context, rec *domain.StrmRecord) (exists bool, newPickCode string, err error)

// AuditFinding 表示死链审计发现的一条异常记录。
type AuditFinding struct {
	Partition string `json:"partition"`
	StrmPath  string `json:"strm_path"`
	CloudPath string `json:"cloud_path,omitempty"`
	Reason    string `json:"reason"` // missing_record | cloud_missing | invalid_content
	Cleaned   bool   `json:"cleaned"`
}

// PartitionAuditSummary 汇总单个子库分区的死链审计结果。
type PartitionAuditSummary struct {
	Partition   string         `json:"partition"`
	TotalStrm   int            `json:"total_strm"`
	Healthy     int            `json:"healthy"`
	DeadLinks   int            `json:"dead_links"`
	Cleaned     int            `json:"cleaned"`
	Protected   int            `json:"protected_companions"`
	Findings    []AuditFinding `json:"findings,omitempty"`
}

// AuditReport 是完整 12 子库分区死链审计报告。
type AuditReport struct {
	StartedAt  time.Time               `json:"started_at"`
	FinishedAt time.Time               `json:"finished_at"`
	DryRun     bool                    `json:"dry_run"`
	TotalStrm  int                     `json:"total_strm"`
	TotalDead  int                     `json:"total_dead"`
	TotalClean int                     `json:"total_clean"`
	Partitions []PartitionAuditSummary `json:"partitions"`
}

// AuditBatchStrmLoader 可选批量预加载接口（由 internal/db.DB 实现），用于将全盘审计的 3.55 万次单条 SQL 压缩为 1 次批量加载。
type AuditBatchStrmLoader interface {
	LoadAllStrmRecords(ctx context.Context) ([]domain.StrmRecord, error)
}

// CloudExistenceCheckerFactory 为单次全盘审计动态构建带内存批量快照的云端存在性校验器（1 次 SQL 替代 3.55 万次查询）。
type CloudExistenceCheckerFactory func(ctx context.Context) CloudExistenceChecker

// Auditor 实现多根目录 + 子库分区死链审计（StrmAudit）与漂移 pick_code 自愈。
type Auditor struct {
	mu             sync.RWMutex
	writer         *Writer
	store          domain.StrmMetaStore
	projector      domain.PathProjector
	extraRoots     []string
	partitions     []string
	checker        CloudExistenceChecker
	checkerFactory CloudExistenceCheckerFactory
	logger         *slog.Logger
}

// SetBatchCheckerFactory 注入批量预加载云端缓存校验工厂（将单次全盘审计的数万次云端缓存查询压缩为 1 次 SQL）。
func (a *Auditor) SetBatchCheckerFactory(fn CloudExistenceCheckerFactory) {
	if a != nil {
		a.mu.Lock()
		a.checkerFactory = fn
		a.mu.Unlock()
	}
}

// SetLogger 注入 STRM 审计结构化日志记录器。
func (a *Auditor) SetLogger(l *slog.Logger) {
	if a != nil {
		a.mu.Lock()
		a.logger = l
		a.mu.Unlock()
	}
}

// UpdateConfig 线程安全热更新审计投影器、附加 STRM 扫描根目录与分区列表。
func (a *Auditor) UpdateConfig(projector domain.PathProjector, extraRoots, partitions []string) {
	if a == nil {
		return
	}
	a.mu.Lock()
	if strings.TrimSpace(projector.StrmRoot) != "" {
		a.projector.StrmRoot = projector.StrmRoot
	}
	if strings.TrimSpace(projector.CloudRoot) != "" {
		a.projector.CloudRoot = projector.CloudRoot
	}
	if strings.TrimSpace(projector.LocalRoot) != "" {
		a.projector.LocalRoot = projector.LocalRoot
	}
	a.extraRoots = append([]string(nil), extraRoots...)
	if len(partitions) > 0 {
		a.partitions = append([]string(nil), partitions...)
	}
	a.mu.Unlock()
}

func NewAuditor(writer *Writer, store domain.StrmMetaStore, projector domain.PathProjector, partitions []string, checker CloudExistenceChecker) *Auditor {
	parts := partitions
	if len(parts) == 0 {
		parts = DefaultLibraryPartitions
	}
	return &Auditor{
		writer:     writer,
		store:      store,
		projector:  projector,
		partitions: parts,
		checker:    checker,
	}
}

func (a *Auditor) classifyPartition(relPath string) string {
	norm := strings.TrimPrefix(filepath.ToSlash(relPath), "/")
	for _, p := range a.partitions {
		cleanP := strings.Trim(p, "/")
		if cleanP != "" && (norm == cleanP || strings.HasPrefix(norm, cleanP+"/")) {
			return cleanP
		}
	}
	return a.partitions[len(a.partitions)-1]
}

// Run 扫描主 STRM 根目录及附加映射根目录并按分区汇总死链审计，可选清理孤儿 .strm（严格保护所有伴生文件）并自动修正漂移 pick_code。
func (a *Auditor) Run(ctx context.Context, dryRun bool) (*AuditReport, error) {
	a.mu.RLock()
	partitions := append([]string(nil), a.partitions...)
	mainRoot := strings.TrimSpace(a.projector.StrmRoot)
	extraRoots := append([]string(nil), a.extraRoots...)
	checker := a.checker
	logger := a.logger
	a.mu.RUnlock()

	if len(partitions) == 0 {
		partitions = DefaultLibraryPartitions
	}
	report := &AuditReport{
		StartedAt:  time.Now(),
		DryRun:     dryRun,
		Partitions: make([]PartitionAuditSummary, len(partitions)),
	}
	indexByPart := make(map[string]int, len(partitions))
	for i, p := range partitions {
		cleanP := strings.Trim(p, "/")
		report.Partitions[i] = PartitionAuditSummary{Partition: cleanP}
		indexByPart[cleanP] = i
	}
	classify := func(relPath string) string {
		norm := strings.TrimPrefix(filepath.ToSlash(relPath), "/")
		for _, p := range partitions {
			cleanP := strings.Trim(p, "/")
			if cleanP != "" && (norm == cleanP || strings.HasPrefix(norm, cleanP+"/")) {
				return cleanP
			}
		}
		return strings.Trim(partitions[len(partitions)-1], "/")
	}

	// 去重合并主 STRM 根与附加映射 STRM 根（跳过互相嵌套的子目录防重复统计）
	scanRoots := make([]string, 0, 1+len(extraRoots))
	addRoot := func(r string) {
		c := filepath.Clean(strings.TrimSpace(r))
		if c == "" || c == "." || c == "/" {
			return
		}
		for _, exist := range scanRoots {
			if exist == c || strings.HasPrefix(c, exist+string(os.PathSeparator)) {
				return
			}
		}
		scanRoots = append(scanRoots, c)
	}
	addRoot(mainRoot)
	for _, er := range extraRoots {
		addRoot(er)
	}
	if len(scanRoots) == 0 {
		report.FinishedAt = time.Now()
		return report, nil
	}

	var walkErrFinal error
	// 批量预加载全部 strm_record 至内存 Map（1 条 SQL 消除 3.55 万次 GetStrmByPath N+1 查询）
	var batchStrmMap map[string]*domain.StrmRecord
	if loader, ok := a.store.(AuditBatchStrmLoader); ok && loader != nil {
		if allRecs, lerr := loader.LoadAllStrmRecords(ctx); lerr == nil {
			batchStrmMap = make(map[string]*domain.StrmRecord, len(allRecs))
			for i := range allRecs {
				recCopy := allRecs[i]
				batchStrmMap[filepath.Clean(recCopy.StrmPath)] = &recCopy
			}
		}
	}
	a.mu.RLock()
	factory := a.checkerFactory
	a.mu.RUnlock()
	if factory != nil {
		if batchChk := factory(ctx); batchChk != nil {
			checker = batchChk
		}
	}

	seenPaths := make(map[string]bool)
	for _, root := range scanRoots {
		werr := filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return nil
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if d.IsDir() {
				return nil
			}
			cleanP := filepath.Clean(p)
			if seenPaths[cleanP] {
				return nil
			}
			seenPaths[cleanP] = true

			rel, _ := filepath.Rel(root, p)
			partName := classify(rel)
			pIdx := indexByPart[partName]

			if IsProtectedCompanionPath(p) {
				report.Partitions[pIdx].Protected++
				return nil
			}
			if !strings.HasSuffix(strings.ToLower(p), ".strm") {
				return nil
			}

			report.TotalStrm++
			report.Partitions[pIdx].TotalStrm++

			var rec *domain.StrmRecord
			if batchStrmMap != nil {
				rec = batchStrmMap[cleanP]
			} else if a.store != nil {
				rec, _ = a.store.GetStrmByPath(ctx, p)
			}
			if rec == nil {
				finding := AuditFinding{Partition: partName, StrmPath: p, Reason: "missing_record"}
				if !dryRun && a.writer != nil {
					if err := a.writer.SafeDeleteStrm(ctx, p); err == nil {
						finding.Cleaned = true
						report.TotalClean++
						report.Partitions[pIdx].Cleaned++
					}
				}
				report.TotalDead++
				report.Partitions[pIdx].DeadLinks++
				report.Partitions[pIdx].Findings = append(report.Partitions[pIdx].Findings, finding)
				return nil
			}

			if checker != nil {
				exists, newPickCode, chkErr := checker(ctx, rec)
				if chkErr == nil && !exists {
					finding := AuditFinding{
						Partition: partName,
						StrmPath:  p,
						CloudPath: rec.CloudPath,
						Reason:    "cloud_missing",
					}
					if !dryRun && a.writer != nil {
						if err := a.writer.SafeDeleteStrm(ctx, p); err == nil {
							finding.Cleaned = true
							report.TotalClean++
							report.Partitions[pIdx].Cleaned++
						}
					}
					report.TotalDead++
					report.Partitions[pIdx].DeadLinks++
					report.Partitions[pIdx].Findings = append(report.Partitions[pIdx].Findings, finding)
					return nil
				}
				// 云端存在但 pick_code 发生漂移时，自动原子重建 .strm 自愈
				if chkErr == nil && exists && newPickCode != "" && newPickCode != rec.PickCode && a.writer != nil {
					if mediaRel, merr := domain.NewMediaRelPath(rec.MediaRelPath); merr == nil {
						_, _ = a.writer.WriteAtomic(ctx, WriteInput{
							MediaRelPath:     mediaRel,
							TargetStrmPath:   rec.StrmPath,
							StorageSlug:      rec.StorageSlug,
							RemoteFileID:     rec.RemoteFileID,
							PickCode:         newPickCode,
							ShareCode:        rec.ShareCode,
							ShareReceiveCode: rec.ShareReceiveCode,
							CloudPath:        rec.CloudPath,
							FileSize:         rec.FileSize,
							SHA1:             rec.SHA1,
							Source:           rec.Source,
							TransferID:       rec.TransferID,
							CloudUploaded:    rec.CloudUploaded,
						})
					}
				}
			}

			report.Partitions[pIdx].Healthy++
			return nil
		})
		if werr != nil {
			walkErrFinal = werr
			break
		}
	}
	err := walkErrFinal
	report.FinishedAt = time.Now()
	if logger != nil {
		elapsedMs := report.FinishedAt.Sub(report.StartedAt).Milliseconds()
		switch {
		case err != nil:
			logger.WarnContext(ctx, "STRM 死链审计巡检中断",
				"dry_run", dryRun, "total", report.TotalStrm, "dead", report.TotalDead,
				"cleaned", report.TotalClean, "span_ms", elapsedMs, "error", err.Error())
		case report.TotalDead > 0 || report.TotalClean > 0:
			logger.WarnContext(ctx, fmt.Sprintf("STRM 巡检完成：发现 %d 条死链/孤儿，已清理 %d 条（共扫 %d 条）", report.TotalDead, report.TotalClean, report.TotalStrm),
				"dry_run", dryRun, "count", report.TotalStrm, "dead", report.TotalDead,
				"cleaned", report.TotalClean, "span_ms", elapsedMs)
		default:
			logger.DebugContext(ctx, fmt.Sprintf("STRM 巡检健康无死链（共扫 %d 条）", report.TotalStrm),
				"dry_run", dryRun, "count", report.TotalStrm, "dead", 0, "span_ms", elapsedMs)
		}
	}
	return report, err
}

// ============================
// ShareMount 分享不落盘直挂 STRM
// ============================

// ShareMountFile 表示待直挂的单个分享视频条目。
type ShareMountFile struct {
	RemoteFileID     string `json:"remote_file_id"`
	RelPath          string `json:"rel_path"` // 在分享挂载根目录下的相对媒体路径
	FileSize         int64  `json:"file_size"`
	ShareCode        string `json:"share_code"`
	ShareReceiveCode string `json:"share_receive_code"`
}

// ShareMounter 实现 115 分享不落盘直挂 STRM（写入 share_code/share_receive_code 并标记 MediaInfo pending 待 P2 探测）。
type ShareMounter struct {
	writer *Writer
	store  domain.StrmMetaStore
}

func NewShareMounter(writer *Writer, store domain.StrmMetaStore) *ShareMounter {
	return &ShareMounter{writer: writer, store: store}
}

func (m *ShareMounter) MountFiles(ctx context.Context, mountPrefix string, storageSlug string, files []ShareMountFile) ([]WriteResult, error) {
	if storageSlug == "" {
		storageSlug = "u115"
	}
	var results []WriteResult
	for _, f := range files {
		if f.ShareCode == "" || f.RemoteFileID == "" || f.RelPath == "" {
			continue
		}
		rawRel := path.Join(strings.Trim(mountPrefix, "/"), strings.TrimPrefix(f.RelPath, "/"))
		mediaRel, err := domain.NewMediaRelPath(rawRel)
		if err != nil {
			return results, err
		}
		// 虚拟云路径（绝非 HTTP URL），满足 strm_record.cloud_path 强断言
		virtualCloudPath := "/share/" + f.ShareCode + "/" + strings.TrimPrefix(f.RelPath, "/")
		res, err := m.writer.WriteAtomic(ctx, WriteInput{
			MediaRelPath:     mediaRel,
			StorageSlug:      storageSlug,
			RemoteFileID:     f.RemoteFileID,
			ShareCode:        f.ShareCode,
			ShareReceiveCode: f.ShareReceiveCode,
			CloudPath:        virtualCloudPath,
			FileSize:         f.FileSize,
			Source:           "share_mount",
			CloudUploaded:    true,
		})
		if err != nil {
			return results, err
		}
		if m.store != nil {
			_ = m.store.UpsertStrmMediaInfo(ctx, &domain.StrmMediaInfo{
				StorageSlug:  storageSlug,
				MediaKey:     "share:" + f.ShareCode + ":" + f.RemoteFileID,
				MediaRelPath: mediaRel.String(),
				FileSize:     f.FileSize,
				ProbedSource: "cloud_head",
				ProbeStatus:  "pending",
				UpdatedAt:    time.Now(),
			})
		}
		results = append(results, *res)
	}
	return results, nil
}

// ============================
// StrmPlayHealth 播放故障自愈
// ============================

// PlayHealResult 描述一次播放故障自愈结果。
type PlayHealResult struct {
	StrmPath    string `json:"strm_path"`
	Action      string `json:"action"` // healthy | refreshed_pickcode | dead_link | skipped
	NewPickCode string `json:"new_pick_code,omitempty"`
}

// PlayHealthMonitor 实现 StrmPlayHealth 播放故障追踪与自动重刷 pick_code / 重建 .strm 自愈。
type PlayHealthMonitor struct {
	writer        *Writer
	store         domain.StrmMetaStore
	checker       CloudExistenceChecker
	failThreshold int
	logger        *slog.Logger

	mu          sync.Mutex
	consecutive map[string]int
}

// SetLogger 注入 STRM 播放自愈结构化日志记录器。
func (h *PlayHealthMonitor) SetLogger(l *slog.Logger) {
	if h != nil {
		h.logger = l
	}
}

func NewPlayHealthMonitor(writer *Writer, store domain.StrmMetaStore, checker CloudExistenceChecker, failThreshold int) *PlayHealthMonitor {
	if failThreshold <= 0 {
		failThreshold = 2
	}
	return &PlayHealthMonitor{
		writer:        writer,
		store:         store,
		checker:       checker,
		failThreshold: failThreshold,
		consecutive:   make(map[string]int),
	}
}

// ReportOutcome 记录播放成功/失败；连续失败达阈值时自动执行重刷 pick_code 并原子重建 .strm。
func (h *PlayHealthMonitor) ReportOutcome(ctx context.Context, strmPath string, ok bool) (*PlayHealResult, error) {
	if h.store != nil && strmPath != "" {
		_ = h.store.RecordStrmPlayOutcome(ctx, strmPath, ok)
	}
	if ok {
		h.mu.Lock()
		delete(h.consecutive, strmPath)
		h.mu.Unlock()
		return &PlayHealResult{StrmPath: strmPath, Action: "healthy"}, nil
	}

	h.mu.Lock()
	h.consecutive[strmPath]++
	fails := h.consecutive[strmPath]
	h.mu.Unlock()

	if fails < h.failThreshold {
		if h.logger != nil {
			h.logger.DebugContext(ctx, "记录 STRM 播放失败（未达自愈阈值）",
				"strm_path", strmPath, "fails", fails, "threshold", h.failThreshold)
		}
		return &PlayHealResult{StrmPath: strmPath, Action: "skipped"}, nil
	}
	return h.Heal(ctx, strmPath)
}

// Heal 主动核验并尝试自愈指定 .strm 的 pick_code 或重建 .strm 文件。
func (h *PlayHealthMonitor) Heal(ctx context.Context, strmPath string) (*PlayHealResult, error) {
	startAt := time.Now()
	if h.store == nil || h.checker == nil {
		return nil, errors.New("strm: PlayHealthMonitor 缺少 store 或 checker")
	}
	rec, err := h.store.GetStrmByPath(ctx, strmPath)
	if err != nil || rec == nil {
		return nil, ErrStrmRecordNotFound
	}
	exists, newPickCode, err := h.checker(ctx, rec)
	if err != nil {
		if h.logger != nil {
			h.logger.WarnContext(ctx, fmt.Sprintf("STRM 播放自愈云端核验失败：%s", filepath.Base(strmPath)),
				"action", "heal_error", "strm_path", strmPath, "span_ms", time.Since(startAt).Milliseconds(), "error", err.Error())
		}
		return nil, err
	}
	if !exists {
		if h.logger != nil {
			h.logger.WarnContext(ctx, fmt.Sprintf("STRM 播放自愈判定远端死链：%s", filepath.Base(strmPath)),
				"action", "dead_link", "strm_path", strmPath, "cloud_path", rec.CloudPath, "span_ms", time.Since(startAt).Milliseconds())
		}
		return &PlayHealResult{StrmPath: strmPath, Action: "dead_link"}, nil
	}
	if newPickCode != "" && newPickCode != rec.PickCode {
		mediaRel, err := domain.NewMediaRelPath(rec.MediaRelPath)
		if err != nil {
			return nil, err
		}
		_, err = h.writer.WriteAtomic(ctx, WriteInput{
			MediaRelPath:     mediaRel,
			TargetStrmPath:   rec.StrmPath,
			StorageSlug:      rec.StorageSlug,
			RemoteFileID:     rec.RemoteFileID,
			PickCode:         newPickCode,
			ShareCode:        rec.ShareCode,
			ShareReceiveCode: rec.ShareReceiveCode,
			CloudPath:        rec.CloudPath,
			FileSize:         rec.FileSize,
			SHA1:             rec.SHA1,
			Source:           rec.Source,
			TransferID:       rec.TransferID,
			CloudUploaded:    rec.CloudUploaded,
		})
		if err != nil {
			if h.logger != nil {
				h.logger.WarnContext(ctx, fmt.Sprintf("STRM 播放自愈重建文件失败：%s", filepath.Base(strmPath)),
					"action", "heal_write_failed", "strm_path", strmPath, "error", err.Error())
			}
			return nil, err
		}
		h.mu.Lock()
		delete(h.consecutive, strmPath)
		h.mu.Unlock()
		if h.logger != nil {
			h.logger.InfoContext(ctx, fmt.Sprintf("STRM 播放自愈成功：已重刷 pick_code 并原子重建 %s", filepath.Base(strmPath)),
				"action", "refreshed_pickcode", "strm_path", strmPath, "pick_code", newPickCode,
				"span_ms", time.Since(startAt).Milliseconds())
		}
		return &PlayHealResult{
			StrmPath:    strmPath,
			Action:      "refreshed_pickcode",
			NewPickCode: newPickCode,
		}, nil
	}
	return &PlayHealResult{StrmPath: strmPath, Action: "healthy"}, nil
}
