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
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

// SyncMapping 描述一条「115 云端目录 ↔ 本地 STRM 目录」的同步映射规则。
// Source="directory" 表示自动从「目录设置 Directories」中目标存储为 115 的规则继承；
// Source="custom" 表示用户在 STRM 维护面板额外补充的纯云盘监控目录。
type SyncMapping struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Source        string `json:"source"` // directory | custom
	StorageSlug   string `json:"storage_slug"`
	CloudDir      string `json:"cloud_dir"`
	StrmDir       string `json:"strm_dir"`
	Enabled       bool   `json:"enabled"`
	AutoSync      bool   `json:"auto_sync"`
	DirectoryName string `json:"directory_name,omitempty"`
}

// CloudEntry 表示从网盘目录列举出的单个文件或目录元数据（L2 窄 DTO，不耦合具体云盘 SDK）。
type CloudEntry struct {
	FileID     string
	ParentCID  string
	Name       string
	Path       string
	PickCode   string
	SHA1       string
	Size       int64
	IsDir      bool
	ModifyTime int64
}

// CloudDirLister 列举云端指定目录的直接子项（由 L4 注入 cloud115.Client.ListDir(QoSP2Backfill)）。
type CloudDirLister func(ctx context.Context, storageSlug, cid, cloudPath string) ([]CloudEntry, error)

// CloudPathResolver 解析云端路径对应的目录 CID（由 L4 注入 cloud115.Client.GetItemStrict）。
type CloudPathResolver func(ctx context.Context, storageSlug, cloudPath string) (cid string, err error)

// CloudCacheRecorder 将扫描到的云端目录树节点回写至本地 cloud_file_cache。
type CloudCacheRecorder func(ctx context.Context, storageSlug string, entry CloudEntry)

// GenerateMode 定义 STRM 扫描生成器的覆盖与清理行为。
type GenerateMode string

const (
	GenerateModeIncremental GenerateMode = "incremental" // 仅补齐新增/变更，未变保留 mtime
	GenerateModeOverwrite   GenerateMode = "overwrite"   // 强制覆写全部目标 .strm
	GenerateModeSyncClean   GenerateMode = "sync_clean"  // 补齐新增/变更 + 安全清理目标目录内多余孤儿 .strm
)

// GenerateRequest 表示一次单目录或多映射全量 STRM 扫描生成请求。
type GenerateRequest struct {
	Mappings           []SyncMapping `json:"mappings"`
	Mode               GenerateMode  `json:"mode"` // incremental | overwrite | sync_clean
	BDMVMainStreamStrm bool          `json:"bdmv_main_stream_strm"`
	StagingPrefixes    []string      `json:"staging_prefixes,omitempty"`
}

// GenerateStatus 描述当前/最近一次 STRM 生成任务的实时进度快照。
type GenerateStatus struct {
	Running        bool      `json:"running"`
	Mode           string    `json:"mode"`
	CurrentDir     string    `json:"current_dir,omitempty"`
	MappingsTotal  int       `json:"mappings_total"`
	MappingsDone   int       `json:"mappings_done"`
	ScannedDirs    int       `json:"scanned_dirs"`
	ScannedFiles   int       `json:"scanned_files"`
	Created        int       `json:"created"`
	Updated        int       `json:"updated"`
	Unchanged      int       `json:"unchanged"`
	SkippedBDMV    int       `json:"skipped_bdmv"`
	SkippedStaging int       `json:"skipped_staging"`
	CleanedOrphans int       `json:"cleaned_orphans"`
	Errors         int       `json:"errors"`
	LastError      string    `json:"last_error,omitempty"`
	StartedAt      time.Time `json:"started_at,omitempty"`
	FinishedAt     time.Time `json:"finished_at,omitempty"`
}

// SupportedStrmVideoExts 定义生成 .strm 所识别的视频扩展名集合（不含 .iso 与原盘碎片单独盲扫）。
var SupportedStrmVideoExts = map[string]bool{
	".mkv": true, ".mp4": true, ".ts": true, ".m2ts": true,
	".avi": true, ".mov": true, ".wmv": true, ".flv": true,
	".rmvb": true, ".webm": true, ".m4v": true, ".mpg": true, ".mpeg": true,
}

// IsSupportedStrmVideoExt 判断文件名或扩展名是否属于可生成 STRM 的视频格式。
func IsSupportedStrmVideoExt(nameOrExt string) bool {
	ext := strings.ToLower(strings.TrimSpace(path.Ext(nameOrExt)))
	if ext == "" {
		ext = strings.ToLower(strings.TrimSpace(nameOrExt))
	}
	return SupportedStrmVideoExts[ext]
}

// IsStagingCloudPath 判断云端路径是否位于中转目录黑名单（禁止生成死链 STRM）。
func IsStagingCloudPath(cloudPath string, customPrefixes []string) bool {
	prefixes := customPrefixes
	if len(prefixes) == 0 {
		prefixes = []string{"/BT", "/AnimeBT", "/Offline", "/云下载"}
	}
	clean := path.Clean("/" + strings.TrimLeft(strings.ReplaceAll(strings.TrimSpace(cloudPath), `\`, "/"), "/"))
	for _, p := range prefixes {
		np := path.Clean("/" + strings.TrimLeft(strings.TrimSpace(p), "/"))
		if np == "/" {
			continue
		}
		if clean == np || strings.HasPrefix(clean, np+"/") {
			return true
		}
	}
	return false
}

// MatchMappingForCloudPath 在启用映射中按最长 CloudDir 前缀匹配，推导对应的本地 .strm 绝对路径与 MediaRelPath。
func MatchMappingForCloudPath(cloudPath string, mappings []SyncMapping, fallbackProjector domain.PathProjector) (strmPath string, rel domain.MediaRelPath, mapping *SyncMapping, ok bool) {
	normCloud := path.Clean("/" + strings.TrimLeft(strings.ReplaceAll(strings.TrimSpace(cloudPath), `\`, "/"), "/"))
	if normCloud == "/" {
		return "", "", nil, false
	}
	var best *SyncMapping
	bestLen := -1
	for i := range mappings {
		m := &mappings[i]
		if !m.Enabled {
			continue
		}
		cDir := path.Clean("/" + strings.TrimLeft(strings.TrimSpace(m.CloudDir), "/"))
		if cDir == "/" {
			if bestLen < 1 {
				best = m
				bestLen = 1
			}
			continue
		}
		if normCloud == cDir || strings.HasPrefix(normCloud, cDir+"/") {
			if len(cDir) > bestLen {
				best = m
				bestLen = len(cDir)
			}
		}
	}
	if best == nil {
		return "", "", nil, false
	}
	cDir := path.Clean("/" + strings.TrimLeft(strings.TrimSpace(best.CloudDir), "/"))
	var subRel string
	if cDir == "/" {
		subRel = strings.TrimLeft(normCloud, "/")
	} else {
		subRel = strings.TrimLeft(strings.TrimPrefix(normCloud, cDir), "/")
	}
	if subRel == "" {
		return "", "", best, false
	}
	// MediaRelPath 优先相对于全局 CloudRoot，避免不同子映射产生重名 relPath；回退为 subRel
	mediaRelStr := subRel
	if globalRel, err := fallbackProjector.FromCloud(normCloud); err == nil && globalRel != "" {
		mediaRelStr = globalRel.String()
	}
	mediaRel, err := domain.NewMediaRelPath(mediaRelStr)
	if err != nil {
		return "", "", best, false
	}
	subMediaRel, err := domain.NewMediaRelPath(subRel)
	if err != nil {
		return "", "", best, false
	}
	strmDir := strings.TrimSpace(best.StrmDir)
	if strmDir == "" {
		strmDir = fallbackProjector.StrmRoot
	}
	targetStrm := filepath.Join(strmDir, filepath.FromSlash(subMediaRel.WithStrmExt().String()))
	return targetStrm, mediaRel, best, true
}

// Generator 负责对 115 等云端目录执行 P2 限速 BFS 扫描生成与同步清理 STRM，支持实时进度查询与取消。
type Generator struct {
	writer        *Writer
	store         domain.StrmMetaStore
	lister        CloudDirLister
	resolver      CloudPathResolver
	cacheRecorder CloudCacheRecorder
	logger        *slog.Logger

	mu     sync.RWMutex
	status GenerateStatus
	cancel context.CancelFunc
}

func NewGenerator(writer *Writer, store domain.StrmMetaStore, lister CloudDirLister, resolver CloudPathResolver, cacheRecorder CloudCacheRecorder, logger *slog.Logger) *Generator {
	return &Generator{
		writer:        writer,
		store:         store,
		lister:        lister,
		resolver:      resolver,
		cacheRecorder: cacheRecorder,
		logger:        logger,
	}
}

// Status 返回当前或最近一次 STRM 生成任务的实时进度快照。
func (g *Generator) Status() GenerateStatus {
	if g == nil {
		return GenerateStatus{}
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.status
}

// Cancel 请求取消正在运行中的 STRM 扫描生成任务。
func (g *Generator) Cancel() bool {
	if g == nil {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.status.Running || g.cancel == nil {
		return false
	}
	g.cancel()
	return true
}

// StartAsync 在后台启动一次全量/单目录 STRM 生成任务（若已有任务在跑则返回错误）。
func (g *Generator) StartAsync(parentCtx context.Context, req GenerateRequest) (GenerateStatus, error) {
	if g == nil || g.writer == nil || g.lister == nil {
		return GenerateStatus{}, errors.New("STRM 生成器未初始化")
	}
	if len(req.Mappings) == 0 {
		return GenerateStatus{}, errors.New("缺少待扫描的云端目录映射")
	}
	mode := req.Mode
	if mode == "" {
		mode = GenerateModeIncremental
	}

	g.mu.Lock()
	if g.status.Running {
		st := g.status
		g.mu.Unlock()
		return st, errors.New("已有 STRM 生成任务正在运行中")
	}
	runCtx, cancel := context.WithCancel(context.WithoutCancel(parentCtx))
	g.cancel = cancel
	g.status = GenerateStatus{
		Running:       true,
		Mode:          string(mode),
		MappingsTotal: len(req.Mappings),
		StartedAt:     time.Now(),
	}
	snap := g.status
	g.mu.Unlock()

	go func() {
		defer cancel()
		_ = g.runLoop(runCtx, req, mode)
	}()
	return snap, nil
}

// RunSync 同步执行一次 STRM 生成（便于单测与 CLI/同步调用）。
func (g *Generator) RunSync(ctx context.Context, req GenerateRequest) (GenerateStatus, error) {
	if g == nil || g.writer == nil || g.lister == nil {
		return GenerateStatus{}, errors.New("STRM 生成器未初始化")
	}
	if len(req.Mappings) == 0 {
		return GenerateStatus{}, errors.New("缺少待扫描的云端目录映射")
	}
	mode := req.Mode
	if mode == "" {
		mode = GenerateModeIncremental
	}
	g.mu.Lock()
	if g.status.Running {
		st := g.status
		g.mu.Unlock()
		return st, errors.New("已有 STRM 生成任务正在运行中")
	}
	runCtx, cancel := context.WithCancel(ctx)
	g.cancel = cancel
	g.status = GenerateStatus{
		Running:       true,
		Mode:          string(mode),
		MappingsTotal: len(req.Mappings),
		StartedAt:     time.Now(),
	}
	g.mu.Unlock()
	defer cancel()

	err := g.runLoop(runCtx, req, mode)
	return g.Status(), err
}

func (g *Generator) runLoop(ctx context.Context, req GenerateRequest, mode GenerateMode) error {
	var firstErr error
	defer func() {
		g.mu.Lock()
		g.status.Running = false
		g.status.CurrentDir = ""
		g.status.FinishedAt = time.Now()
		g.cancel = nil
		st := g.status
		g.mu.Unlock()
		if g.logger != nil {
			g.logger.InfoContext(ctx, fmt.Sprintf("STRM 扫描生成结束（%s）：新建 %d / 更新 %d / 未变 %d / 跳过BDMV %d / 清理孤儿 %d / 错误 %d",
				st.Mode, st.Created, st.Updated, st.Unchanged, st.SkippedBDMV, st.CleanedOrphans, st.Errors),
				"mode", st.Mode, "created", st.Created, "updated", st.Updated, "unchanged", st.Unchanged,
				"skipped_bdmv", st.SkippedBDMV, "cleaned_orphans", st.CleanedOrphans, "errors", st.Errors)
		}
	}()

	for _, m := range req.Mappings {
		if err := ctx.Err(); err != nil {
			firstErr = err
			g.recordError(err)
			return err
		}
		if err := g.scanSingleMapping(ctx, m, mode, req.BDMVMainStreamStrm, req.StagingPrefixes); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			g.recordError(err)
		}
		g.mu.Lock()
		g.status.MappingsDone++
		g.mu.Unlock()
	}
	return firstErr
}

func (g *Generator) recordError(err error) {
	if err == nil {
		return
	}
	g.mu.Lock()
	g.status.Errors++
	g.status.LastError = err.Error()
	g.mu.Unlock()
}

func (g *Generator) scanSingleMapping(ctx context.Context, m SyncMapping, mode GenerateMode, bdmvMainStream bool, stagingPrefixes []string) error {
	slug := strings.TrimSpace(m.StorageSlug)
	if slug == "" {
		slug = "u115"
	}
	cloudRoot := path.Clean("/" + strings.TrimLeft(strings.TrimSpace(m.CloudDir), "/"))
	strmRoot := strings.TrimSpace(m.StrmDir)
	if strmRoot == "" {
		strmRoot = g.writer.Projector().StrmRoot
	}
	if strmRoot == "" {
		return errors.New("缺少本地 STRM 输出目录")
	}
	if IsStagingCloudPath(cloudRoot, stagingPrefixes) {
		g.mu.Lock()
		g.status.SkippedStaging++
		g.mu.Unlock()
		return nil
	}

	rootCID := "0"
	if cloudRoot != "/" && g.resolver != nil {
		cid, err := g.resolver(ctx, slug, cloudRoot)
		if err != nil {
			return fmt.Errorf("解析云端目录失败(%s): %w", cloudRoot, err)
		}
		if cid != "" {
			rootCID = cid
		}
	}

	type dirTask struct {
		cid       string
		cloudPath string
	}
	queue := []dirTask{{cid: rootCID, cloudPath: cloudRoot}}
	generatedStrms := make(map[string]bool)
	proj := g.writer.Projector()

	for len(queue) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		cur := queue[0]
		queue = queue[1:]

		if cur.cloudPath != cloudRoot && IsStagingCloudPath(cur.cloudPath, stagingPrefixes) {
			g.mu.Lock()
			g.status.SkippedStaging++
			g.mu.Unlock()
			continue
		}

		g.mu.Lock()
		g.status.CurrentDir = cur.cloudPath
		g.status.ScannedDirs++
		g.mu.Unlock()

		children, err := g.lister(ctx, slug, cur.cid, cur.cloudPath)
		if err != nil {
			g.recordError(fmt.Errorf("列举云端目录失败(%s): %w", cur.cloudPath, err))
			continue
		}

		// 检查当前目录是否为蓝光 BDMV 原盘根目录（直接包含 BDMV 子目录）
		var bdmvEntry *CloudEntry
		for i := range children {
			ch := &children[i]
			if ch.Path == "" {
				ch.Path = path.Join(cur.cloudPath, ch.Name)
			}
			if g.cacheRecorder != nil {
				g.cacheRecorder(ctx, slug, *ch)
			}
			if ch.IsDir && strings.EqualFold(ch.Name, "BDMV") {
				bdmvEntry = ch
			}
		}

		if bdmvEntry != nil {
			// BDMV 原盘目录保护：绝不把 BDMV/STREAM/ 下的几十个零碎 .m2ts 全部拆成垃圾 STRM！
			if !bdmvMainStream {
				g.mu.Lock()
				g.status.SkippedBDMV++
				g.mu.Unlock()
				continue
			}
			if strmOut := g.tryGenerateSingleMainBDMVStrm(ctx, slug, cur.cloudPath, *bdmvEntry, cloudRoot, strmRoot, proj, mode); strmOut != "" {
				generatedStrms[filepath.Clean(strmOut)] = true
			} else {
				g.mu.Lock()
				g.status.SkippedBDMV++
				g.mu.Unlock()
			}
			continue
		}

		for _, ch := range children {
			if ch.IsDir {
				if strings.HasPrefix(ch.Name, ".") {
					continue
				}
				queue = append(queue, dirTask{cid: ch.FileID, cloudPath: ch.Path})
				continue
			}
			g.mu.Lock()
			g.status.ScannedFiles++
			g.mu.Unlock()

			if strings.HasPrefix(ch.Name, ".") || !IsSupportedStrmVideoExt(ch.Name) {
				continue
			}
			strmOut, werr := g.writeEntryStrm(ctx, slug, ch, cloudRoot, strmRoot, proj, mode, "")
			if werr != nil {
				g.recordError(werr)
				continue
			}
			generatedStrms[filepath.Clean(strmOut)] = true
		}
	}

	// sync_clean 模式：清理本地目标目录中本次扫描未命中的孤儿 .strm（严格保护 .ass/.srt/.nfo/-mediainfo.json）
	if mode == GenerateModeSyncClean {
		_ = filepath.WalkDir(strmRoot, func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil || d.IsDir() {
				return nil
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if IsProtectedCompanionPath(p) || !strings.HasSuffix(strings.ToLower(p), ".strm") {
				return nil
			}
			if !generatedStrms[filepath.Clean(p)] {
				if err := g.writer.SafeDeleteStrm(ctx, p); err == nil {
					g.mu.Lock()
					g.status.CleanedOrphans++
					g.mu.Unlock()
				}
			}
			return nil
		})
	}
	return nil
}

// tryGenerateSingleMainBDMVStrm 仅在开启 BDMVMainStreamStrm 时，从 BDMV/STREAM 中检查是否为单段未切分主正片（占比 >= 70%），
// 满足条件则以原盘目录名生成 1 个整洁 .strm；否则跳过以防无缝分支/多集盘播放残缺。
func (g *Generator) tryGenerateSingleMainBDMVStrm(
	ctx context.Context,
	slug, discCloudDir string,
	bdmvDir CloudEntry,
	cloudRoot, strmRoot string,
	proj domain.PathProjector,
	mode GenerateMode,
) string {
	bdmvChildren, err := g.lister(ctx, slug, bdmvDir.FileID, bdmvDir.Path)
	if err != nil {
		return ""
	}
	var streamDir *CloudEntry
	for i := range bdmvChildren {
		if bdmvChildren[i].IsDir && strings.EqualFold(bdmvChildren[i].Name, "STREAM") {
			if bdmvChildren[i].Path == "" {
				bdmvChildren[i].Path = path.Join(bdmvDir.Path, bdmvChildren[i].Name)
			}
			streamDir = &bdmvChildren[i]
			break
		}
	}
	if streamDir == nil {
		return ""
	}
	streams, err := g.lister(ctx, slug, streamDir.FileID, streamDir.Path)
	if err != nil || len(streams) == 0 {
		return ""
	}
	var (
		cands      []CloudEntry
		totalBytes int64
	)
	for _, s := range streams {
		if s.IsDir || !strings.EqualFold(path.Ext(s.Name), ".m2ts") {
			continue
		}
		if s.Path == "" {
			s.Path = path.Join(streamDir.Path, s.Name)
		}
		cands = append(cands, s)
		totalBytes += s.Size
	}
	if len(cands) == 0 {
		return ""
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].Size != cands[j].Size {
			return cands[i].Size > cands[j].Size
		}
		return cands[i].Name < cands[j].Name
	})
	mainFile := cands[0]
	// 无缝分支多段拼接原盘或剧集多集单碟通常最大流占比远低于 70%，跳过避免缺段播放
	if totalBytes > 0 && len(cands) > 1 && mainFile.Size*100/totalBytes < 70 {
		return ""
	}
	discName := path.Base(discCloudDir)
	if discName == "" || discName == "." || discName == "/" {
		return ""
	}
	virtualSub := strings.TrimLeft(strings.TrimPrefix(discCloudDir, cloudRoot), "/")
	if virtualSub == "" {
		virtualSub = discName
	}
	overrideRel := path.Clean(virtualSub + "/" + discName + ".m2ts")
	out, werr := g.writeEntryStrm(ctx, slug, mainFile, cloudRoot, strmRoot, proj, mode, overrideRel)
	if werr != nil {
		return ""
	}
	return out
}

func (g *Generator) writeEntryStrm(
	ctx context.Context,
	slug string,
	ch CloudEntry,
	cloudRoot, strmRoot string,
	proj domain.PathProjector,
	mode GenerateMode,
	overrideSubRel string,
) (string, error) {
	subRel := overrideSubRel
	if subRel == "" {
		if cloudRoot == "/" {
			subRel = strings.TrimLeft(ch.Path, "/")
		} else {
			subRel = strings.TrimLeft(strings.TrimPrefix(ch.Path, cloudRoot), "/")
		}
	}
	subMediaRel, err := domain.NewMediaRelPath(subRel)
	if err != nil {
		return "", err
	}
	mediaRelStr := subMediaRel.String()
	if overrideSubRel == "" {
		if globalRel, gerr := proj.FromCloud(ch.Path); gerr == nil && globalRel != "" {
			mediaRelStr = globalRel.String()
		}
	}
	mediaRel, err := domain.NewMediaRelPath(mediaRelStr)
	if err != nil {
		return "", err
	}
	targetStrm := filepath.Join(strmRoot, filepath.FromSlash(subMediaRel.WithStrmExt().String()))
	_, existedBefore := os.Stat(targetStrm)

	res, err := g.writer.WriteAtomic(ctx, WriteInput{
		MediaRelPath:   mediaRel,
		TargetStrmPath: targetStrm,
		StorageSlug:    slug,
		RemoteFileID:   ch.FileID,
		PickCode:       ch.PickCode,
		CloudPath:      ch.Path,
		FileSize:       ch.Size,
		SHA1:           ch.SHA1,
		Source:         "full_scan",
		CloudUploaded:  true,
		ForceOverwrite: mode == GenerateModeOverwrite,
	})
	if err != nil {
		return "", err
	}

	g.mu.Lock()
	if res.Unchanged {
		g.status.Unchanged++
	} else if os.IsNotExist(existedBefore) {
		g.status.Created++
	} else {
		g.status.Updated++
	}
	g.mu.Unlock()

	// 若尚未存在 ready MediaInfo 缓存，标记 pending 待 P2 后台探测队列补全
	if g.store != nil {
		mediaKey := MediaKeyForRecord(&domain.StrmRecord{
			StorageSlug:  slug,
			PickCode:     ch.PickCode,
			RemoteFileID: ch.FileID,
			CloudPath:    ch.Path,
			MediaRelPath: mediaRel.String(),
		})
		existingMI, _ := g.store.GetStrmMediaInfo(ctx, slug, mediaKey)
		if existingMI == nil || existingMI.ProbeStatus != "ready" {
			_ = g.store.UpsertStrmMediaInfo(ctx, &domain.StrmMediaInfo{
				StorageSlug:  slug,
				MediaKey:     mediaKey,
				MediaRelPath: mediaRel.String(),
				PickCode:     ch.PickCode,
				FileSize:     ch.Size,
				ProbedSource: "cloud_head",
				ProbeStatus:  "pending",
				UpdatedAt:    time.Now(),
			})
		}
	}
	return res.StrmPath, nil
}
