// Package strm 实现 MoviePilot-Neo-Go 原子 .strm 读写、本地 5ms MediaInfo 探测与 zstd 压缩持久化、
// P2 后台云端补全、12 子库分区死链审计（StrmAudit）、ShareMount 分享直挂、
// StrmPlayHealth 播放故障自愈与通用 /redirect 302（支持 +/& 双候选无损解码）。
// 本包位于 L2，仅依赖 L0 internal/domain 窄接口，严禁导入其他 L2 兄弟包。
package strm

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

var (
	ErrProtectedCompanion = errors.New("strm: 禁止删除受保护的伴生文件，仅允许操作 .strm 文件")
	ErrInvalidRedirectReq = errors.New("strm: 缺少有效的 pick_code / path / share_code 参数")
	ErrInvalidSignature   = errors.New("strm: 重定向签名校验失败")
	ErrStrmRecordNotFound = errors.New("strm: 未找到对应的 STRM 索引记录")
)

// ProtectedCompanionExts 列出同级目录下严禁被 STRM 清理逻辑误删的伴生文件扩展名与后缀。
var ProtectedCompanionExts = map[string]bool{
	".ass": true, ".srt": true, ".ssa": true, ".sub": true, ".idx": true,
	".vtt": true, ".sup": true, ".nfo": true, ".jpg": true, ".jpeg": true,
	".png": true, ".webp": true, ".tbn": true, ".svg": true, ".json": true,
}

// IsProtectedCompanionPath 判断目标路径是否属于受保护的伴生字幕/元数据/海报文件。
func IsProtectedCompanionPath(p string) bool {
	lower := strings.ToLower(strings.TrimSpace(p))
	if strings.HasSuffix(lower, "-mediainfo.json") {
		return true
	}
	ext := filepath.Ext(lower)
	if ext == ".strm" {
		return false
	}
	return ProtectedCompanionExts[ext]
}

// WriterConfig 配置原子 .strm 写入器。
type WriterConfig struct {
	Projector       domain.PathProjector
	RedirectBaseURL string // 完整可达 HTTP 基址，如 "http://192.168.2.110:3801/redirect"
	URLTemplate     string // 可选自定义 STRM URL 模板（支持 {{filename}}/{{pick_code}}/{{path}}/{{storage}}/{{sig}}）
	SigningSecret   string // 可选 HMAC 签名密钥，留空不附加 sig
	ServerName      string // 可选默认刷新媒体服名称
	Store           domain.StrmMetaStore
	Refresher       domain.MediaServerRefresher
	Publisher       domain.EventPublisher
	Logger          *slog.Logger
}

// WriteInput 表示一次原子写 .strm 与落盘 strm_record 的输入参数。
type WriteInput struct {
	MediaRelPath     domain.MediaRelPath
	TargetStrmPath   string // 可选：多目录映射场景直接指定本地 .strm 输出路径，留空使用 Projector.StrmPath
	StorageSlug      string
	RemoteFileID     string
	PickCode         string
	ShareCode        string
	ShareReceiveCode string
	CloudPath        string // 若留空则经 PathProjector.CloudPath 推导；强断言绝非 HTTP URL
	FileSize         int64
	SHA1             string
	Source           string // organize | life_event | share_mount | full_scan
	TransferID       *int64
	CloudUploaded    bool
	ForceOverwrite   bool // true 时即使内容一致也重新写入
	MediaType        domain.MediaType
}

// WriteResult 返回本次原子写入结果。
type WriteResult struct {
	StrmPath  string `json:"strm_path"`
	Content   string `json:"content"`
	Unchanged bool   `json:"unchanged"` // 内容未变，已保留原 mtime
}

// Writer 负责基于单一真相源 domain.PathProjector 原子生成、更新与安全清理 .strm 文件。
type Writer struct {
	mu  sync.RWMutex
	cfg WriterConfig
}

func NewWriter(cfg WriterConfig) *Writer {
	if cfg.RedirectBaseURL == "" {
		cfg.RedirectBaseURL = "/redirect"
	}
	return &Writer{cfg: cfg}
}

// SetLogger 注入 STRM 写入器结构化日志记录器。
func (w *Writer) SetLogger(l *slog.Logger) {
	if w != nil {
		w.mu.Lock()
		w.cfg.Logger = l
		w.mu.Unlock()
	}
}

// UpdateConfig 线程安全热更新 STRM 投影器、完整可达 RedirectBaseURL 与自定义 URL 模板。
func (w *Writer) UpdateConfig(projector domain.PathProjector, redirectBaseURL, urlTemplate string) {
	if w == nil {
		return
	}
	w.mu.Lock()
	if strings.TrimSpace(projector.LocalRoot) != "" {
		w.cfg.Projector.LocalRoot = projector.LocalRoot
	}
	if strings.TrimSpace(projector.CloudRoot) != "" {
		w.cfg.Projector.CloudRoot = projector.CloudRoot
	}
	if strings.TrimSpace(projector.StrmRoot) != "" {
		w.cfg.Projector.StrmRoot = projector.StrmRoot
	}
	if strings.TrimSpace(redirectBaseURL) != "" {
		w.cfg.RedirectBaseURL = strings.TrimSpace(redirectBaseURL)
	}
	w.cfg.URLTemplate = strings.TrimSpace(urlTemplate)
	w.mu.Unlock()
}

// Projector 返回当前生效的路径投影器快照。
func (w *Writer) Projector() domain.PathProjector {
	if w == nil {
		return domain.PathProjector{}
	}
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.cfg.Projector
}

// RedirectBaseURL 返回当前生效的重定向基址。
func (w *Writer) RedirectBaseURL() string {
	if w == nil {
		return ""
	}
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.cfg.RedirectBaseURL
}

// BuildRedirectURL 生成标准 .strm 完整可达 HTTP 重定向 URL，并在路径末尾携带安全编码后的文件名（便于 Emby/Infuse/VidHub 识别容器与匹配外挂字幕）。
func (w *Writer) BuildRedirectURL(in WriteInput) string {
	w.mu.RLock()
	base := strings.TrimRight(strings.TrimSpace(w.cfg.RedirectBaseURL), "/")
	tpl := strings.TrimSpace(w.cfg.URLTemplate)
	secret := w.cfg.SigningSecret
	w.mu.RUnlock()

	if base == "" {
		base = "/redirect"
	}
	slug := strings.TrimSpace(in.StorageSlug)
	if slug == "" {
		slug = "u115"
	}
	fileName := strings.TrimSpace(in.MediaRelPath.Base())
	if (fileName == "" || fileName == ".") && strings.TrimSpace(in.CloudPath) != "" {
		fileName = strings.TrimSpace(path.Base(in.CloudPath))
	}
	sigFileID := ""
	if in.ShareCode != "" {
		sigFileID = in.RemoteFileID
	} else if strings.Contains(tpl, "{{") && strings.Contains(tpl, "{{file_id}}") {
		sigFileID = in.RemoteFileID
	}
	sig := ""
	if secret != "" {
		sig = SignRedirectParams(secret, slug, in.PickCode, in.ShareCode, sigFileID, in.MediaRelPath.String())
	}

	// 支持用户在设置页配置的自定义模板（含 {{...}} 占位符）或完整自定义基址前缀
	if tpl != "" {
		if strings.Contains(tpl, "{{") {
			out := tpl
			replacements := map[string]string{
				"{{filename}}":     url.PathEscape(fileName),
				"{{raw_filename}}": fileName,
				"{{storage}}":      url.QueryEscape(slug),
				"{{pick_code}}":    url.QueryEscape(in.PickCode),
				"{{share_code}}":   url.QueryEscape(in.ShareCode),
				"{{receive_code}}": url.QueryEscape(in.ShareReceiveCode),
				"{{file_id}}":      url.QueryEscape(in.RemoteFileID),
				"{{path}}":         url.QueryEscape(in.MediaRelPath.String()),
				"{{cloud_path}}":   url.QueryEscape(in.CloudPath),
				"{{sig}}":          url.QueryEscape(sig),
			}
			for k, v := range replacements {
				out = strings.ReplaceAll(out, k, v)
			}
			if !strings.HasPrefix(strings.ToLower(out), "http://") && !strings.HasPrefix(strings.ToLower(out), "https://") {
				if origin := extractOriginPrefix(base); origin != "" {
					out = origin + "/" + strings.TrimLeft(out, "/")
				}
			}
			return out
		}
		// 仅填写了 HTTP(S) 基址前缀时直接作为 base 使用
		lowTpl := strings.ToLower(tpl)
		if strings.HasPrefix(lowTpl, "http://") || strings.HasPrefix(lowTpl, "https://") {
			base = strings.TrimRight(tpl, "/")
		}
	}

	q := url.Values{}
	q.Set("storage", slug)
	if in.PickCode != "" {
		q.Set("pick_code", in.PickCode)
	}
	if in.ShareCode != "" {
		q.Set("share_code", in.ShareCode)
		if in.ShareReceiveCode != "" {
			q.Set("receive_code", in.ShareReceiveCode)
		}
		if in.RemoteFileID != "" {
			q.Set("file_id", in.RemoteFileID)
		}
	}
	if in.MediaRelPath != "" {
		q.Set("path", in.MediaRelPath.String())
	}
	if sig != "" {
		q.Set("sig", sig)
	}
	if fileName != "" && fileName != "." && fileName != "/" {
		return base + "/" + url.PathEscape(fileName) + "?" + q.Encode()
	}
	return base + "?" + q.Encode()
}

func extractOriginPrefix(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// WriteAtomic 原子写入 .strm（tmp + fsync + rename）：
// - 若目标文件已存在且内容完全一致（非 ForceOverwrite），直接跳过写入以保留 mtime，避免触发 Emby 无效重扫；
// - 严格断言 cloud_path 绝非 HTTP URL；
// - 同步更新 strm_record 并可选触发媒体服局部刷新与事件广播。
func (w *Writer) WriteAtomic(ctx context.Context, in WriteInput) (*WriteResult, error) {
	if in.MediaRelPath == "" {
		return nil, domain.ErrInvalidMediaRelPath
	}
	w.mu.RLock()
	cfg := w.cfg
	w.mu.RUnlock()

	cloudPath := strings.TrimSpace(in.CloudPath)
	if cloudPath == "" {
		var err error
		cloudPath, err = cfg.Projector.CloudPath(in.MediaRelPath)
		if err != nil {
			return nil, err
		}
	}
	// 强断言：strm_record.cloud_path 严禁写入 HTTP/HTTPS URL
	if err := domain.AssertNotHTTPURL(cloudPath); err != nil {
		return nil, err
	}

	strmPath := strings.TrimSpace(in.TargetStrmPath)
	if strmPath == "" {
		strmPath = cfg.Projector.StrmPath(in.MediaRelPath)
	}
	if IsProtectedCompanionPath(strmPath) || !strings.HasSuffix(strings.ToLower(strmPath), ".strm") {
		return nil, ErrProtectedCompanion
	}

	content := w.BuildRedirectURL(in) + "\n"
	unchanged := false

	if !in.ForceOverwrite {
		if existing, err := os.ReadFile(strmPath); err == nil {
			if bytes.Equal(existing, []byte(content)) {
				unchanged = true
			}
		}
	}

	if !unchanged {
		if err := atomicWriteFile(strmPath, []byte(content), 0o644); err != nil {
			if cfg.Logger != nil {
				cfg.Logger.WarnContext(ctx, "原子写入 STRM 文件失败",
					"strm_path", strmPath, "cloud_path", cloudPath, "error", err.Error())
			}
			return nil, err
		}
	}

	source := in.Source
	if source == "" {
		source = "organize"
	}
	slug := in.StorageSlug
	if slug == "" {
		slug = "u115"
	}

	rec := &domain.StrmRecord{
		StrmPath:         strmPath,
		MediaRelPath:     in.MediaRelPath.String(),
		StorageSlug:      slug,
		RemoteFileID:     in.RemoteFileID,
		PickCode:         in.PickCode,
		ShareCode:        in.ShareCode,
		ShareReceiveCode: in.ShareReceiveCode,
		CloudPath:        cloudPath,
		FileSize:         in.FileSize,
		SHA1:             in.SHA1,
		Source:           source,
		TransferID:       in.TransferID,
		CloudUploaded:    in.CloudUploaded,
		UpdatedAt:        time.Now(),
	}
	if cfg.Store != nil {
		if err := cfg.Store.UpsertStrmRecord(ctx, rec); err != nil {
			if cfg.Logger != nil {
				cfg.Logger.WarnContext(ctx, "保存 STRM 索引记录失败",
					"strm_path", strmPath, "cloud_path", cloudPath, "error", err.Error())
			}
			return nil, err
		}
	}

	if !unchanged {
		if cfg.Logger != nil {
			cfg.Logger.InfoContext(ctx, fmt.Sprintf("原子写入 STRM 完成：%s", filepath.Base(strmPath)),
				"mode", source, "storage", slug, "strm_path", strmPath, "cloud_path", cloudPath)
		}
		if cfg.Publisher != nil {
			cfg.Publisher.Publish(ctx, domain.EventStrmUpdated, rec)
		}
		if cfg.Refresher != nil {
			_ = cfg.Refresher.ScheduleRefresh(ctx, cfg.ServerName, strmPath, in.MediaType)
		}
	} else if cfg.Logger != nil {
		cfg.Logger.DebugContext(ctx, fmt.Sprintf("STRM 内容未变更，保留原文件：%s", filepath.Base(strmPath)),
			"mode", source, "strm_path", strmPath)
	}

	return &WriteResult{
		StrmPath:  strmPath,
		Content:   content,
		Unchanged: unchanged,
	}, nil
}

// MoveOrRenameStrm 在云盘文件重命名或移动后原子生成新 .strm，按需同步迁移同主干本地伴生字幕/NFO，再安全清理旧 .strm。
func (w *Writer) MoveOrRenameStrm(ctx context.Context, oldStrmPath string, newIn WriteInput, followCompanions bool) (*WriteResult, error) {
	res, err := w.WriteAtomic(ctx, newIn)
	if err != nil {
		return nil, err
	}
	cleanOld := filepath.Clean(strings.TrimSpace(oldStrmPath))
	cleanNew := filepath.Clean(strings.TrimSpace(res.StrmPath))
	if cleanOld == "" || cleanOld == "." || cleanOld == cleanNew {
		return res, nil
	}
	if followCompanions {
		moveMatchingLocalCompanions(cleanOld, cleanNew)
	}
	_ = w.SafeDeleteStrm(ctx, cleanOld)
	return res, nil
}

func moveMatchingLocalCompanions(oldStrmPath, newStrmPath string) {
	oldDir := filepath.Dir(oldStrmPath)
	newDir := filepath.Dir(newStrmPath)
	oldStem := strings.TrimSuffix(filepath.Base(oldStrmPath), filepath.Ext(oldStrmPath))
	newStem := strings.TrimSuffix(filepath.Base(newStrmPath), filepath.Ext(newStrmPath))
	if oldStem == "" || newStem == "" {
		return
	}
	entries, err := os.ReadDir(oldDir)
	if err != nil {
		return
	}
	_ = os.MkdirAll(newDir, 0o755)
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		name := ent.Name()
		if !IsProtectedCompanionPath(name) {
			continue
		}
		if len(name) <= len(oldStem) || !strings.EqualFold(name[:len(oldStem)], oldStem) {
			continue
		}
		rest := name[len(oldStem):]
		if !strings.HasPrefix(rest, ".") && !strings.HasPrefix(rest, "-") {
			continue
		}
		src := filepath.Join(oldDir, name)
		dst := filepath.Join(newDir, newStem+rest)
		if filepath.Clean(src) == filepath.Clean(dst) {
			continue
		}
		_ = os.Rename(src, dst)
	}
}

// SafeDeleteStrm 仅安全删除指定的 .strm 文件，严格保护同级 .ass/.srt/.nfo/-mediainfo.json 等伴生文件，并向上清理空目录。
func (w *Writer) SafeDeleteStrm(ctx context.Context, strmPath string) error {
	w.mu.RLock()
	cfg := w.cfg
	w.mu.RUnlock()

	if IsProtectedCompanionPath(strmPath) || !strings.HasSuffix(strings.ToLower(strmPath), ".strm") {
		if cfg.Logger != nil {
			cfg.Logger.WarnContext(ctx, "拦截非法 STRM 删除请求（命中伴生文件保护）",
				"strm_path", strmPath, "reason", "protected_companion")
		}
		return fmt.Errorf("%w: %s", ErrProtectedCompanion, strmPath)
	}
	if err := os.Remove(strmPath); err != nil && !os.IsNotExist(err) {
		if cfg.Logger != nil {
			cfg.Logger.WarnContext(ctx, "删除 STRM 文件失败", "strm_path", strmPath, "error", err.Error())
		}
		return err
	}
	cleanupEmptyParentDirs(filepath.Dir(strmPath), cfg.Projector.StrmRoot)
	if cfg.Store != nil {
		_ = cfg.Store.DeleteStrmByPath(ctx, strmPath)
	}
	if cfg.Logger != nil {
		cfg.Logger.InfoContext(ctx, fmt.Sprintf("已安全清理 STRM 文件：%s", filepath.Base(strmPath)),
			"action", "delete_strm", "strm_path", strmPath)
	}
	if cfg.Publisher != nil {
		cfg.Publisher.Publish(ctx, domain.EventStrmDeleted, map[string]any{"strm_path": strmPath})
	}
	if cfg.Refresher != nil {
		_ = cfg.Refresher.ScheduleRefresh(ctx, cfg.ServerName, strmPath, domain.MediaTypeUnknown)
	}
	return nil
}

func cleanupEmptyParentDirs(dir, stopRoot string) {
	cleanStop := ""
	if strings.TrimSpace(stopRoot) != "" {
		cleanStop = filepath.Clean(stopRoot)
	}
	cur := filepath.Clean(dir)
	for depth := 0; depth < 6; depth++ {
		if cur == "" || cur == "." || cur == "/" {
			break
		}
		if cleanStop != "" && cur == cleanStop {
			break
		}
		entries, err := os.ReadDir(cur)
		if err != nil || len(entries) > 0 {
			break
		}
		if err := os.Remove(cur); err != nil {
			break
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
}

// atomicWriteFile 在目标同目录创建临时文件 → 写入 → fsync → close → rename 原子替换。
func atomicWriteFile(dst string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	rnd := make([]byte, 6)
	_, _ = rand.Read(rnd)
	tmpPath := filepath.Join(dir, "."+filepath.Base(dst)+".tmp."+hex.EncodeToString(rnd))

	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm)
	if err != nil {
		return err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// SignRedirectParams 计算重定向短 HMAC-SHA256 签名（截断 16 hex 字符）。
func SignRedirectParams(secret, storage, pickCode, shareCode, fileID, relPath string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(storage + "|" + pickCode + "|" + shareCode + "|" + fileID + "|" + relPath))
	return hex.EncodeToString(mac.Sum(nil))[:16]
}

// VerifyRedirectSignature 恒定时间校验重定向签名。
func VerifyRedirectSignature(secret, provided, storage, pickCode, shareCode, fileID, relPath string) bool {
	if secret == "" {
		return true
	}
	if provided == "" {
		return false
	}
	expected := SignRedirectParams(secret, storage, pickCode, shareCode, fileID, relPath)
	return hmac.Equal([]byte(expected), []byte(provided))
}
