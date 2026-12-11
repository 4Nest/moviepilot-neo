package downloader

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// XMLRPCBinary 表示 XML-RPC 中的 <base64> 二进制参数。
type XMLRPCBinary []byte

// XMLRPCFault 表示 XML-RPC 服务端返回的结构化错误响应。
type XMLRPCFault struct {
	Code    int
	Message string
}

func (f *XMLRPCFault) Error() string {
	return fmt.Sprintf("xmlrpc fault %d: %s", f.Code, f.Message)
}

// EncodeXMLRPCMethodCall 将方法名与参数列表编码为标准 XML-RPC methodCall XML 字节流。
func EncodeXMLRPCMethodCall(method string, params ...any) ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteString(`<?xml version="1.0" encoding="UTF-8"?>`)
	buf.WriteString("<methodCall><methodName>")
	if err := xml.EscapeText(&buf, []byte(method)); err != nil {
		return nil, err
	}
	buf.WriteString("</methodName><params>")
	for _, p := range params {
		buf.WriteString("<param>")
		if err := encodeXMLRPCValue(&buf, p); err != nil {
			return nil, err
		}
		buf.WriteString("</param>")
	}
	buf.WriteString("</params></methodCall>")
	return buf.Bytes(), nil
}

func encodeXMLRPCValue(buf *bytes.Buffer, v any) error {
	buf.WriteString("<value>")
	switch val := v.(type) {
	case string:
		buf.WriteString("<string>")
		if err := xml.EscapeText(buf, []byte(val)); err != nil {
			return err
		}
		buf.WriteString("</string>")
	case int:
		buf.WriteString("<i4>")
		buf.WriteString(strconv.Itoa(val))
		buf.WriteString("</i4>")
	case int32:
		buf.WriteString("<i4>")
		buf.WriteString(strconv.FormatInt(int64(val), 10))
		buf.WriteString("</i4>")
	case int64:
		buf.WriteString("<i8>")
		buf.WriteString(strconv.FormatInt(val, 10))
		buf.WriteString("</i8>")
	case bool:
		if val {
			buf.WriteString("<boolean>1</boolean>")
		} else {
			buf.WriteString("<boolean>0</boolean>")
		}
	case float64:
		buf.WriteString("<double>")
		buf.WriteString(strconv.FormatFloat(val, 'f', -1, 64))
		buf.WriteString("</double>")
	case XMLRPCBinary:
		buf.WriteString("<base64>")
		buf.WriteString(base64.StdEncoding.EncodeToString(val))
		buf.WriteString("</base64>")
	case []byte:
		buf.WriteString("<base64>")
		buf.WriteString(base64.StdEncoding.EncodeToString(val))
		buf.WriteString("</base64>")
	case []any:
		buf.WriteString("<array><data>")
		for _, item := range val {
			if err := encodeXMLRPCValue(buf, item); err != nil {
				return err
			}
		}
		buf.WriteString("</data></array>")
	case []string:
		buf.WriteString("<array><data>")
		for _, item := range val {
			if err := encodeXMLRPCValue(buf, item); err != nil {
				return err
			}
		}
		buf.WriteString("</data></array>")
	case map[string]any:
		keys := make([]string, 0, len(val))
		for k := range val {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		buf.WriteString("<struct>")
		for _, k := range keys {
			buf.WriteString("<member><name>")
			if err := xml.EscapeText(buf, []byte(k)); err != nil {
				return err
			}
			buf.WriteString("</name>")
			if err := encodeXMLRPCValue(buf, val[k]); err != nil {
				return err
			}
			buf.WriteString("</member>")
		}
		buf.WriteString("</struct>")
	default:
		return fmt.Errorf("unsupported xmlrpc parameter type %T", v)
	}
	buf.WriteString("</value>")
	return nil
}

// DecodeXMLRPCResponse 解码 XML-RPC methodResponse，返回顶层参数值（若服务端返回 fault 则返回 *XMLRPCFault）。
func DecodeXMLRPCResponse(raw []byte) (any, error) {
	dec := xml.NewDecoder(bytes.NewReader(raw))
	for {
		tok, err := dec.Token()
		if err != nil {
			return nil, fmt.Errorf("xmlrpc: 解析响应失败: %w", err)
		}
		start, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		switch start.Name.Local {
		case "params":
			var values []any
			for {
				t, err := dec.Token()
				if err != nil {
					return nil, err
				}
				switch elem := t.(type) {
				case xml.StartElement:
					if elem.Name.Local == "value" {
						v, err := decodeXMLRPCValue(dec)
						if err != nil {
							return nil, err
						}
						values = append(values, v)
					}
				case xml.EndElement:
					if elem.Name.Local == "params" {
						if len(values) == 1 {
							return values[0], nil
						}
						return values, nil
					}
				}
			}
		case "fault":
			for {
				t, err := dec.Token()
				if err != nil {
					return nil, err
				}
				if elem, ok := t.(xml.StartElement); ok && elem.Name.Local == "value" {
					v, err := decodeXMLRPCValue(dec)
					if err != nil {
						return nil, err
					}
					faultMap, _ := v.(map[string]any)
					return nil, &XMLRPCFault{
						Code:    int(xmlrpcToInt64(faultMap["faultCode"])),
						Message: xmlrpcToString(faultMap["faultString"]),
					}
				}
			}
		}
	}
}

func decodeXMLRPCValue(dec *xml.Decoder) (any, error) {
	var textBuf strings.Builder
	hasChild := false
	var result any

	for {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		switch elem := tok.(type) {
		case xml.CharData:
			if !hasChild {
				textBuf.Write(elem)
			}
		case xml.StartElement:
			hasChild = true
			switch elem.Name.Local {
			case "string", "dateTime.iso8601":
				s, err := readXMLElementText(dec, elem.Name.Local)
				if err != nil {
					return nil, err
				}
				result = s
			case "i4", "int", "i8", "ex:i8":
				s, err := readXMLElementText(dec, elem.Name.Local)
				if err != nil {
					return nil, err
				}
				n, perr := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
				if perr != nil {
					return nil, fmt.Errorf("xmlrpc: invalid int %q: %w", s, perr)
				}
				result = n
			case "boolean":
				s, err := readXMLElementText(dec, elem.Name.Local)
				if err != nil {
					return nil, err
				}
				trimmed := strings.TrimSpace(s)
				result = trimmed == "1" || strings.EqualFold(trimmed, "true")
			case "double":
				s, err := readXMLElementText(dec, elem.Name.Local)
				if err != nil {
					return nil, err
				}
				f, perr := strconv.ParseFloat(strings.TrimSpace(s), 64)
				if perr != nil {
					return nil, fmt.Errorf("xmlrpc: invalid double %q: %w", s, perr)
				}
				result = f
			case "base64":
				s, err := readXMLElementText(dec, elem.Name.Local)
				if err != nil {
					return nil, err
				}
				cleaned := strings.Map(func(r rune) rune {
					if r == ' ' || r == '\n' || r == '\r' || r == '\t' {
						return -1
					}
					return r
				}, s)
				b, berr := base64.StdEncoding.DecodeString(cleaned)
				if berr != nil {
					return nil, fmt.Errorf("xmlrpc: invalid base64: %w", berr)
				}
				result = b
			case "array":
				arr, err := decodeXMLRPCArray(dec)
				if err != nil {
					return nil, err
				}
				result = arr
			case "struct":
				m, err := decodeXMLRPCStruct(dec)
				if err != nil {
					return nil, err
				}
				result = m
			case "nil", "ex:nil":
				if err := dec.Skip(); err != nil {
					return nil, err
				}
				result = nil
			default:
				s, err := readXMLElementText(dec, elem.Name.Local)
				if err != nil {
					return nil, err
				}
				result = s
			}
		case xml.EndElement:
			if elem.Name.Local == "value" {
				if !hasChild {
					return textBuf.String(), nil
				}
				return result, nil
			}
		}
	}
}

func readXMLElementText(dec *xml.Decoder, endName string) (string, error) {
	var sb strings.Builder
	for {
		tok, err := dec.Token()
		if err != nil {
			return "", err
		}
		switch elem := tok.(type) {
		case xml.CharData:
			sb.Write(elem)
		case xml.EndElement:
			if elem.Name.Local == endName {
				return sb.String(), nil
			}
		}
	}
}

func decodeXMLRPCArray(dec *xml.Decoder) ([]any, error) {
	out := make([]any, 0)
	for {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		switch elem := tok.(type) {
		case xml.StartElement:
			if elem.Name.Local == "value" {
				v, err := decodeXMLRPCValue(dec)
				if err != nil {
					return nil, err
				}
				out = append(out, v)
			}
		case xml.EndElement:
			if elem.Name.Local == "array" {
				return out, nil
			}
		}
	}
}

func decodeXMLRPCStruct(dec *xml.Decoder) (map[string]any, error) {
	out := make(map[string]any)
	var curName string
	for {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		switch elem := tok.(type) {
		case xml.StartElement:
			switch elem.Name.Local {
			case "name":
				name, err := readXMLElementText(dec, "name")
				if err != nil {
					return nil, err
				}
				curName = name
			case "value":
				v, err := decodeXMLRPCValue(dec)
				if err != nil {
					return nil, err
				}
				out[curName] = v
				curName = ""
			}
		case xml.EndElement:
			if elem.Name.Local == "struct" {
				return out, nil
			}
		}
	}
}

// RTorrentClient 实现纯 Go rTorrent XML-RPC（HTTP/HTTPS 与 SCGI 直连）下载器驱动。
type RTorrentClient struct {
	cfg      InstanceConfig
	endpoint string
	isSCGI   bool
	scgiAddr string
	client   *http.Client
	mu       sync.Mutex
}

// NewRTorrentClient 构造 rTorrent XML-RPC 客户端。
func NewRTorrentClient(cfg InstanceConfig, httpClient *http.Client) (*RTorrentClient, error) {
	rawTarget := firstNonEmpty(cfg.BaseURL, cfg.Host)
	if rawTarget == "" {
		return nil, fmt.Errorf("%w: rTorrent 缺少 base_url 或 host", ErrInvalidConfig)
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 30 * time.Second
	}
	client := httpClient
	if client == nil {
		client = &http.Client{Timeout: cfg.Timeout}
	}

	if strings.HasPrefix(strings.ToLower(rawTarget), "scgi://") {
		u, err := url.Parse(rawTarget)
		if err != nil || u.Hostname() == "" {
			return nil, fmt.Errorf("%w: 非法 SCGI 地址", ErrInvalidConfig)
		}
		port := u.Port()
		if port == "" {
			if cfg.Port > 0 {
				port = strconv.Itoa(cfg.Port)
			} else {
				port = "5000"
			}
		}
		return &RTorrentClient{
			cfg:      cfg,
			endpoint: rawTarget,
			isSCGI:   true,
			scgiAddr: net.JoinHostPort(u.Hostname(), port),
			client:   client,
		}, nil
	}

	endpoint, err := resolveBaseURL(cfg, "/RPC2")
	if err != nil {
		return nil, err
	}
	return &RTorrentClient{
		cfg:      cfg,
		endpoint: endpoint,
		client:   client,
	}, nil
}

func (r *RTorrentClient) Name() string { return r.cfg.Name }
func (r *RTorrentClient) Type() string { return TypeRTorrent }

func (r *RTorrentClient) callXMLRPC(ctx context.Context, method string, params ...any) (any, error) {
	reqBody, err := EncodeXMLRPCMethodCall(method, params...)
	if err != nil {
		return nil, &DriverError{Driver: TypeRTorrent, Message: fmt.Sprintf("编码 XML-RPC 失败: %v", err)}
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	var respBody []byte
	if r.isSCGI {
		respBody, err = r.doSCGI(ctx, reqBody)
	} else {
		respBody, err = r.doHTTP(ctx, reqBody)
	}
	if err != nil {
		return nil, err
	}
	val, err := DecodeXMLRPCResponse(respBody)
	if err != nil {
		return nil, &DriverError{Driver: TypeRTorrent, Message: err.Error()}
	}
	return val, nil
}

func (r *RTorrentClient) doHTTP(ctx context.Context, body []byte) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, &DriverError{Driver: TypeRTorrent, Message: "构造 XML-RPC HTTP 请求失败"}
	}
	req.Header.Set("Content-Type", "text/xml; charset=utf-8")
	if r.cfg.Username != "" || r.cfg.Password != "" {
		req.SetBasicAuth(r.cfg.Username, r.cfg.Password)
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return nil, &DriverError{Driver: TypeRTorrent, Message: "rTorrent HTTP 连接失败"}
	}
	defer resp.Body.Close()

	raw, rerr := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if rerr != nil {
		return nil, &DriverError{Driver: TypeRTorrent, Message: "读取 rTorrent HTTP 响应失败"}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &DriverError{
			Driver:     TypeRTorrent,
			Message:    fmt.Sprintf("rTorrent HTTP %d", resp.StatusCode),
			StatusCode: resp.StatusCode,
		}
	}
	return raw, nil
}

func (r *RTorrentClient) doSCGI(ctx context.Context, body []byte) ([]byte, error) {
	dialer := &net.Dialer{Timeout: r.cfg.Timeout}
	conn, err := dialer.DialContext(ctx, "tcp", r.scgiAddr)
	if err != nil {
		return nil, &DriverError{Driver: TypeRTorrent, Message: "rTorrent SCGI 连接失败"}
	}
	defer conn.Close()

	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	} else {
		_ = conn.SetDeadline(time.Now().Add(r.cfg.Timeout))
	}

	headers := fmt.Sprintf("CONTENT_LENGTH\x00%d\x00SCGI\x001\x00REQUEST_METHOD\x00POST\x00REQUEST_URI\x00/RPC2\x00", len(body))
	netstring := fmt.Sprintf("%d:%s,", len(headers), headers)
	if _, err := conn.Write(append([]byte(netstring), body...)); err != nil {
		return nil, &DriverError{Driver: TypeRTorrent, Message: "rTorrent SCGI 发送失败"}
	}
	raw, err := io.ReadAll(io.LimitReader(conn, 16<<20))
	if err != nil {
		return nil, &DriverError{Driver: TypeRTorrent, Message: "rTorrent SCGI 读取失败"}
	}
	if idx := bytes.Index(raw, []byte("\r\n\r\n")); idx >= 0 {
		return raw[idx+4:], nil
	}
	return raw, nil
}

func escapeRTorrentArg(val string) string {
	cleaned := strings.NewReplacer("\x00", "", "\r", "", "\n", "").Replace(val)
	cleaned = strings.ReplaceAll(cleaned, `\`, `\\`)
	cleaned = strings.ReplaceAll(cleaned, `"`, `\"`)
	return cleaned
}

func toRTorrentRPCHash(h string) string {
	return strings.ToUpper(strings.TrimSpace(h))
}

// Ping 调用 system.client_version 检查 rTorrent 连通性。
func (r *RTorrentClient) Ping(ctx context.Context) (string, error) {
	val, err := r.callXMLRPC(ctx, "system.client_version")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(xmlrpcToString(val)), nil
}

// ListTorrents 通过 d.multicall2 批量查询种子属性（含标签 custom1、保存目录与内容路径）。
func (r *RTorrentClient) ListTorrents(ctx context.Context, filter ListFilter) ([]TorrentItem, error) {
	val, err := r.callXMLRPC(
		ctx,
		"d.multicall2",
		"",
		"main",
		"d.hash=",
		"d.name=",
		"d.size_bytes=",
		"d.completed_bytes=",
		"d.down.rate=",
		"d.up.rate=",
		"d.state=",
		"d.complete=",
		"d.directory=",
		"d.custom1=",
		"d.is_active=",
		"d.is_open=",
		"d.ratio=",
		"d.base_path=",
		"d.creation_date=",
	)
	if err != nil {
		return nil, err
	}
	rows, ok := val.([]any)
	if !ok {
		return nil, &DriverError{Driver: TypeRTorrent, Message: "d.multicall2 返回非数组结构"}
	}

	hashSet := make(map[string]struct{}, len(filter.Hashes))
	for _, h := range filter.Hashes {
		if nh := NormalizeHash(h); nh != "" {
			hashSet[nh] = struct{}{}
		}
	}
	reqTags := NormalizeTags(filter.Tags)
	statusFilter := strings.ToLower(strings.TrimSpace(filter.Status))

	out := make([]TorrentItem, 0, len(rows))
	for _, rawRow := range rows {
		cols, ok := rawRow.([]any)
		if !ok || len(cols) < 14 {
			continue
		}
		hash := NormalizeHash(xmlrpcToString(cols[0]))
		name := xmlrpcToString(cols[1])
		totalSize := xmlrpcToInt64(cols[2])
		completed := xmlrpcToInt64(cols[3])
		dlRate := max(int64(0), xmlrpcToInt64(cols[4]))
		upRate := max(int64(0), xmlrpcToInt64(cols[5]))
		state := xmlrpcToInt64(cols[6])    // 0=stopped, 1=started
		complete := xmlrpcToInt64(cols[7]) // 0=incomplete, 1=complete
		directory := xmlrpcToString(cols[8])
		custom1 := xmlrpcToString(cols[9])
		if decoded, uerr := url.QueryUnescape(custom1); uerr == nil {
			custom1 = decoded
		}
		ratio := float64(xmlrpcToInt64(cols[12])) / 1000.0
		basePath := xmlrpcToString(cols[13])
		var addedOn int64
		if len(cols) > 14 {
			addedOn = xmlrpcToInt64(cols[14])
		}

		var progress float64
		if totalSize > 0 {
			progress = math.Round(float64(completed)/float64(totalSize)*10000.0) / 100.0
			if progress > 100 {
				progress = 100
			}
		}

		isPaused := state == 0
		isCompleted := complete == 1
		isStalled := !isCompleted && !isPaused && dlRate == 0

		normState := "downloading"
		rawState := "started"
		switch {
		case isPaused:
			normState = "paused"
			rawState = "stopped"
		case isCompleted:
			normState = "seeding"
			rawState = "complete"
		case isStalled:
			normState = "stalled"
		}

		tags := NormalizeTags([]string{custom1})
		if len(hashSet) > 0 {
			if _, ok := hashSet[hash]; !ok {
				continue
			}
		}
		if len(reqTags) > 0 && !containsAllTags(tags, reqTags) {
			continue
		}
		switch statusFilter {
		case "completed", "seeding":
			if !isCompleted {
				continue
			}
		case "downloading":
			if isCompleted || isPaused {
				continue
			}
		case "paused", "stopped":
			if !isPaused {
				continue
			}
		case "stalled":
			if !isStalled {
				continue
			}
		}

		out = append(out, TorrentItem{
			Downloader:    r.cfg.Name,
			Hash:          hash,
			Name:          name,
			Size:          totalSize,
			Completed:     completed,
			Progress:      progress,
			State:         normState,
			RawState:      rawState,
			SavePath:      directory,
			ContentPath:   basePath,
			Tags:          tags,
			Ratio:         ratio,
			DownloadSpeed: dlRate,
			UploadSpeed:   upRate,
			AddedOn:       addedOn,
			IsCompleted:   isCompleted,
			IsPaused:      isPaused,
			IsStalled:     isStalled,
		})
	}
	return out, nil
}

// AddTorrent 使用 load.raw_start / load.raw（.torrent 二进制）或 load.start / load.normal（磁力/URL）添加种子。
func (r *RTorrentClient) AddTorrent(ctx context.Context, opts AddOptions) (*AddResult, error) {
	var commands []any
	if savePath := firstNonEmpty(opts.SavePath, r.cfg.SavePath); savePath != "" {
		commands = append(commands, fmt.Sprintf(`d.directory.set="%s"`, escapeRTorrentArg(savePath)))
	}
	if tags := NormalizeTags(opts.Tags); len(tags) > 0 {
		commands = append(commands, fmt.Sprintf(`d.custom1.set="%s"`, escapeRTorrentArg(strings.Join(tags, ","))))
	}

	expectedHash, _ := ExtractInfoHash(opts.TorrentBytes, firstNonEmpty(opts.Magnet, opts.URL))

	if len(opts.TorrentBytes) > 0 && !bytes.HasPrefix(bytes.ToLower(bytes.TrimSpace(opts.TorrentBytes)), []byte("magnet:")) {
		method := "load.raw_start"
		if opts.Paused {
			method = "load.raw"
		}
		params := make([]any, 0, 2+len(commands))
		params = append(params, "", XMLRPCBinary(opts.TorrentBytes))
		params = append(params, commands...)
		if _, err := r.callXMLRPC(ctx, method, params...); err != nil {
			return nil, err
		}
		return &AddResult{Hash: expectedHash}, nil
	}

	uri := firstNonEmpty(opts.Magnet, opts.URL)
	if uri == "" && len(opts.TorrentBytes) > 0 {
		uri = strings.TrimSpace(string(opts.TorrentBytes))
	}
	if uri == "" {
		return nil, &DriverError{Driver: TypeRTorrent, Message: "缺少 torrent 字节、磁力或下载 URL"}
	}
	method := "load.start"
	if opts.Paused {
		method = "load.normal"
	}
	params := make([]any, 0, 2+len(commands))
	params = append(params, "", uri)
	params = append(params, commands...)
	if _, err := r.callXMLRPC(ctx, method, params...); err != nil {
		return nil, err
	}
	return &AddResult{Hash: expectedHash}, nil
}

// StartTorrents 调用 d.start 启动种子（对外小写 hash 自动转大写 RPC hash）。
func (r *RTorrentClient) StartTorrents(ctx context.Context, hashes []string) error {
	for _, h := range normalizeHashes(hashes) {
		if _, err := r.callXMLRPC(ctx, "d.start", toRTorrentRPCHash(h)); err != nil {
			return err
		}
	}
	return nil
}

// StopTorrents 调用 d.stop 停止种子。
func (r *RTorrentClient) StopTorrents(ctx context.Context, hashes []string) error {
	for _, h := range normalizeHashes(hashes) {
		if _, err := r.callXMLRPC(ctx, "d.stop", toRTorrentRPCHash(h)); err != nil {
			return err
		}
	}
	return nil
}

// RemoveTorrents 调用 d.erase 删种；若 deleteFiles=true 先查询 d.base_path 映射后安全删除并回溯清理空目录。
func (r *RTorrentClient) RemoveTorrents(ctx context.Context, hashes []string, deleteFiles bool) (*DeleteResult, error) {
	clean := normalizeHashes(hashes)
	if len(clean) == 0 {
		return &DeleteResult{}, nil
	}

	var cleanupDirs []string
	for _, h := range clean {
		rpcHash := toRTorrentRPCHash(h)
		var basePath string
		if deleteFiles {
			if val, err := r.callXMLRPC(ctx, "d.base_path", rpcHash); err == nil {
				basePath = strings.TrimSpace(xmlrpcToString(val))
			}
		}
		if _, err := r.callXMLRPC(ctx, "d.erase", rpcHash); err != nil {
			return nil, err
		}
		if deleteFiles && basePath != "" {
			mapped := ApplyPathMappingsToLocal(basePath, r.cfg.PathMappings)
			if isSafeDeletePath(mapped, r.cfg.DownloadRoot) {
				if info, statErr := os.Stat(mapped); statErr == nil {
					if info.IsDir() {
						_ = os.RemoveAll(mapped)
						cleanupDirs = append(cleanupDirs, filepath.Dir(mapped))
					} else {
						_ = os.Remove(mapped)
						cleanupDirs = append(cleanupDirs, filepath.Dir(mapped))
					}
				}
			}
		}
	}

	removedDirs := 0
	if deleteFiles && len(cleanupDirs) > 0 && strings.TrimSpace(r.cfg.DownloadRoot) != "" {
		removedDirs = CleanupEmptyDirTree(cleanupDirs, r.cfg.DownloadRoot)
	}
	return &DeleteResult{
		DeletedCount: len(clean),
		RemovedDirs:  removedDirs,
	}, nil
}

func isSafeDeletePath(targetPath, downloadRoot string) bool {
	if strings.TrimSpace(targetPath) == "" {
		return false
	}
	canon := canonicalPath(targetPath)
	if canon == filepath.Dir(canon) {
		return false
	}
	// 若配置了 DownloadRoot，严格限定在 DownloadRoot 子树内部
	if strings.TrimSpace(downloadRoot) != "" {
		root := canonicalPath(downloadRoot)
		rel, err := filepath.Rel(root, canon)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return false
		}
		return true
	}
	// 未配置 DownloadRoot 时防止误删浅层根路径（如 /、/tmp、/data）
	parts := strings.Split(strings.Trim(filepath.ToSlash(canon), "/"), "/")
	return len(parts) > 2
}

// SetTorrentTags 通过 d.custom1.set 设置 rTorrent 标签（appendMode=true 先读后合并）。
func (r *RTorrentClient) SetTorrentTags(ctx context.Context, hashes []string, tags []string, appendMode bool) error {
	clean := normalizeHashes(hashes)
	if len(clean) == 0 {
		return nil
	}
	targetTags := NormalizeTags(tags)
	for _, h := range clean {
		rpcHash := toRTorrentRPCHash(h)
		finalTags := targetTags
		if appendMode {
			if val, err := r.callXMLRPC(ctx, "d.custom1", rpcHash); err == nil {
				cur := xmlrpcToString(val)
				if dec, uerr := url.QueryUnescape(cur); uerr == nil {
					cur = dec
				}
				finalTags = NormalizeTags(append(NormalizeTags([]string{cur}), targetTags...))
			}
		}
		if _, err := r.callXMLRPC(ctx, "d.custom1.set", rpcHash, strings.Join(finalTags, ",")); err != nil {
			return err
		}
	}
	return nil
}

// SetTorrentCategory rTorrent 使用 custom1 统一承载标签/分类，追加写入 custom1。
func (r *RTorrentClient) SetTorrentCategory(ctx context.Context, hashes []string, category string) error {
	cat := strings.TrimSpace(category)
	if cat == "" {
		return nil
	}
	return r.SetTorrentTags(ctx, hashes, []string{cat}, true)
}

// SetSpeedLimit 设置 rTorrent 全局限速（KB/s）。
func (r *RTorrentClient) SetSpeedLimit(ctx context.Context, limit SpeedLimit) error {
	if limit.DownloadKBps != nil {
		if _, err := r.callXMLRPC(ctx, "throttle.global_down.max_rate.set_kb", "", max(int64(0), *limit.DownloadKBps)); err != nil {
			return err
		}
	}
	if limit.UploadKBps != nil {
		if _, err := r.callXMLRPC(ctx, "throttle.global_up.max_rate.set_kb", "", max(int64(0), *limit.UploadKBps)); err != nil {
			return err
		}
	}
	return nil
}

// GetTransferStats 获取 rTorrent 全局上下行速率。
func (r *RTorrentClient) GetTransferStats(ctx context.Context) (*TransferStats, error) {
	dlVal, err := r.callXMLRPC(ctx, "throttle.global_down.rate")
	if err != nil {
		return nil, err
	}
	upVal, err := r.callXMLRPC(ctx, "throttle.global_up.rate")
	if err != nil {
		return nil, err
	}
	return &TransferStats{
		DownloadSpeed: max(int64(0), xmlrpcToInt64(dlVal)),
		UploadSpeed:   max(int64(0), xmlrpcToInt64(upVal)),
	}, nil
}

// GetTorrentFiles 调用 f.multicall 获取种子文件列表。
func (r *RTorrentClient) GetTorrentFiles(ctx context.Context, hash string) ([]TorrentFile, error) {
	nh := NormalizeHash(hash)
	if nh == "" {
		return nil, &DriverError{Driver: TypeRTorrent, Message: "缺少种子 hash"}
	}
	val, err := r.callXMLRPC(ctx, "f.multicall", toRTorrentRPCHash(nh), "", "f.path=", "f.size_bytes=", "f.completed_chunks=", "f.size_chunks=", "f.priority=")
	if err != nil {
		return nil, err
	}
	rows, ok := val.([]any)
	if !ok {
		return nil, errors.New("f.multicall 返回非数组")
	}
	out := make([]TorrentFile, 0, len(rows))
	for i, raw := range rows {
		cols, ok := raw.([]any)
		if !ok || len(cols) < 5 {
			continue
		}
		comp := xmlrpcToInt64(cols[2])
		total := xmlrpcToInt64(cols[3])
		var pct float64
		if total > 0 {
			pct = math.Round(float64(comp)/float64(total)*10000.0) / 100.0
		}
		prio := int(xmlrpcToInt64(cols[4]))
		out = append(out, TorrentFile{
			Index:    i,
			Name:     xmlrpcToString(cols[0]),
			Size:     xmlrpcToInt64(cols[1]),
			Progress: pct,
			Priority: prio,
			Wanted:   prio > 0,
		})
	}
	return out, nil
}

// SetWantedFiles 设置 rTorrent 单个文件下载优先级并刷新优先级。
func (r *RTorrentClient) SetWantedFiles(ctx context.Context, hash string, wantedIDs []int, unwantedIDs []int) error {
	nh := NormalizeHash(hash)
	if nh == "" {
		return &DriverError{Driver: TypeRTorrent, Message: "缺少种子 hash"}
	}
	rpcHash := toRTorrentRPCHash(nh)
	for _, idx := range unwantedIDs {
		if _, err := r.callXMLRPC(ctx, "f.priority.set", fmt.Sprintf("%s:f%d", rpcHash, idx), 0); err != nil {
			return err
		}
	}
	for _, idx := range wantedIDs {
		if _, err := r.callXMLRPC(ctx, "f.priority.set", fmt.Sprintf("%s:f%d", rpcHash, idx), 1); err != nil {
			return err
		}
	}
	if len(wantedIDs) > 0 || len(unwantedIDs) > 0 {
		_, err := r.callXMLRPC(ctx, "d.update_priorities", rpcHash)
		return err
	}
	return nil
}

// Reannounce 调用 d.tracker_announce 强制向 Tracker 汇报。
func (r *RTorrentClient) Reannounce(ctx context.Context, hashes []string) error {
	for _, h := range normalizeHashes(hashes) {
		if _, err := r.callXMLRPC(ctx, "d.tracker_announce", toRTorrentRPCHash(h)); err != nil {
			return err
		}
	}
	return nil
}

func xmlrpcToString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case []byte:
		return string(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case int:
		return strconv.Itoa(x)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(x)
	default:
		return fmt.Sprint(x)
	}
}

func xmlrpcToInt64(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case int:
		return int64(x)
	case float64:
		return int64(x)
	case string:
		n, _ := strconv.ParseInt(strings.TrimSpace(x), 10, 64)
		return n
	case bool:
		if x {
			return 1
		}
		return 0
	default:
		return 0
	}
}
