package metainfo

import (
	"bytes"
	"container/list"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

const probeLRUMaxEntries = 64

type probeCacheKey struct {
	absPath string
	size    int64
	mtimeNS int64
}

type probeCacheItem struct {
	key  probeCacheKey
	info *domain.StrmMediaInfo
}

// ProbeOptions 配置本地媒体头探测工具路径、临时目录与超时。
type ProbeOptions struct {
	MediainfoBin string
	FFprobeBin   string
	TempBaseDir  string
	Timeout      time.Duration
}

// LocalProber 移植自 NesutoMediaSys 的零拷贝硬链 MediaInfo + ffprobe 降级探针，
// 内置 64 槽 LRU 缓存，输出精简 domain.StrmMediaInfo 与 zstd 压缩流（单条目标 <400B）。
type LocalProber struct {
	opts ProbeOptions

	mu        sync.Mutex
	lruList   *list.List
	lruMap    map[probeCacheKey]*list.Element
	zstdEnc   *zstd.Encoder
	zstdDec   *zstd.Decoder
	codecOnce sync.Once
}

var (
	reProbeFirstInt  = regexp.MustCompile(`\d+`)
	reProbeDVProfile = regexp.MustCompile(`(?i)(?:dvhe|dvh1)\.0([578])|profile[\s._-]*([578])`)
)

// NewLocalProber 创建本地媒体探测实例。
func NewLocalProber(opts ProbeOptions) *LocalProber {
	if opts.Timeout <= 0 {
		opts.Timeout = 30 * time.Second
	}
	return &LocalProber{
		opts:    opts,
		lruList: list.New(),
		lruMap:  make(map[probeCacheKey]*list.Element, probeLRUMaxEntries),
	}
}

// ClearCache 清空 64 槽 LRU 缓存。
func (p *LocalProber) ClearCache() {
	p.mu.Lock()
	p.lruList.Init()
	clear(p.lruMap)
	p.mu.Unlock()
}

// ProbeFile 探测本地媒体文件头并输出精简 domain.StrmMediaInfo。
// 对非 ASCII 路径优先在同分区 ASCII 临时目录建立硬链零拷贝绕过 mediainfo 路径编码兼容问题，失败再退回 ffprobe。
func (p *LocalProber) ProbeFile(ctx context.Context, filePath string) (*domain.StrmMediaInfo, error) {
	absPath, err := filepath.Abs(filePath)
	if err != nil {
		absPath = filePath
	}
	st, err := os.Stat(absPath)
	if err != nil || st.IsDir() {
		return nil, fmt.Errorf("媒体文件不可读: %s", filePath)
	}
	ck := probeCacheKey{
		absPath: absPath,
		size:    st.Size(),
		mtimeNS: st.ModTime().UnixNano(),
	}

	if cached := p.getCached(ck); cached != nil {
		return cloneStrmMediaInfo(cached), nil
	}

	var info *domain.StrmMediaInfo
	var miErr error
	info, miErr = p.probeViaMediainfo(ctx, absPath, st.Size())
	if info == nil {
		fbInfo, fbErr := p.probeViaFFprobe(ctx, absPath, st.Size())
		if fbInfo != nil {
			info = fbInfo
		} else {
			return nil, fmt.Errorf("mediainfo 与 ffprobe 探测均失败: %v; %v", miErr, fbErr)
		}
	}

	info.ProbedSource = "local_ingest"
	info.ProbeStatus = "ready"
	info.UpdatedAt = time.Now().UTC()
	p.putCached(ck, info)
	return cloneStrmMediaInfo(info), nil
}

// CompressMediaStreams 将精简 MediaStream 列表 JSON + zstd 压缩为 BLOB（适配 strm_mediainfo_cache.media_streams_zst）。
func (p *LocalProber) CompressMediaStreams(streams []domain.MediaStream) ([]byte, error) {
	p.initZstd()
	raw, err := json.Marshal(streams)
	if err != nil {
		return nil, err
	}
	return p.zstdEnc.EncodeAll(raw, make([]byte, 0, len(raw)/2)), nil
}

// DecompressMediaStreams 将 zstd BLOB 还原为 []domain.MediaStream。
func (p *LocalProber) DecompressMediaStreams(blob []byte) ([]domain.MediaStream, error) {
	if len(blob) == 0 {
		return nil, nil
	}
	p.initZstd()
	raw, err := p.zstdDec.DecodeAll(blob, nil)
	if err != nil {
		return nil, err
	}
	var streams []domain.MediaStream
	if err := json.Unmarshal(raw, &streams); err != nil {
		return nil, err
	}
	return streams, nil
}

func (p *LocalProber) initZstd() {
	p.codecOnce.Do(func() {
		p.zstdEnc, _ = zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedDefault))
		p.zstdDec, _ = zstd.NewReader(nil)
	})
}

func (p *LocalProber) getCached(ck probeCacheKey) *domain.StrmMediaInfo {
	p.mu.Lock()
	defer p.mu.Unlock()
	if elem, ok := p.lruMap[ck]; ok {
		p.lruList.MoveToBack(elem)
		return elem.Value.(probeCacheItem).info
	}
	return nil
}

func (p *LocalProber) putCached(ck probeCacheKey, info *domain.StrmMediaInfo) {
	p.mu.Lock()
	defer p.mu.Unlock()
	copied := cloneStrmMediaInfo(info)
	if elem, ok := p.lruMap[ck]; ok {
		elem.Value = probeCacheItem{key: ck, info: copied}
		p.lruList.MoveToBack(elem)
		return
	}
	elem := p.lruList.PushBack(probeCacheItem{key: ck, info: copied})
	p.lruMap[ck] = elem
	for p.lruList.Len() > probeLRUMaxEntries {
		front := p.lruList.Front()
		if front == nil {
			break
		}
		evicted := front.Value.(probeCacheItem)
		delete(p.lruMap, evicted.key)
		p.lruList.Remove(front)
	}
}

func cloneStrmMediaInfo(src *domain.StrmMediaInfo) *domain.StrmMediaInfo {
	if src == nil {
		return nil
	}
	cp := *src
	if len(src.Streams) > 0 {
		cp.Streams = append([]domain.MediaStream(nil), src.Streams...)
	}
	return &cp
}

func (p *LocalProber) probeViaMediainfo(ctx context.Context, absPath string, fileSize int64) (*domain.StrmMediaInfo, error) {
	bin := strings.TrimSpace(p.opts.MediainfoBin)
	if bin == "" {
		bin = "mediainfo"
	}
	if _, err := exec.LookPath(bin); err != nil {
		return nil, fmt.Errorf("未找到 mediainfo: %w", err)
	}

	targetPath := absPath
	var cleanup func()
	if !isASCIIPath(filepath.ToSlash(absPath)) {
		// 非 ASCII 路径：优先同盘零拷贝硬链，跨盘再回退安全拷贝
		linkPath, cleanFn, err := createASCIIHardlinkOrCopy(absPath, p.opts.TempBaseDir)
		if err == nil {
			targetPath = linkPath
			cleanup = cleanFn
		}
	}
	if cleanup != nil {
		defer cleanup()
	}

	cctx, cancel := context.WithTimeout(ctx, p.opts.Timeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, bin, "--Output=JSON", targetPath)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("mediainfo 执行失败: %s", strings.TrimSpace(stderr.String()))
	}
	return ParseMediainfoJSON(stdout.Bytes(), absPath, fileSize)
}

// ParseMediainfoJSON 解析 mediainfo --Output=JSON 输出为精简 domain.StrmMediaInfo（便于单测与本地探测复用）。
func ParseMediainfoJSON(data []byte, filePath string, fileSize int64) (*domain.StrmMediaInfo, error) {
	var payload map[string]any
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, err
	}
	mediaObj, _ := payload["media"].(map[string]any)
	if mediaObj == nil {
		return nil, fmt.Errorf("mediainfo 输出缺少 media 字段")
	}
	rawTracks, _ := mediaObj["track"].([]any)
	info := &domain.StrmMediaInfo{
		FileSize:   fileSize,
		Container:  strings.TrimPrefix(strings.ToLower(filepath.Ext(filePath)), "."),
		VideoRange: "SDR",
	}

	streamIdx := 0
	for _, rt := range rawTracks {
		tm, ok := rt.(map[string]any)
		if !ok {
			continue
		}
		typ := strings.ToLower(fmt.Sprint(tm["@type"]))
		switch typ {
		case "general":
			if dur, ok := parseProbeFloat(tm["Duration"]); ok && dur > 0 {
				info.RuntimeTicks = int64(dur * 1e7)
			}
			if ext := strings.ToLower(strings.TrimSpace(fmt.Sprint(tm["FileExtension"]))); ext != "" && ext != "<nil>" {
				info.Container = ext
			}
		case "video":
			w, _ := parseProbeInt(tm["Width"])
			h, _ := parseProbeInt(tm["Height"])
			br, _ := parseProbeInt64(tm["BitRate"])
			bd, _ := parseProbeInt(tm["BitDepth"])
			vRange, dvProf, dvNum := detectVideoRangeFromMediainfoTrack(tm)
			if vRange != "" {
				info.VideoRange = vRange
			}
			if dvProf != "" {
				info.DVProfile = dvProf
			}
			if info.RuntimeTicks == 0 {
				if dur, ok := parseProbeFloat(tm["Duration"]); ok && dur > 0 {
					info.RuntimeTicks = int64(dur * 1e7)
				}
			}
			info.Streams = append(info.Streams, domain.MediaStream{
				Index:          streamIdx,
				Type:           "Video",
				Codec:          normalizeProbeCodec(fmt.Sprint(tm["Format"])),
				Width:          w,
				Height:         h,
				BitRate:        br,
				BitDepth:       bd,
				VideoRange:     vRange,
				VideoRangeType: vRange,
				DVProfile:      dvNum,
			})
			streamIdx++
		case "audio":
			ch, _ := parseProbeInt(tm["Channels"])
			sr, _ := parseProbeInt(tm["SamplingRate"])
			br, _ := parseProbeInt64(tm["BitRate"])
			info.Streams = append(info.Streams, domain.MediaStream{
				Index:         streamIdx,
				Type:          "Audio",
				Codec:         normalizeProbeAudioCodec(tm),
				Language:      cleanProbeStr(tm["Language"]),
				Title:         cleanProbeStr(tm["Title"]),
				Channels:      ch,
				ChannelLayout: cleanProbeStr(tm["ChannelLayout"]),
				SampleRate:    sr,
				BitRate:       br,
				IsDefault:     strings.EqualFold(cleanProbeStr(tm["Default"]), "yes"),
			})
			streamIdx++
		case "text":
			info.Streams = append(info.Streams, domain.MediaStream{
				Index:     streamIdx,
				Type:      "Subtitle",
				Codec:     normalizeProbeCodec(fmt.Sprint(tm["Format"])),
				Language:  cleanProbeStr(tm["Language"]),
				Title:     cleanProbeStr(tm["Title"]),
				IsDefault: strings.EqualFold(cleanProbeStr(tm["Default"]), "yes"),
				IsForced:  strings.EqualFold(cleanProbeStr(tm["Forced"]), "yes"),
			})
			streamIdx++
		}
	}
	if len(info.Streams) == 0 {
		return nil, fmt.Errorf("mediainfo 未识别媒体轨道")
	}
	return info, nil
}

func (p *LocalProber) probeViaFFprobe(ctx context.Context, absPath string, fileSize int64) (*domain.StrmMediaInfo, error) {
	bin := strings.TrimSpace(p.opts.FFprobeBin)
	if bin == "" {
		bin = "ffprobe"
	}
	if _, err := exec.LookPath(bin); err != nil {
		return nil, fmt.Errorf("未找到 ffprobe: %w", err)
	}
	cctx, cancel := context.WithTimeout(ctx, p.opts.Timeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, bin, "-v", "error", "-show_streams", "-show_format", "-of", "json", absPath)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return nil, err
	}
	return ParseFFprobeJSON(stdout.Bytes(), absPath, fileSize)
}

// ParseFFprobeJSON 解析 ffprobe JSON 输出为 domain.StrmMediaInfo。
func ParseFFprobeJSON(data []byte, filePath string, fileSize int64) (*domain.StrmMediaInfo, error) {
	var payload map[string]any
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, err
	}
	info := &domain.StrmMediaInfo{
		FileSize:   fileSize,
		Container:  strings.TrimPrefix(strings.ToLower(filepath.Ext(filePath)), "."),
		VideoRange: "SDR",
	}
	if fmtMap, ok := payload["format"].(map[string]any); ok {
		if dur, ok := parseProbeFloat(fmtMap["duration"]); ok && dur > 0 {
			info.RuntimeTicks = int64(dur * 1e7)
		}
	}
	rawStreams, _ := payload["streams"].([]any)
	for i, rs := range rawStreams {
		sm, ok := rs.(map[string]any)
		if !ok {
			continue
		}
		tags, _ := sm["tags"].(map[string]any)
		disp, _ := sm["disposition"].(map[string]any)
		isDefault := disp != nil && fmt.Sprint(disp["default"]) == "1"
		isForced := disp != nil && fmt.Sprint(disp["forced"]) == "1"

		switch strings.ToLower(fmt.Sprint(sm["codec_type"])) {
		case "video":
			w, _ := parseProbeInt(sm["width"])
			h, _ := parseProbeInt(sm["height"])
			br, _ := parseProbeInt64(sm["bit_rate"])
			vRange := "SDR"
			tr := strings.ToLower(fmt.Sprint(sm["color_transfer"]))
			if strings.Contains(tr, "smpte2084") || strings.Contains(tr, "pq") {
				vRange = "HDR10"
			} else if strings.Contains(tr, "arib-std-b67") || strings.Contains(tr, "hlg") {
				vRange = "HLG"
			}
			// 检查 side_data_list 中的 Dolby Vision 配置
			dvProf, dvNum := detectFFprobeDV(sm)
			if dvProf != "" {
				vRange = "DoVi"
				info.DVProfile = dvProf
			}
			info.VideoRange = vRange
			info.Streams = append(info.Streams, domain.MediaStream{
				Index:          i,
				Type:           "Video",
				Codec:          strings.ToLower(cleanProbeStr(sm["codec_name"])),
				Width:          w,
				Height:         h,
				BitRate:        br,
				VideoRange:     vRange,
				VideoRangeType: vRange,
				DVProfile:      dvNum,
			})
		case "audio":
			ch, _ := parseProbeInt(sm["channels"])
			sr, _ := parseProbeInt(sm["sample_rate"])
			br, _ := parseProbeInt64(sm["bit_rate"])
			info.Streams = append(info.Streams, domain.MediaStream{
				Index:         i,
				Type:          "Audio",
				Codec:         strings.ToLower(cleanProbeStr(sm["codec_name"])),
				Language:      cleanTag(tags, "language"),
				Title:         cleanTag(tags, "title"),
				Channels:      ch,
				ChannelLayout: cleanProbeStr(sm["channel_layout"]),
				SampleRate:    sr,
				BitRate:       br,
				IsDefault:     isDefault,
			})
		case "subtitle":
			info.Streams = append(info.Streams, domain.MediaStream{
				Index:     i,
				Type:      "Subtitle",
				Codec:     strings.ToLower(cleanProbeStr(sm["codec_name"])),
				Language:  cleanTag(tags, "language"),
				Title:     cleanTag(tags, "title"),
				IsDefault: isDefault,
				IsForced:  isForced,
			})
		}
	}
	if len(info.Streams) == 0 {
		return nil, fmt.Errorf("ffprobe 未识别媒体轨道")
	}
	return info, nil
}

func detectVideoRangeFromMediainfoTrack(tm map[string]any) (videoRange, dvProfile string, dvNum int) {
	var parts []string
	for k, v := range tm {
		kl := strings.ToLower(k)
		if strings.Contains(kl, "hdr") || strings.Contains(kl, "dolby") || strings.Contains(kl, "transfer") {
			parts = append(parts, strings.ToLower(fmt.Sprint(v)))
		}
	}
	blob := strings.Join(parts, " ")
	if strings.Contains(blob, "dolby vision") || strings.Contains(blob, "dvhe") || strings.Contains(blob, "dvh1") {
		if m := reProbeDVProfile.FindStringSubmatch(blob); m != nil {
			p := m[1]
			if p == "" {
				p = m[2]
			}
			dvNum, _ = strconv.Atoi(p)
			dvProfile = "DVP" + p
		} else {
			dvProfile = "DOLBY"
		}
		return "DoVi", dvProfile, dvNum
	}
	if strings.Contains(blob, "hdr10+") || strings.Contains(blob, "smpte st 2094") {
		return "HDR10+", "", 0
	}
	if strings.Contains(blob, "hlg") || strings.Contains(blob, "arib std-b67") {
		return "HLG", "", 0
	}
	if strings.Contains(blob, "hdr") || strings.Contains(blob, "pq") || strings.Contains(blob, "smpte 2084") || strings.Contains(blob, "smpte st 2084") {
		return "HDR10", "", 0
	}
	return "SDR", "", 0
}

func detectFFprobeDV(sm map[string]any) (string, int) {
	rawList, _ := sm["side_data_list"].([]any)
	for _, item := range rawList {
		mp, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if strings.Contains(strings.ToLower(fmt.Sprint(mp["side_data_type"])), "dovi") {
			if pv, ok := parseProbeInt(mp["dv_profile"]); ok && pv > 0 {
				return fmt.Sprintf("DVP%d", pv), pv
			}
			return "DOLBY", 0
		}
	}
	return "", 0
}

func createASCIIHardlinkOrCopy(absPath, tempBase string) (string, func(), error) {
	// 优先同目录旁建立临时 ASCII 硬链（天然同分区，零拷贝！）
	ext := strings.ToLower(filepath.Ext(absPath))
	baseDir := ""
	if tempBase != "" && isASCIIPath(filepath.ToSlash(tempBase)) {
		_ = os.MkdirAll(tempBase, 0o755)
		baseDir = tempBase
	}
	tmpDir, err := os.MkdirTemp(baseDir, "mp-probe-")
	if err != nil {
		return "", nil, err
	}
	cleanup := func() { _ = os.RemoveAll(tmpDir) }
	probePath := filepath.Join(tmpDir, "media"+ext)
	if !isASCIIPath(filepath.ToSlash(probePath)) {
		_ = os.RemoveAll(tmpDir)
		tmpDir, err = os.MkdirTemp("", "mp-probe-")
		if err != nil {
			return "", nil, err
		}
		cleanup = func() { _ = os.RemoveAll(tmpDir) }
		probePath = filepath.Join(tmpDir, "media"+ext)
	}
	if err := os.Link(absPath, probePath); err == nil {
		return probePath, cleanup, nil
	}
	// 跨分区硬链失败时退回流式拷贝
	if err := copyFileStream(absPath, probePath); err != nil {
		cleanup()
		return "", nil, err
	}
	return probePath, cleanup, nil
}

func copyFileStream(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer out.Close()
	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	return out.Close()
}

func isASCIIPath(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func parseProbeInt(v any) (int, bool) {
	if v == nil {
		return 0, false
	}
	s := strings.ReplaceAll(strings.ReplaceAll(fmt.Sprint(v), ",", ""), " ", "")
	m := reProbeFirstInt.FindString(s)
	if m == "" {
		return 0, false
	}
	n, err := strconv.Atoi(m)
	return n, err == nil
}

func parseProbeInt64(v any) (int64, bool) {
	if v == nil {
		return 0, false
	}
	s := strings.ReplaceAll(strings.ReplaceAll(fmt.Sprint(v), ",", ""), " ", "")
	m := reProbeFirstInt.FindString(s)
	if m == "" {
		return 0, false
	}
	n, err := strconv.ParseInt(m, 10, 64)
	return n, err == nil
}

func parseProbeFloat(v any) (float64, bool) {
	if v == nil {
		return 0, false
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(fmt.Sprint(v)), 64)
	return f, err == nil
}

func cleanProbeStr(v any) string {
	if v == nil {
		return ""
	}
	s := strings.TrimSpace(fmt.Sprint(v))
	if s == "<nil>" {
		return ""
	}
	return s
}

func cleanTag(tags map[string]any, key string) string {
	if tags == nil {
		return ""
	}
	return cleanProbeStr(tags[key])
}

func normalizeProbeCodec(raw string) string {
	up := strings.ToUpper(strings.TrimSpace(raw))
	switch {
	case strings.Contains(up, "HEVC") || strings.Contains(up, "H.265") || strings.Contains(up, "H265"):
		return "hevc"
	case strings.Contains(up, "AVC") || strings.Contains(up, "H.264") || strings.Contains(up, "H264"):
		return "h264"
	case strings.Contains(up, "AV1"):
		return "av1"
	case up == "" || up == "<NIL>":
		return ""
	default:
		return strings.ToLower(up)
	}
}

func normalizeProbeAudioCodec(tm map[string]any) string {
	for _, k := range []string{"Format_Commercial_IfAny", "Format", "CodecID"} {
		s := strings.ToUpper(cleanProbeStr(tm[k]))
		if s == "" {
			continue
		}
		switch {
		case strings.Contains(s, "TRUEHD"):
			return "truehd"
		case strings.Contains(s, "DTS-HD") || strings.Contains(s, "DTS"):
			return "dts"
		case strings.Contains(s, "E-AC-3") || strings.Contains(s, "EAC3") || strings.Contains(s, "DDP") || strings.Contains(s, "DOLBY DIGITAL PLUS"):
			return "eac3"
		case strings.Contains(s, "AC-3") || strings.Contains(s, "AC3") || strings.Contains(s, "DOLBY DIGITAL"):
			return "ac3"
		case strings.Contains(s, "FLAC"):
			return "flac"
		case strings.Contains(s, "AAC"):
			return "aac"
		default:
			return strings.ToLower(s)
		}
	}
	return ""
}
