package strm

import (
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

// RedirectHandler 实现通用 /redirect 302 端点：
// - 原生支持路径/参数中未编码的 + 与 &（如 Disney+ / HDR10+ / Apple.TV+ / Fast & Furious）双候选无损解码；
// - 经 L0 domain.CloudLinkResolver 以 P0 最高优透传真实播放器 User-Agent 签发 302 直链；
// - 联动 StrmPlayHealth 记录播放健康指标。
type RedirectHandler struct {
	Resolver      domain.CloudLinkResolver
	Store         domain.StrmMetaStore
	Health        *PlayHealthMonitor
	SigningSecret string
	DefaultSlug   string
	Logger        *slog.Logger
}

// SetLogger 注入 STRM 重定向处理器结构化日志记录器。
func (h *RedirectHandler) SetLogger(l *slog.Logger) {
	if h != nil {
		h.Logger = l
	}
}

func NewRedirectHandler(resolver domain.CloudLinkResolver, store domain.StrmMetaStore, health *PlayHealthMonitor, signingSecret string) *RedirectHandler {
	return &RedirectHandler{
		Resolver:      resolver,
		Store:         store,
		Health:        health,
		SigningSecret: signingSecret,
		DefaultSlug:   "u115",
	}
}

// ParseRawQueryPreservingPlusAndAmp 从 RawQuery 中按已知键名边界无损提取参数，
// 避免标准 url.ParseQuery 将裸 '+' 错转为 ' ' 或被路径中裸 '&'（如 "Fast & Furious"）提前截断。
func ParseRawQueryPreservingPlusAndAmp(rawQuery string) (rawParams map[string]string, decodedCandidates map[string][]string) {
	knownKeys := map[string]bool{
		"storage": true, "pick_code": true, "path": true,
		"share_code": true, "receive_code": true, "file_id": true,
		"sig": true,
	}
	rawParams = make(map[string]string)
	decodedCandidates = make(map[string][]string)
	if rawQuery == "" {
		return rawParams, decodedCandidates
	}

	// 按 '&' 分片，但仅当分片符合 "<knownKey>=" 时开启新键，否则拼接回上一个键（完整保留路径里的裸 &）
	segments := strings.Split(rawQuery, "&")
	var currentKey string
	for _, seg := range segments {
		if eq := strings.IndexByte(seg, '='); eq > 0 {
			candidateKey := seg[:eq]
			if knownKeys[candidateKey] {
				currentKey = candidateKey
				rawParams[currentKey] = seg[eq+1:]
				continue
			}
		}
		if currentKey != "" {
			rawParams[currentKey] += "&" + seg
		}
	}

	// 为每个字段生成双候选列表：[保留字面 '+' 的 PathUnescape 结果, 标准 QueryUnescape 结果]
	for k, rawVal := range rawParams {
		var cands []string
		// 候选 1：仅解码 %XX，绝不将 '+' 改为空格（完美守护 Disney+ / HDR10+ / Apple.TV+）
		if pUnesc, err := url.PathUnescape(rawVal); err == nil {
			cands = appendUniqueStr(cands, pUnesc)
		}
		// 候选 2：标准 QueryUnescape（兼容按 application/x-www-form-urlencoded 用 '+' 表示空格的客户端）
		if qUnesc, err := url.QueryUnescape(rawVal); err == nil {
			cands = appendUniqueStr(cands, qUnesc)
		}
		// 候选 3：原始值兜底
		cands = appendUniqueStr(cands, rawVal)
		decodedCandidates[k] = cands
	}
	return rawParams, decodedCandidates
}

func appendUniqueStr(slice []string, v string) []string {
	if v == "" {
		return slice
	}
	for _, s := range slice {
		if s == v {
			return slice
		}
	}
	return append(slice, v)
}

func (h *RedirectHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	startAt := time.Now()
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if h.Resolver == nil {
		http.Error(w, "cloud link resolver not configured", http.StatusServiceUnavailable)
		return
	}

	_, cands := ParseRawQueryPreservingPlusAndAmp(r.URL.RawQuery)
	firstOrEmpty := func(key string) string {
		if list := cands[key]; len(list) > 0 {
			return list[0]
		}
		return ""
	}

	storage := firstOrEmpty("storage")
	if storage == "" {
		storage = h.DefaultSlug
	}
	pickCode := firstOrEmpty("pick_code")
	if pickCode == "" {
		pickCode = firstOrEmpty("pickcode")
	}
	shareCode := firstOrEmpty("share_code")
	receiveCode := firstOrEmpty("receive_code")
	fileID := firstOrEmpty("file_id")
	sig := firstOrEmpty("sig")
	pathCands := cands["path"]

	// 支持 /redirect/<relpath> 路径段兜底
	if len(pathCands) == 0 {
		trimmed := strings.TrimPrefix(r.URL.Path, "/redirect")
		trimmed = strings.TrimPrefix(trimmed, "/")
		if trimmed != "" {
			if rawTrimmed := strings.TrimPrefix(strings.TrimPrefix(r.URL.EscapedPath(), "/redirect"), "/"); rawTrimmed != "" {
				if p1, err := url.PathUnescape(rawTrimmed); err == nil {
					pathCands = appendUniqueStr(pathCands, p1)
				}
			}
			pathCands = appendUniqueStr(pathCands, trimmed)
		}
	}

	// 可选签名校验（按双候选匹配，防 '+' 编码差异误拒；兼容 /redirect/<filename>?pick_code=... 无 path 查询参数）
	if h.SigningSecret != "" {
		sigOK := VerifyRedirectSignature(h.SigningSecret, sig, storage, pickCode, shareCode, fileID, "")
		if !sigOK && len(pathCands) > 0 {
			for _, pc := range pathCands {
				if VerifyRedirectSignature(h.SigningSecret, sig, storage, pickCode, shareCode, fileID, pc) {
					sigOK = true
					break
				}
			}
		}
		if !sigOK {
			if h.Logger != nil {
				h.Logger.WarnContext(r.Context(), "STRM 重定向签名校验失败",
					"storage", storage, "pick_code", pickCode, "reason", "invalid_signature")
			}
			http.Error(w, ErrInvalidSignature.Error(), http.StatusForbidden)
			return
		}
	}

	// 尝试用双候选路径查询 StrmMetaStore 补全 pick_code / cloud_path / share_code
	var matchedRec *domain.StrmRecord
	var resolvedCloudPath string
	if h.Store != nil {
		if pickCode != "" {
			matchedRec, _ = h.Store.GetStrmByPickCode(r.Context(), storage, pickCode)
		}
		if matchedRec == nil {
			for _, pCand := range pathCands {
				if rec, _ := h.Store.GetStrmByRelPath(r.Context(), pCand); rec != nil {
					matchedRec = rec
					break
				}
				if rec, _ := h.Store.GetStrmByPath(r.Context(), pCand); rec != nil {
					matchedRec = rec
					break
				}
			}
		}
	}

	if matchedRec != nil {
		if storage == "" {
			storage = matchedRec.StorageSlug
		}
		if pickCode == "" {
			pickCode = matchedRec.PickCode
		}
		if shareCode == "" {
			shareCode = matchedRec.ShareCode
			receiveCode = matchedRec.ShareReceiveCode
		}
		if fileID == "" {
			fileID = matchedRec.RemoteFileID
		}
		resolvedCloudPath = matchedRec.CloudPath
	} else if len(pathCands) > 0 {
		resolvedCloudPath = pathCands[0]
	}

	if pickCode == "" && (shareCode == "" || fileID == "") && resolvedCloudPath == "" {
		http.Error(w, ErrInvalidRedirectReq.Error(), http.StatusBadRequest)
		return
	}

	link, err := h.Resolver.ResolveDirectLink(r.Context(), domain.CloudLinkRequest{
		StorageSlug:      storage,
		PickCode:         pickCode,
		CloudPath:        resolvedCloudPath,
		ShareCode:        shareCode,
		ShareReceiveCode: receiveCode,
		RemoteFileID:     fileID,
		UserAgent:        r.Header.Get("User-Agent"),
		ClientIP:         r.RemoteAddr,
		Priority:         domain.QoSP0Realtime,
	})
	if err != nil {
		if h.Logger != nil {
			h.Logger.WarnContext(r.Context(), "STRM 302 重定向解析云端直链失败",
				"storage", storage, "pick_code", pickCode, "cloud_path", resolvedCloudPath,
				"span_ms", time.Since(startAt).Milliseconds(), "error", err.Error())
		}
		if h.Health != nil && matchedRec != nil {
			_, _ = h.Health.ReportOutcome(r.Context(), matchedRec.StrmPath, false)
		}
		http.Error(w, "failed to resolve cloud link", http.StatusBadGateway)
		return
	}

	if h.Logger != nil {
		h.Logger.DebugContext(r.Context(), "STRM 302 重定向成功",
			"storage", storage, "pick_code", pickCode, "from_cache", link.FromCache,
			"span_ms", time.Since(startAt).Milliseconds())
	}

	if h.Health != nil && matchedRec != nil {
		_, _ = h.Health.ReportOutcome(r.Context(), matchedRec.StrmPath, true)
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Location", link.URL)
	w.WriteHeader(http.StatusFound)
}

// ============================
// 内置线程安全内存 StrmMetaStore（供独立单测与轻量运行模式）
// ============================

var _ domain.StrmMetaStore = (*MemoryStore)(nil)

type MemoryStore struct {
	mu           sync.RWMutex
	nextID       int64
	byStrmPath   map[string]*domain.StrmRecord
	byRelPath    map[string]*domain.StrmRecord
	byPickCode   map[string]*domain.StrmRecord
	byTransferID map[int64]*domain.StrmRecord
	mediaInfo    map[string]*domain.StrmMediaInfo
	miByRelPath  map[string]*domain.StrmMediaInfo
}

func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		byStrmPath:   make(map[string]*domain.StrmRecord),
		byRelPath:    make(map[string]*domain.StrmRecord),
		byPickCode:   make(map[string]*domain.StrmRecord),
		byTransferID: make(map[int64]*domain.StrmRecord),
		mediaInfo:    make(map[string]*domain.StrmMediaInfo),
		miByRelPath:  make(map[string]*domain.StrmMediaInfo),
	}
}

func (s *MemoryStore) GetStrmByPath(_ context.Context, strmPath string) (*domain.StrmRecord, error) {
	s.mu.RLock()
	r := s.byStrmPath[strmPath]
	s.mu.RUnlock()
	if r == nil {
		return nil, nil
	}
	cp := *r
	return &cp, nil
}

func (s *MemoryStore) GetStrmByRelPath(_ context.Context, mediaRelPath string) (*domain.StrmRecord, error) {
	s.mu.RLock()
	r := s.byRelPath[mediaRelPath]
	s.mu.RUnlock()
	if r == nil {
		return nil, nil
	}
	cp := *r
	return &cp, nil
}

func (s *MemoryStore) GetStrmByPickCode(_ context.Context, storageSlug, pickCode string) (*domain.StrmRecord, error) {
	s.mu.RLock()
	r := s.byPickCode[storageSlug+":"+pickCode]
	s.mu.RUnlock()
	if r == nil {
		return nil, nil
	}
	cp := *r
	return &cp, nil
}

func (s *MemoryStore) GetStrmByTransferID(_ context.Context, transferID int64) (*domain.StrmRecord, error) {
	s.mu.RLock()
	r := s.byTransferID[transferID]
	s.mu.RUnlock()
	if r == nil {
		return nil, nil
	}
	cp := *r
	return &cp, nil
}

func (s *MemoryStore) UpsertStrmRecord(_ context.Context, rec *domain.StrmRecord) error {
	if err := domain.AssertNotHTTPURL(rec.CloudPath); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := *rec
	if old := s.byStrmPath[cp.StrmPath]; old != nil {
		cp.ID = old.ID
		if old.PickCode != "" && old.PickCode != cp.PickCode {
			delete(s.byPickCode, old.StorageSlug+":"+old.PickCode)
		}
	} else {
		s.nextID++
		cp.ID = s.nextID
	}
	if cp.UpdatedAt.IsZero() {
		cp.UpdatedAt = time.Now()
	}
	s.byStrmPath[cp.StrmPath] = &cp
	if cp.MediaRelPath != "" {
		s.byRelPath[cp.MediaRelPath] = &cp
	}
	if cp.PickCode != "" {
		s.byPickCode[cp.StorageSlug+":"+cp.PickCode] = &cp
	}
	if cp.TransferID != nil {
		s.byTransferID[*cp.TransferID] = &cp
	}
	return nil
}

func (s *MemoryStore) DeleteStrmByPath(_ context.Context, strmPath string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if old := s.byStrmPath[strmPath]; old != nil {
		delete(s.byStrmPath, strmPath)
		delete(s.byRelPath, old.MediaRelPath)
		if old.PickCode != "" {
			delete(s.byPickCode, old.StorageSlug+":"+old.PickCode)
		}
		if old.TransferID != nil {
			delete(s.byTransferID, *old.TransferID)
		}
	}
	return nil
}

func (s *MemoryStore) RecordStrmPlayOutcome(_ context.Context, strmPath string, ok bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.byStrmPath[strmPath]
	if r == nil {
		return nil
	}
	now := time.Now()
	r.LastPlayAt = &now
	if ok {
		r.PlayOKCount++
	} else {
		r.PlayFailCount++
	}
	return nil
}

func (s *MemoryStore) GetStrmMediaInfo(_ context.Context, storageSlug, mediaKey string) (*domain.StrmMediaInfo, error) {
	s.mu.RLock()
	mi := s.mediaInfo[storageSlug+":"+mediaKey]
	s.mu.RUnlock()
	if mi == nil {
		return nil, nil
	}
	cp := *mi
	cp.Streams = append([]domain.MediaStream(nil), mi.Streams...)
	return &cp, nil
}

func (s *MemoryStore) GetStrmMediaInfoByRelPath(_ context.Context, mediaRelPath string) (*domain.StrmMediaInfo, error) {
	s.mu.RLock()
	mi := s.miByRelPath[mediaRelPath]
	s.mu.RUnlock()
	if mi == nil {
		return nil, nil
	}
	cp := *mi
	cp.Streams = append([]domain.MediaStream(nil), mi.Streams...)
	return &cp, nil
}

func (s *MemoryStore) UpsertStrmMediaInfo(_ context.Context, info *domain.StrmMediaInfo) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := *info
	cp.Streams = append([]domain.MediaStream(nil), info.Streams...)
	if cp.UpdatedAt.IsZero() {
		cp.UpdatedAt = time.Now()
	}
	s.mediaInfo[cp.StorageSlug+":"+cp.MediaKey] = &cp
	if cp.MediaRelPath != "" {
		s.miByRelPath[cp.MediaRelPath] = &cp
	}
	return nil
}
