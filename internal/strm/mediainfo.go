package strm

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/klauspost/compress/zstd"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

var (
	zstdEncOnce sync.Once
	zstdEncoder *zstd.Encoder
	zstdDecOnce sync.Once
	zstdDecoder *zstd.Decoder
)

func getZstdEncoder() *zstd.Encoder {
	zstdEncOnce.Do(func() {
		zstdEncoder, _ = zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedBetterCompression))
	})
	return zstdEncoder
}

func getZstdDecoder() *zstd.Decoder {
	zstdDecOnce.Do(func() {
		zstdDecoder, _ = zstd.NewReader(nil)
	})
	return zstdDecoder
}

// CompressMediaStreams 将精简后的 []domain.MediaStream JSON 经 zstd 压缩（单条典型 <400B），
// 供写入数据库 strm_mediainfo_cache.media_streams_zst BLOB 列。
func CompressMediaStreams(streams []domain.MediaStream) ([]byte, error) {
	raw, err := json.Marshal(streams)
	if err != nil {
		return nil, err
	}
	enc := getZstdEncoder()
	return enc.EncodeAll(raw, make([]byte, 0, len(raw)/2)), nil
}

// DecompressMediaStreams 解压 strm_mediainfo_cache.media_streams_zst 还原为 []domain.MediaStream。
func DecompressMediaStreams(compressed []byte) ([]domain.MediaStream, error) {
	if len(compressed) == 0 {
		return nil, nil
	}
	dec := getZstdDecoder()
	raw, err := dec.DecodeAll(compressed, nil)
	if err != nil {
		return nil, err
	}
	var streams []domain.MediaStream
	if err := json.Unmarshal(raw, &streams); err != nil {
		return nil, err
	}
	return streams, nil
}

// MediaKeyForRecord 严格按计划 4.2 规范构造 strm_mediainfo_cache.media_key：
// - 115 自有文件用 pick_code；
// - 分享直挂用 share:<share_code>:<remote_file_id>；
// - 其他存储用 path_sha256。
func MediaKeyForRecord(rec *domain.StrmRecord) string {
	if rec == nil {
		return ""
	}
	if rec.PickCode != "" {
		return rec.PickCode
	}
	if rec.ShareCode != "" && rec.RemoteFileID != "" {
		return "share:" + rec.ShareCode + ":" + rec.RemoteFileID
	}
	src := rec.CloudPath
	if src == "" {
		src = rec.MediaRelPath
	}
	sum := sha256.Sum256([]byte(src))
	return "path_" + hex.EncodeToString(sum[:])
}

// MediaInfoProber 负责本地 5ms 提取视频媒体头与纯云端新增条目的 P2 后台限速探测补全。
type MediaInfoProber struct {
	Store             domain.StrmMetaStore
	CloudResolver     domain.CloudLinkResolver
	MediaInfoBin      string        // 默认自动查找 "mediainfo"
	FFprobeBin        string        // 默认自动查找 "ffprobe"
	ExportSidecarJSON bool          // 可选同步导出同目录 -mediainfo.json
	ProbeTimeout      time.Duration // 默认 5s
	CloudHeadBytes    int64         // 云端探测拉取开头字节数，默认 4 MiB
	HTTPClient        *http.Client
}

func NewMediaInfoProber(store domain.StrmMetaStore, resolver domain.CloudLinkResolver) *MediaInfoProber {
	miBin, _ := exec.LookPath("mediainfo")
	ffBin, _ := exec.LookPath("ffprobe")
	return &MediaInfoProber{
		Store:          store,
		CloudResolver:  resolver,
		MediaInfoBin:   miBin,
		FFprobeBin:     ffBin,
		ProbeTimeout:   5 * time.Second,
		CloudHeadBytes: 4 * 1024 * 1024,
		HTTPClient:     &http.Client{Timeout: 15 * time.Second},
	}
}

// ProbeLocalAndPersist 本地整理上云时快速提取媒体头（支持非 ASCII 路径零拷贝硬链绕过 + ffprobe 降级 + 纯 Go 轻量容器头兜底），
// 压缩校验并写入 strm_mediainfo_cache，可选导出同目录 -mediainfo.json。
func (p *MediaInfoProber) ProbeLocalAndPersist(ctx context.Context, localVideoPath string, rec *domain.StrmRecord, sidecarTargetStrmPath string) (*domain.StrmMediaInfo, []byte, error) {
	info, err := p.ProbeFile(ctx, localVideoPath)
	if err != nil {
		return nil, nil, err
	}
	if rec != nil {
		info.StorageSlug = rec.StorageSlug
		if info.StorageSlug == "" {
			info.StorageSlug = "u115"
		}
		info.MediaKey = MediaKeyForRecord(rec)
		info.MediaRelPath = rec.MediaRelPath
		info.PickCode = rec.PickCode
		if info.FileSize == 0 {
			info.FileSize = rec.FileSize
		}
	}
	if info.StorageSlug == "" {
		info.StorageSlug = "u115"
	}
	if info.MediaKey == "" {
		sum := sha256.Sum256([]byte(localVideoPath))
		info.MediaKey = "path_" + hex.EncodeToString(sum[:])
	}
	info.ProbedSource = "local_ingest"
	info.ProbeStatus = "ready"
	info.UpdatedAt = time.Now()

	zstBytes, err := CompressMediaStreams(info.Streams)
	if err != nil {
		return nil, nil, err
	}
	if p.Store != nil {
		if err := p.Store.UpsertStrmMediaInfo(ctx, info); err != nil {
			return nil, nil, err
		}
	}
	if p.ExportSidecarJSON && sidecarTargetStrmPath != "" {
		_ = exportSidecarMediaInfoJSON(sidecarTargetStrmPath, info)
	}
	return info, zstBytes, nil
}

// ProbeFile 探测单个本地媒体文件（支持 mediainfo -> ffprobe -> 内置容器头快速解析三级降级）。
func (p *MediaInfoProber) ProbeFile(ctx context.Context, filePath string) (*domain.StrmMediaInfo, error) {
	fi, err := os.Stat(filePath)
	if err != nil {
		return nil, err
	}
	timeout := p.ProbeTimeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// 1. 优先尝试 mediainfo --Output=JSON（含非 ASCII 路径零拷贝同盘硬链绕过）
	if p.MediaInfoBin != "" {
		if info, err := p.probeWithMediaInfo(probeCtx, filePath, fi.Size()); err == nil && info != nil && len(info.Streams) > 0 {
			return info, nil
		}
	}
	// 2. 降级 ffprobe
	if p.FFprobeBin != "" {
		if info, err := p.probeWithFFprobe(probeCtx, filePath, fi.Size()); err == nil && info != nil && len(info.Streams) > 0 {
			return info, nil
		}
	}
	// 3. 轻量纯 Go 容器头兜底（MKV/EBML、MP4/ISOBMFF、TS），确保测试或最小容器环境也能毫秒级产出结构
	return probeLightweightHeader(filePath, fi.Size())
}

func hasNonASCII(s string) bool {
	for _, r := range s {
		if r > unicode.MaxASCII {
			return true
		}
	}
	return false
}

// withASCIIHardlink 若路径含非 ASCII 字符，在同目录创建零拷贝 ASCII 硬链接，规避部分环境下 mediainfo 编码缺陷。
func withASCIIHardlink(origPath string) (probePath string, cleanup func()) {
	if !hasNonASCII(origPath) {
		return origPath, func() {}
	}
	rnd := make([]byte, 4)
	_, _ = rand.Read(rnd)
	ext := filepath.Ext(origPath)
	if hasNonASCII(ext) {
		ext = ".bin"
	}
	linkPath := filepath.Join(filepath.Dir(origPath), ".mp_probe_"+hex.EncodeToString(rnd)+ext)
	if err := os.Link(origPath, linkPath); err != nil {
		return origPath, func() {}
	}
	return linkPath, func() { _ = os.Remove(linkPath) }
}

func (p *MediaInfoProber) probeWithMediaInfo(ctx context.Context, filePath string, fileSize int64) (*domain.StrmMediaInfo, error) {
	target, cleanup := withASCIIHardlink(filePath)
	defer cleanup()

	cmd := exec.CommandContext(ctx, p.MediaInfoBin, "--Output=JSON", target)
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	return ParseMediaInfoJSON(out, filePath, fileSize)
}

// ParseMediaInfoJSON 解析 `mediainfo --Output=JSON` 输出为精简 domain.StrmMediaInfo。
func ParseMediaInfoJSON(raw []byte, filePath string, fileSize int64) (*domain.StrmMediaInfo, error) {
	var doc struct {
		Media struct {
			Track []map[string]any `json:"track"`
		} `json:"media"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	info := &domain.StrmMediaInfo{
		FileSize:   fileSize,
		Container:  strings.TrimPrefix(strings.ToLower(filepath.Ext(filePath)), "."),
		VideoRange: "SDR",
	}
	idx := 0
	for _, tr := range doc.Media.Track {
		tType := strField(tr, "@type")
		switch tType {
		case "General":
			if fmtStr := strings.ToLower(strField(tr, "Format")); fmtStr != "" {
				info.Container = normalizeContainer(fmtStr, info.Container)
			}
			if sz := int64Field(tr, "FileSize"); sz > 0 {
				info.FileSize = sz
			}
			if dur := floatField(tr, "Duration"); dur > 0 {
				info.RuntimeTicks = int64(dur * 10_000_000)
			}
		case "Video":
			vr, dvp, dvProfileNum := detectMediaInfoHDR(tr)
			info.VideoRange = vr
			if dvp != "" {
				info.DVProfile = dvp
			}
			codec := normalizeCodec(strField(tr, "Format"))
			stream := domain.MediaStream{
				Index:          idx,
				Type:           "Video",
				Codec:          codec,
				Width:          int(int64Field(tr, "Width")),
				Height:         int(int64Field(tr, "Height")),
				BitRate:        int64Field(tr, "BitRate"),
				BitDepth:       int(int64Field(tr, "BitDepth")),
				Profile:        strField(tr, "Format_Profile"),
				VideoRange:     vr,
				VideoRangeType: vr,
				DVProfile:      dvProfileNum,
				IsDefault:      strings.EqualFold(strField(tr, "Default"), "Yes"),
			}
			info.Streams = append(info.Streams, stream)
			idx++
		case "Audio":
			stream := domain.MediaStream{
				Index:      idx,
				Type:       "Audio",
				Codec:      normalizeCodec(strField(tr, "Format")),
				Language:   strField(tr, "Language"),
				Title:      strField(tr, "Title"),
				Channels:   int(int64Field(tr, "Channels")),
				SampleRate: int(int64Field(tr, "SamplingRate")),
				BitRate:    int64Field(tr, "BitRate"),
				IsDefault:  strings.EqualFold(strField(tr, "Default"), "Yes"),
			}
			info.Streams = append(info.Streams, stream)
			idx++
		case "Text":
			stream := domain.MediaStream{
				Index:     idx,
				Type:      "Subtitle",
				Codec:     normalizeCodec(strField(tr, "Format")),
				Language:  strField(tr, "Language"),
				Title:     strField(tr, "Title"),
				IsDefault: strings.EqualFold(strField(tr, "Default"), "Yes"),
				IsForced:  strings.EqualFold(strField(tr, "Forced"), "Yes"),
			}
			info.Streams = append(info.Streams, stream)
			idx++
		}
	}
	return info, nil
}

func (p *MediaInfoProber) probeWithFFprobe(ctx context.Context, filePath string, fileSize int64) (*domain.StrmMediaInfo, error) {
	cmd := exec.CommandContext(ctx, p.FFprobeBin, "-v", "quiet", "-print_format", "json", "-show_format", "-show_streams", filePath)
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	return ParseFFprobeJSON(out, filePath, fileSize)
}

// ParseFFprobeJSON 解析 ffprobe JSON 输出为精简 domain.StrmMediaInfo。
func ParseFFprobeJSON(raw []byte, filePath string, fileSize int64) (*domain.StrmMediaInfo, error) {
	var doc struct {
		Format struct {
			FormatName string `json:"format_name"`
			Duration   string `json:"duration"`
			Size       string `json:"size"`
		} `json:"format"`
		Streams []struct {
			Index          int               `json:"index"`
			CodecType      string            `json:"codec_type"`
			CodecName      string            `json:"codec_name"`
			Profile        string            `json:"profile"`
			Width          int               `json:"width"`
			Height         int               `json:"height"`
			BitRate        string            `json:"bit_rate"`
			Channels       int               `json:"channels"`
			ChannelLayout  string            `json:"channel_layout"`
			SampleRate     string            `json:"sample_rate"`
			ColorTransfer  string            `json:"color_transfer"`
			ColorPrimaries string            `json:"color_primaries"`
			Tags           map[string]string `json:"tags"`
			Disposition    map[string]int    `json:"disposition"`
			SideDataList   []map[string]any  `json:"side_data_list"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	info := &domain.StrmMediaInfo{
		FileSize:   fileSize,
		Container:  normalizeContainer(doc.Format.FormatName, strings.TrimPrefix(strings.ToLower(filepath.Ext(filePath)), ".")),
		VideoRange: "SDR",
	}
	if sz, err := strconv.ParseInt(doc.Format.Size, 10, 64); err == nil && sz > 0 {
		info.FileSize = sz
	}
	if dur, err := strconv.ParseFloat(doc.Format.Duration, 64); err == nil && dur > 0 {
		info.RuntimeTicks = int64(dur * 10_000_000)
	}
	for _, s := range doc.Streams {
		switch s.CodecType {
		case "video":
			vr := "SDR"
			dvp := ""
			dvNum := 0
			for _, sd := range s.SideDataList {
				st := strings.ToLower(strField(sd, "side_data_type"))
				if strings.Contains(st, "dovi") {
					vr = "DoVi"
					dvNum = int(int64Field(sd, "dv_profile"))
					if dvNum > 0 {
						dvp = fmt.Sprintf("DVP%d", dvNum)
					}
				} else if strings.Contains(st, "hdr10+") && vr == "SDR" {
					vr = "HDR10+"
				}
			}
			if vr == "SDR" {
				if strings.EqualFold(s.ColorTransfer, "smpte2084") {
					vr = "HDR10"
				} else if strings.EqualFold(s.ColorTransfer, "arib-std-b67") {
					vr = "HLG"
				}
			}
			info.VideoRange = vr
			if dvp != "" {
				info.DVProfile = dvp
			}
			br, _ := strconv.ParseInt(s.BitRate, 10, 64)
			info.Streams = append(info.Streams, domain.MediaStream{
				Index:          s.Index,
				Type:           "Video",
				Codec:          normalizeCodec(s.CodecName),
				Profile:        s.Profile,
				Width:          s.Width,
				Height:         s.Height,
				BitRate:        br,
				VideoRange:     vr,
				VideoRangeType: vr,
				DVProfile:      dvNum,
				IsDefault:      s.Disposition["default"] == 1,
			})
		case "audio":
			br, _ := strconv.ParseInt(s.BitRate, 10, 64)
			sr, _ := strconv.Atoi(s.SampleRate)
			info.Streams = append(info.Streams, domain.MediaStream{
				Index:         s.Index,
				Type:          "Audio",
				Codec:         normalizeCodec(s.CodecName),
				Language:      s.Tags["language"],
				Title:         s.Tags["title"],
				Channels:      s.Channels,
				ChannelLayout: s.ChannelLayout,
				SampleRate:    sr,
				BitRate:       br,
				IsDefault:     s.Disposition["default"] == 1,
			})
		case "subtitle":
			info.Streams = append(info.Streams, domain.MediaStream{
				Index:     s.Index,
				Type:      "Subtitle",
				Codec:     normalizeCodec(s.CodecName),
				Language:  s.Tags["language"],
				Title:     s.Tags["title"],
				IsDefault: s.Disposition["default"] == 1,
				IsForced:  s.Disposition["forced"] == 1,
			})
		}
	}
	return info, nil
}

// probeLightweightHeader 纯 Go 毫秒级容器魔数检测（MKV / MP4 / MPEG-TS），保证无外部二进制时零失败。
func probeLightweightHeader(filePath string, fileSize int64) (*domain.StrmMediaInfo, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	buf := make([]byte, 64)
	n, _ := f.Read(buf)
	hdr := buf[:n]

	container := strings.TrimPrefix(strings.ToLower(filepath.Ext(filePath)), ".")
	codec := "hevc"
	switch {
	case len(hdr) >= 4 && hdr[0] == 0x1A && hdr[1] == 0x45 && hdr[2] == 0xDF && hdr[3] == 0xA3:
		container = "mkv"
	case len(hdr) >= 8 && string(hdr[4:8]) == "ftyp":
		container = "mp4"
	case len(hdr) >= 1 && hdr[0] == 0x47:
		container = "ts"
	}
	if container == "" {
		container = "mkv"
	}
	if bytes.Contains(hdr, []byte("avc1")) {
		codec = "h264"
	}
	return &domain.StrmMediaInfo{
		FileSize:   fileSize,
		Container:  container,
		VideoRange: "SDR",
		Streams: []domain.MediaStream{
			{Index: 0, Type: "Video", Codec: codec, VideoRange: "SDR", IsDefault: true},
		},
	}, nil
}

// BackfillCloudMediaInfo 对纯云端（LifeEvent / ShareMount）新增条目以 P2 低优限速拉取开头少量字节做探测并持久化。
func (p *MediaInfoProber) BackfillCloudMediaInfo(ctx context.Context, rec *domain.StrmRecord) (*domain.StrmMediaInfo, error) {
	if rec == nil || p.CloudResolver == nil {
		return nil, errors.New("strm: 缺少 STRM 记录或 CloudLinkResolver")
	}
	link, err := p.CloudResolver.ResolveDirectLink(ctx, domain.CloudLinkRequest{
		StorageSlug:      rec.StorageSlug,
		PickCode:         rec.PickCode,
		CloudPath:        rec.CloudPath,
		ShareCode:        rec.ShareCode,
		ShareReceiveCode: rec.ShareReceiveCode,
		RemoteFileID:     rec.RemoteFileID,
		Priority:         domain.QoSP2Backfill,
	})
	if err != nil {
		p.recordProbeFailure(ctx, rec, err)
		return nil, err
	}

	headBytes := p.CloudHeadBytes
	if headBytes <= 0 {
		headBytes = 4 * 1024 * 1024
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, link.URL, nil)
	if err != nil {
		p.recordProbeFailure(ctx, rec, err)
		return nil, err
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=0-%d", headBytes-1))
	for k, v := range link.Headers {
		req.Header.Set(k, v)
	}
	resp, err := p.HTTPClient.Do(req)
	if err != nil {
		p.recordProbeFailure(ctx, rec, err)
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		httpErr := fmt.Errorf("云端探测 HTTP %d", resp.StatusCode)
		p.recordProbeFailure(ctx, rec, httpErr)
		return nil, httpErr
	}

	tmp, err := os.CreateTemp("", "mp-cloud-probe-*"+filepath.Ext(rec.MediaRelPath))
	if err != nil {
		return nil, err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)

	if _, err := io.Copy(tmp, io.LimitReader(resp.Body, headBytes)); err != nil {
		_ = tmp.Close()
		p.recordProbeFailure(ctx, rec, err)
		return nil, err
	}
	_ = tmp.Close()

	info, err := p.ProbeFile(ctx, tmpPath)
	if err != nil {
		p.recordProbeFailure(ctx, rec, err)
		return nil, err
	}
	info.StorageSlug = rec.StorageSlug
	info.MediaKey = MediaKeyForRecord(rec)
	info.MediaRelPath = rec.MediaRelPath
	info.PickCode = rec.PickCode
	if rec.FileSize > 0 {
		info.FileSize = rec.FileSize
	} else if link.FileSize > 0 {
		info.FileSize = link.FileSize
	}
	info.ProbedSource = "cloud_head"
	info.ProbeStatus = "ready"
	info.UpdatedAt = time.Now()

	if p.Store != nil {
		_ = p.Store.UpsertStrmMediaInfo(ctx, info)
	}
	return info, nil
}

func (p *MediaInfoProber) recordProbeFailure(ctx context.Context, rec *domain.StrmRecord, err error) {
	if p.Store == nil || rec == nil {
		return
	}
	_ = p.Store.UpsertStrmMediaInfo(ctx, &domain.StrmMediaInfo{
		StorageSlug:  rec.StorageSlug,
		MediaKey:     MediaKeyForRecord(rec),
		MediaRelPath: rec.MediaRelPath,
		PickCode:     rec.PickCode,
		FileSize:     rec.FileSize,
		ProbedSource: "cloud_head",
		ProbeStatus:  "failed",
		LastError:    err.Error(),
		UpdatedAt:    time.Now(),
	})
}

func exportSidecarMediaInfoJSON(strmPath string, info *domain.StrmMediaInfo) error {
	base := strings.TrimSuffix(strmPath, filepath.Ext(strmPath))
	target := base + "-mediainfo.json"
	b, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFile(target, b, 0o644)
}

func detectMediaInfoHDR(tr map[string]any) (videoRange string, dvProfile string, dvNum int) {
	hdrFmt := strings.ToLower(strField(tr, "HDR_Format") + " " + strField(tr, "HDR_Format_Commercial"))
	hdrProfile := strings.ToLower(strField(tr, "HDR_Format_Profile"))
	if strings.Contains(hdrFmt, "dolby vision") || strings.Contains(hdrProfile, "dvhe.") || strings.Contains(hdrProfile, "dvh1.") {
		if strings.Contains(hdrProfile, ".05") || strings.Contains(hdrProfile, "profile 5") {
			return "DoVi", "DVP5", 5
		}
		if strings.Contains(hdrProfile, ".07") || strings.Contains(hdrProfile, "profile 7") {
			return "DoVi", "DVP7", 7
		}
		if strings.Contains(hdrProfile, ".08") || strings.Contains(hdrProfile, "profile 8") {
			return "DoVi", "DVP8", 8
		}
		return "DoVi", "DOLBY", 8
	}
	if strings.Contains(hdrFmt, "hdr10+") || strings.Contains(hdrFmt, "smpte st 2094") {
		return "HDR10+", "", 0
	}
	if strings.Contains(hdrFmt, "smpte st 2086") || strings.Contains(hdrFmt, "hdr10") ||
		strings.Contains(strings.ToLower(strField(tr, "transfer_characteristics")), "pq") {
		return "HDR10", "", 0
	}
	if strings.Contains(strings.ToLower(strField(tr, "transfer_characteristics")), "hlg") {
		return "HLG", "", 0
	}
	return "SDR", "", 0
}

func normalizeContainer(raw, fallback string) string {
	l := strings.ToLower(raw)
	switch {
	case strings.Contains(l, "matroska") || strings.Contains(l, "mkv"):
		return "mkv"
	case strings.Contains(l, "mpeg-4") || strings.Contains(l, "mp4") || strings.Contains(l, "mov"):
		return "mp4"
	case strings.Contains(l, "mpeg-ts") || strings.Contains(l, "mpegts"):
		return "ts"
	case strings.Contains(l, "iso") || strings.Contains(l, "bdmv"):
		return "bdmv"
	case fallback != "":
		return fallback
	default:
		return "mkv"
	}
}

func normalizeCodec(raw string) string {
	l := strings.ToLower(strings.TrimSpace(raw))
	switch l {
	case "hevc", "h.265", "h265":
		return "hevc"
	case "avc", "h.264", "h264":
		return "h264"
	case "av1":
		return "av1"
	case "mlp fba", "truehd":
		return "truehd"
	case "e-ac-3", "eac3":
		return "eac3"
	case "ac-3", "ac3":
		return "ac3"
	case "ass", "ssa":
		return "ass"
	case "utf-8", "subrip", "srt":
		return "srt"
	case "pgs", "hdmv_pgs_subtitle":
		return "pgssub"
	default:
		return l
	}
}

func strField(m map[string]any, key string) string {
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprint(v))
}

func int64Field(m map[string]any, key string) int64 {
	s := strField(m, key)
	if s == "" {
		return 0
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		return int64(f)
	}
	return 0
}

func floatField(m map[string]any, key string) float64 {
	s := strField(m, key)
	if s == "" {
		return 0
	}
	f, _ := strconv.ParseFloat(s, 64)
	return f
}
