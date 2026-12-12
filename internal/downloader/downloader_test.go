package downloader

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func buildSampleTorrent(t *testing.T, name string) ([]byte, string) {
	t.Helper()
	info := map[string]any{
		"name":         name,
		"piece length": int64(262144),
		"pieces":       bytes.Repeat([]byte{0xab}, 20),
		"length":       int64(1048576),
		"private":      int64(1),
	}
	rawInfo, err := BencodeEncode(info)
	if err != nil {
		t.Fatalf("BencodeEncode info 失败: %v", err)
	}
	sum := sha1.Sum(rawInfo)
	expectedHash := hex.EncodeToString(sum[:])

	meta := map[string]any{
		"announce": "https://tracker.example.test/announce",
		"info":     info,
	}
	torrentBytes, err := BencodeEncode(meta)
	if err != nil {
		t.Fatalf("BencodeEncode meta 失败: %v", err)
	}
	return torrentBytes, expectedHash
}

func TestBencodeAndInfoHash(t *testing.T) {
	torrentBytes, expectedHash := buildSampleTorrent(t, "Demo.2025.2160p.mkv")

	decoded, err := BencodeDecode(torrentBytes)
	if err != nil {
		t.Fatalf("BencodeDecode 失败: %v", err)
	}
	root, ok := decoded.(map[string]any)
	if !ok {
		t.Fatalf("期望顶层字典，得到 %T", decoded)
	}
	if root["announce"] != "https://tracker.example.test/announce" {
		t.Fatalf("announce 不匹配: %v", root["announce"])
	}

	rawInfo, err := ExtractRawInfoBytes(torrentBytes)
	if err != nil {
		t.Fatalf("ExtractRawInfoBytes 失败: %v", err)
	}
	if !bytes.HasPrefix(rawInfo, []byte("d")) || !bytes.HasSuffix(rawInfo, []byte("e")) {
		t.Fatalf("提取的 raw info 不是完整 bencode 字典")
	}

	gotHash, err := ComputeTorrentInfoHash(torrentBytes)
	if err != nil {
		t.Fatalf("ComputeTorrentInfoHash 失败: %v", err)
	}
	if gotHash != expectedHash || len(gotHash) != 40 {
		t.Fatalf("InfoHash 不匹配: got=%s want=%s", gotHash, expectedHash)
	}

	// 验证磁力链接 40 位 hex（大写归一化小写）与 32 位 Base32 自动解码
	hexMagnet := "magnet:?xt=urn:btih:" + strings.ToUpper(expectedHash) + "&dn=Demo"
	gotFromHex, err := ExtractMagnetInfoHash(hexMagnet)
	if err != nil || gotFromHex != expectedHash {
		t.Fatalf("Hex 磁力提取失败: got=%s err=%v", gotFromHex, err)
	}

	rawHashBytes, _ := hex.DecodeString(expectedHash)
	b32Hash := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(rawHashBytes)
	b32Magnet := "magnet:?xt=urn:btih:" + strings.ToLower(b32Hash) + "&dn=Demo"
	gotFromB32, err := ExtractMagnetInfoHash(b32Magnet)
	if err != nil || gotFromB32 != expectedHash {
		t.Fatalf("Base32 磁力解码失败: got=%s want=%s err=%v", gotFromB32, expectedHash, err)
	}
}

func TestQBittorrentFallbackReloginAddAndEmptyDirCleanup(t *testing.T) {
	ctx := context.Background()
	tmpRoot := t.TempDir()
	nestedDir := filepath.Join(tmpRoot, "movie", "sub")
	if err := os.MkdirAll(nestedDir, 0o755); err != nil {
		t.Fatalf("创建临时目录失败: %v", err)
	}
	// 在根目录放一个无关文件，确保根目录与兄弟目录绝不被误删
	siblingDir := filepath.Join(tmpRoot, "keep")
	if err := os.MkdirAll(siblingDir, 0o755); err != nil {
		t.Fatalf("创建兄弟目录失败: %v", err)
	}
	if err := os.WriteFile(filepath.Join(siblingDir, "keep.txt"), []byte("ok"), 0o644); err != nil {
		t.Fatalf("写入保护文件失败: %v", err)
	}

	torrentBytes, expectedHash := buildSampleTorrent(t, "Sample.2025.mkv")

	var loginCount int32
	var forceExpired int32 = 1
	var stopAttemptPaths []string
	var startAttemptPaths []string
	var addedMultipart bool
	var addedCategory string
	var downLimitGot string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/auth/login":
			atomic.AddInt32(&loginCount, 1)
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: "mock-sid", Path: "/"})
			_, _ = w.Write([]byte("Ok."))
		case "/api/v2/app/version":
			// 首次请求模拟会话过期 403，触发自动重登
			if atomic.CompareAndSwapInt32(&forceExpired, 1, 0) {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte("Forbidden"))
				return
			}
			_, _ = w.Write([]byte("v4.6.7"))
		case "/api/v2/torrents/info":
			resp := []map[string]any{
				{
					"hash":          expectedHash,
					"name":          "Sample.2025.mkv",
					"size":          1048576,
					"completed":     1048576,
					"progress":      1.0,
					"state":         "uploading",
					"save_path":     "/downloads/movie/sub",
					"content_path":  "/downloads/movie/sub/Sample.2025.mkv",
					"category":      "movies",
					"tags":          "MoviePilot, keep-me",
					"ratio":         2.5,
					"dlspeed":       0,
					"upspeed":       512000,
					"added_on":      1700000000,
					"completion_on": 1700000500,
					"last_activity": 1700000900,
				},
				{
					"hash":          "1111111111111111111111111111111111111111",
					"name":          "Stalled.Show.S01E01.mkv",
					"size":          2048000,
					"completed":     102400,
					"progress":      0.05,
					"state":         "stalledDL",
					"save_path":     "/downloads/tv",
					"content_path":  "/downloads/tv/Stalled.Show.S01E01.mkv",
					"category":      "tv",
					"tags":          "exclude-transfer",
					"ratio":         0.0,
					"dlspeed":       0,
					"upspeed":       0,
					"added_on":      1600000000,
				},
			}
			_ = json.NewEncoder(w).Encode(resp)
		case "/api/v2/torrents/add":
			if err := r.ParseMultipartForm(4 << 20); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if files := r.MultipartForm.File["torrents"]; len(files) == 1 {
				addedMultipart = true
			}
			addedCategory = r.FormValue("category")
			_, _ = w.Write([]byte("Ok."))
		case "/api/v2/torrents/stop", "/api/v2/torrents/stop/":
			stopAttemptPaths = append(stopAttemptPaths, r.URL.Path)
			// 模拟 qB 4.x 不存在 /stop，触发向 /pause 回退
			w.WriteHeader(http.StatusNotFound)
		case "/api/v2/torrents/pause":
			stopAttemptPaths = append(stopAttemptPaths, r.URL.Path)
			w.WriteHeader(http.StatusOK)
		case "/api/v2/torrents/start", "/api/v2/torrents/start/":
			startAttemptPaths = append(startAttemptPaths, r.URL.Path)
			// 模拟 qB 4.x 不存在 /start，触发向 /resume 回退
			w.WriteHeader(http.StatusNotFound)
		case "/api/v2/torrents/resume":
			startAttemptPaths = append(startAttemptPaths, r.URL.Path)
			w.WriteHeader(http.StatusOK)
		case "/api/v2/torrents/delete":
			w.WriteHeader(http.StatusOK)
		case "/api/v2/transfer/setDownloadLimit":
			_ = r.ParseForm()
			downLimitGot = r.FormValue("limit")
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	mgr := NewMultiManager(srv.Client())
	drv, err := mgr.Register(InstanceConfig{
		Name:                "qb-main",
		Type:                TypeQBittorrent,
		BaseURL:             srv.URL,
		Username:            "admin",
		Password:            "secret-pass",
		Default:             true,
		DownloadRoot:        tmpRoot,
		PathMappings:        []PathMapping{{RemotePrefix: "/downloads", LocalPrefix: tmpRoot}},
		TransferExcludeTags: []string{"exclude-transfer"},
	})
	if err != nil {
		t.Fatalf("注册 qB 驱动失败: %v", err)
	}

	ver, err := drv.Ping(ctx)
	if err != nil || ver != "v4.6.7" {
		t.Fatalf("qB Ping 失败: ver=%q err=%v", ver, err)
	}
	if atomic.LoadInt32(&loginCount) != 2 {
		t.Fatalf("期望 403 自动重登后共登录 2 次，实际=%d", atomic.LoadInt32(&loginCount))
	}

	addRes, err := drv.AddTorrent(ctx, AddOptions{
		TorrentBytes: torrentBytes,
		FileName:     "sample.torrent",
		Category:     "movies",
		Tags:         []string{"MoviePilot"},
	})
	if err != nil || !addedMultipart || addRes.Hash != expectedHash || addedCategory != "movies" {
		t.Fatalf("qB AddTorrent 失败: res=%+v multipart=%v cat=%s err=%v", addRes, addedMultipart, addedCategory, err)
	}

	// 验证三级回退：/stop -> /pause 与 /start -> /resume
	if err := drv.StopTorrents(ctx, []string{expectedHash}); err != nil {
		t.Fatalf("qB StopTorrents 回退失败: %v", err)
	}
	if len(stopAttemptPaths) < 3 || stopAttemptPaths[len(stopAttemptPaths)-1] != "/api/v2/torrents/pause" {
		t.Fatalf("qB Stop 回退路径不符预期: %v", stopAttemptPaths)
	}
	if err := drv.StartTorrents(ctx, []string{expectedHash}); err != nil {
		t.Fatalf("qB StartTorrents 回退失败: %v", err)
	}
	if len(startAttemptPaths) < 3 || startAttemptPaths[len(startAttemptPaths)-1] != "/api/v2/torrents/resume" {
		t.Fatalf("qB Start 回退路径不符预期: %v", startAttemptPaths)
	}

	// 验证 MultiManager 路径映射、TransferExcludeTags 与死种监测
	transferable, err := mgr.ListTransferableTorrents(ctx, "qb-main")
	if err != nil || len(transferable) != 1 {
		t.Fatalf("ListTransferableTorrents 结果异常: len=%d err=%v", len(transferable), err)
	}
	if transferable[0].MappedSavePath != filepath.ToSlash(nestedDir) {
		t.Fatalf("路径映射错误: got=%s want=%s", transferable[0].MappedSavePath, filepath.ToSlash(nestedDir))
	}
	stalled, err := mgr.FindStalledTorrents(ctx, "qb-main", 24*time.Hour, time.Unix(1700010000, 0))
	if err != nil || len(stalled) != 1 || stalled[0].Hash != "1111111111111111111111111111111111111111" {
		t.Fatalf("死种检测失败: stalled=%+v err=%v", stalled, err)
	}

	// 验证限速
	dlKB := int64(2048)
	if err := drv.SetSpeedLimit(ctx, SpeedLimit{DownloadKBps: &dlKB}); err != nil {
		t.Fatalf("SetSpeedLimit 失败: %v", err)
	}
	if downLimitGot != "2097152" {
		t.Fatalf("qB 限速单位转换错误: got=%s want=2097152", downLimitGot)
	}

	// 验证删种并在 DownloadRoot 安全边界内回溯清理空目录 movie/sub 与 movie，但不删 tmpRoot 或 keep
	delRes, err := drv.RemoveTorrents(ctx, []string{expectedHash}, true)
	if err != nil {
		t.Fatalf("RemoveTorrents 失败: %v", err)
	}
	if delRes.RemovedDirs != 2 {
		t.Fatalf("期望清理 2 层空目录 (sub + movie)，实际=%d", delRes.RemovedDirs)
	}
	if _, err := os.Stat(tmpRoot); err != nil {
		t.Fatalf("安全根目录不应被删除: %v", err)
	}
	if _, err := os.Stat(filepath.Join(siblingDir, "keep.txt")); err != nil {
		t.Fatalf("非空兄弟目录不应被删除: %v", err)
	}
}

func TestTransmission409SessionHandshakeAndCRUD(t *testing.T) {
	ctx := context.Background()
	const validSID = "tr-session-abc123"
	var conflictCount int32
	var lastMethod string
	var lastAuthUser, lastAuthPass string
	var setLabelsGot []string
	var speedArgs map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastAuthUser, lastAuthPass, _ = r.BasicAuth()
		if r.Header.Get(transmissionSessionHeader) != validSID {
			atomic.AddInt32(&conflictCount, 1)
			w.Header().Set(transmissionSessionHeader, validSID)
			w.WriteHeader(http.StatusConflict)
			return
		}
		var req trRPCRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		lastMethod = req.Method
		switch req.Method {
		case "session-get":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result":    "success",
				"arguments": map[string]any{"version": "4.0.6", "rename-partial-files": true},
			})
		case "torrent-add":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result": "success",
				"arguments": map[string]any{
					"torrent-added": map[string]any{
						"id":         7,
						"name":       "TR.Movie.mkv",
						"hashString": "ABCDEF0123456789ABCDEF0123456789ABCDEF01",
					},
				},
			})
		case "torrent-get":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result": "success",
				"arguments": map[string]any{
					"torrents": []map[string]any{
						{
							"id":            7,
							"name":          "TR.Movie.mkv",
							"status":        6,
							"labels":        []string{"old-tag"},
							"hashString":    "ABCDEF0123456789ABCDEF0123456789ABCDEF01",
							"totalSize":     5000000,
							"leftUntilDone": 0,
							"percentDone":   1.0,
							"addedDate":     1700000100,
							"uploadRatio":   1.8,
							"downloadDir":   "/tr/downloads",
						},
					},
				},
			})
		case "torrent-set":
			if rawLabels, ok := req.Arguments["labels"].([]any); ok {
				setLabelsGot = nil
				for _, l := range rawLabels {
					setLabelsGot = append(setLabelsGot, l.(string))
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"result": "success"})
		case "session-set":
			speedArgs = req.Arguments
			_ = json.NewEncoder(w).Encode(map[string]any{"result": "success"})
		case "torrent-start", "torrent-stop", "torrent-remove":
			_ = json.NewEncoder(w).Encode(map[string]any{"result": "success"})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"result": "unknown method"})
		}
	}))
	defer srv.Close()

	tr, err := NewTransmissionClient(InstanceConfig{
		Name:     "tr-main",
		Type:     TypeTransmission,
		BaseURL:  srv.URL + "/transmission/rpc",
		Username: "truser",
		Password: "trpassword",
	}, srv.Client())
	if err != nil {
		t.Fatalf("创建 TransmissionClient 失败: %v", err)
	}

	ver, err := tr.Ping(ctx)
	if err != nil || ver != "4.0.6" {
		t.Fatalf("TR Ping 失败: ver=%q err=%v", ver, err)
	}
	if atomic.LoadInt32(&conflictCount) != 1 {
		t.Fatalf("期望首次 409 握手仅触发 1 次，实际=%d", atomic.LoadInt32(&conflictCount))
	}
	if lastAuthUser != "truser" || lastAuthPass != "trpassword" {
		t.Fatalf("Basic Auth 未正确发送")
	}

	addRes, err := tr.AddTorrent(ctx, AddOptions{
		Magnet: "magnet:?xt=urn:btih:abcdef0123456789abcdef0123456789abcdef01",
		Tags:   []string{"anime"},
	})
	if err != nil || addRes.AlreadyExists || addRes.Hash != "abcdef0123456789abcdef0123456789abcdef01" {
		t.Fatalf("TR AddTorrent 失败: res=%+v err=%v", addRes, err)
	}

	// 追加标签应保留 old-tag 并合并 new-tag
	if err := tr.SetTorrentTags(ctx, []string{addRes.Hash}, []string{"new-tag"}, true); err != nil {
		t.Fatalf("TR SetTorrentTags 失败: %v", err)
	}
	if len(setLabelsGot) != 2 || setLabelsGot[0] != "old-tag" || setLabelsGot[1] != "new-tag" {
		t.Fatalf("TR 标签追加结果错误: %v", setLabelsGot)
	}

	upKB := int64(512)
	if err := tr.SetSpeedLimit(ctx, SpeedLimit{UploadKBps: &upKB}); err != nil {
		t.Fatalf("TR SetSpeedLimit 失败: %v", err)
	}
	if speedArgs["speed-limit-up-enabled"] != true || speedArgs["speed-limit-up"] != float64(512) {
		t.Fatalf("TR 限速参数错误: %+v", speedArgs)
	}

	if err := tr.StopTorrents(ctx, []string{addRes.Hash}); err != nil || lastMethod != "torrent-stop" {
		t.Fatalf("TR Stop 失败: method=%s err=%v", lastMethod, err)
	}
	if err := tr.StartTorrents(ctx, []string{addRes.Hash}); err != nil || lastMethod != "torrent-start" {
		t.Fatalf("TR Start 失败: method=%s err=%v", lastMethod, err)
	}
	if _, err := tr.RemoveTorrents(ctx, []string{addRes.Hash}, false); err != nil || lastMethod != "torrent-remove" {
		t.Fatalf("TR Remove 失败: method=%s err=%v", lastMethod, err)
	}
}

func TestRTorrentXMLRPCEncodeDecodeAndDriver(t *testing.T) {
	// 1. 纯 Go XML-RPC 编解码与 Fault 解析验证
	reqXML, err := EncodeXMLRPCMethodCall("load.raw_start", "", XMLRPCBinary([]byte("hello-torrent")), `d.custom1.set="tag1,tag2"`)
	if err != nil {
		t.Fatalf("EncodeXMLRPCMethodCall 失败: %v", err)
	}
	if !strings.Contains(string(reqXML), "<methodName>load.raw_start</methodName>") || !strings.Contains(string(reqXML), "<base64>") {
		t.Fatalf("编码后的 XML-RPC 缺少关键节点: %s", string(reqXML))
	}

	faultResp := `<?xml version="1.0"?><methodResponse><fault><value><struct><member><name>faultCode</name><value><int>-501</int></value></member><member><name>faultString</name><value><string>Unsupported target type</string></value></member></struct></value></fault></methodResponse>`
	if _, err := DecodeXMLRPCResponse([]byte(faultResp)); err == nil {
		t.Fatalf("期望解析 XMLRPCFault 错误，实际为 nil")
	} else {
		var fErr *XMLRPCFault
		if !errors.As(err, &fErr) || fErr.Code != -501 {
			t.Fatalf("Fault 解码不符预期: %v", err)
		}
	}

	// 2. httptest mock rTorrent HTTP XML-RPC 服务
	ctx := context.Background()
	var seenMethods []string
	var lastEraseHash string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		text := string(body)
		switch {
		case strings.Contains(text, "<methodName>system.client_version</methodName>"):
			seenMethods = append(seenMethods, "system.client_version")
			_, _ = w.Write([]byte(`<?xml version="1.0"?><methodResponse><params><param><value><string>0.9.8</string></value></param></params></methodResponse>`))
		case strings.Contains(text, "<methodName>d.multicall2</methodName>"):
			seenMethods = append(seenMethods, "d.multicall2")
			_, _ = w.Write([]byte(`<?xml version="1.0"?><methodResponse><params><param><value><array><data><value><array><data>` +
				`<value><string>AABBCCDDEEFF00112233445566778899AABBCCDD</string></value>` +
				`<value><string>Anime.S01E01.mkv</string></value>` +
				`<value><i8>1000000</i8></value>` +
				`<value><i8>1000000</i8></value>` +
				`<value><i8>0</i8></value>` +
				`<value><i8>20480</i8></value>` +
				`<value><i4>1</i4></value>` +
				`<value><i4>1</i4></value>` +
				`<value><string>/rt/downloads</string></value>` +
				`<value><string>anime,keep</string></value>` +
				`<value><i4>1</i4></value>` +
				`<value><i4>1</i4></value>` +
				`<value><i4>1500</i4></value>` +
				`<value><string>/rt/downloads/Anime.S01E01.mkv</string></value>` +
				`<value><i8>1700001234</i8></value>` +
				`</data></array></value></data></array></value></param></params></methodResponse>`))
		case strings.Contains(text, "<methodName>load.raw_start</methodName>"):
			seenMethods = append(seenMethods, "load.raw_start")
			_, _ = w.Write([]byte(`<?xml version="1.0"?><methodResponse><params><param><value><i4>0</i4></value></param></params></methodResponse>`))
		case strings.Contains(text, "<methodName>d.start</methodName>"):
			seenMethods = append(seenMethods, "d.start")
			_, _ = w.Write([]byte(`<?xml version="1.0"?><methodResponse><params><param><value><i4>0</i4></value></param></params></methodResponse>`))
		case strings.Contains(text, "<methodName>d.stop</methodName>"):
			seenMethods = append(seenMethods, "d.stop")
			_, _ = w.Write([]byte(`<?xml version="1.0"?><methodResponse><params><param><value><i4>0</i4></value></param></params></methodResponse>`))
		case strings.Contains(text, "<methodName>d.erase</methodName>"):
			seenMethods = append(seenMethods, "d.erase")
			if strings.Contains(text, "AABBCCDDEEFF00112233445566778899AABBCCDD") {
				lastEraseHash = "AABBCCDDEEFF00112233445566778899AABBCCDD"
			}
			_, _ = w.Write([]byte(`<?xml version="1.0"?><methodResponse><params><param><value><i4>0</i4></value></param></params></methodResponse>`))
		case strings.Contains(text, "<methodName>d.custom1.set</methodName>"):
			seenMethods = append(seenMethods, "d.custom1.set")
			_, _ = w.Write([]byte(`<?xml version="1.0"?><methodResponse><params><param><value><i4>0</i4></value></param></params></methodResponse>`))
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	rt, err := NewRTorrentClient(InstanceConfig{
		Name:    "rt-main",
		Type:    TypeRTorrent,
		BaseURL: srv.URL + "/RPC2",
	}, srv.Client())
	if err != nil {
		t.Fatalf("创建 RTorrentClient 失败: %v", err)
	}

	ver, err := rt.Ping(ctx)
	if err != nil || ver != "0.9.8" {
		t.Fatalf("rTorrent Ping 失败: ver=%q err=%v", ver, err)
	}

	items, err := rt.ListTorrents(ctx, ListFilter{Tags: []string{"anime"}})
	if err != nil || len(items) != 1 {
		t.Fatalf("rTorrent ListTorrents 失败: len=%d err=%v", len(items), err)
	}
	if items[0].Hash != "aabbccddeeff00112233445566778899aabbccdd" || items[0].Ratio != 1.5 || items[0].SavePath != "/rt/downloads" {
		t.Fatalf("rTorrent 解析条目不匹配: %+v", items[0])
	}

	torrentBytes, expectedHash := buildSampleTorrent(t, "RT.Demo.mkv")
	addRes, err := rt.AddTorrent(ctx, AddOptions{
		TorrentBytes: torrentBytes,
		SavePath:     "/rt/downloads",
		Tags:         []string{"anime"},
	})
	if err != nil || addRes.Hash != expectedHash {
		t.Fatalf("rTorrent AddTorrent 失败: res=%+v err=%v", addRes, err)
	}

	if err := rt.StopTorrents(ctx, []string{items[0].Hash}); err != nil {
		t.Fatalf("rTorrent Stop 失败: %v", err)
	}
	if err := rt.StartTorrents(ctx, []string{items[0].Hash}); err != nil {
		t.Fatalf("rTorrent Start 失败: %v", err)
	}
	if err := rt.SetTorrentTags(ctx, []string{items[0].Hash}, []string{"moviepilot"}, false); err != nil {
		t.Fatalf("rTorrent SetTorrentTags 失败: %v", err)
	}
	if _, err := rt.RemoveTorrents(ctx, []string{items[0].Hash}, false); err != nil {
		t.Fatalf("rTorrent Remove 失败: %v", err)
	}
	if lastEraseHash != "AABBCCDDEEFF00112233445566778899AABBCCDD" {
		t.Fatalf("期望 rTorrent d.erase 收到大写 Hash，实际=%s", lastEraseHash)
	}
}

func TestQBittorrentClientAPIKeyAuth(t *testing.T) {
	ctx := context.Background()
	var loginCalls int
	var gotAuthHeaders []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/auth/login":
			loginCalls++
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte("Fails."))
		case "/api/v2/app/version":
			auth := r.Header.Get("Authorization")
			gotAuthHeaders = append(gotAuthHeaders, auth)
			if auth != "Bearer test-qb5-apikey-32chars" {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte("Forbidden"))
				return
			}
			_, _ = w.Write([]byte("v5.2.0"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// 1. 正确 API Key：通过 Authorization: Bearer 认证且绝不调用 /api/v2/auth/login
	okClient, err := NewQBittorrentClient(InstanceConfig{
		Name:   "BT",
		Type:   TypeQBittorrent,
		Host:   srv.URL,
		APIKey: "test-qb5-apikey-32chars",
	}, srv.Client())
	if err != nil {
		t.Fatalf("创建 qB APIKey 客户端失败: %v", err)
	}
	ver, err := okClient.Ping(ctx)
	if err != nil || ver != "v5.2.0" {
		t.Fatalf("qB APIKey Ping 失败: ver=%q err=%v", ver, err)
	}
	if loginCalls != 0 {
		t.Fatalf("API Key 模式不应调用 /api/v2/auth/login，实际=%d", loginCalls)
	}

	// 2. 错误 API Key：直接返回 403 且绝不回退调 /api/v2/auth/login（防止触发 IP 封禁）
	badClient, err := NewQBittorrentClient(InstanceConfig{
		Name:   "BT-Bad",
		Type:   TypeQBittorrent,
		Host:   srv.URL,
		APIKey: "wrong-key",
	}, srv.Client())
	if err != nil {
		t.Fatalf("创建 qB Bad APIKey 客户端失败: %v", err)
	}
	_, err = badClient.Ping(ctx)
	if err == nil {
		t.Fatal("错误 API Key 应返回 403 错误")
	}
	var dErr *DriverError
	if !errors.As(err, &dErr) || dErr.StatusCode != http.StatusForbidden {
		t.Fatalf("期望返回 403 DriverError，实际=%v", err)
	}
	if loginCalls != 0 {
		t.Fatalf("API Key 403 时严禁回退调用 /api/v2/auth/login，实际=%d", loginCalls)
	}
	if len(gotAuthHeaders) != 2 {
		t.Fatalf("API Key 403 不应无效重试，期望总请求 2 次，实际=%d", len(gotAuthHeaders))
	}
}

func TestMultiManagerResolveTargetDefaultAndBT(t *testing.T) {
	mgr := NewMultiManager(nil)
	// 故意让 BT（字典序排前）不是 default，Main（字典序排后）才是 default
	mgr.RegisterDriver(InstanceConfig{
		Name:       "BT",
		Type:       TypeQBittorrent,
		Default:    false,
		BTDefault:  true,
		BTSavePath: "/media/Raw/AnimeBT",
		Enabled:    true,
	}, nil)
	mgr.RegisterDriver(InstanceConfig{
		Name:    "Main",
		Type:    TypeQBittorrent,
		Default: true,
		Enabled: true,
	}, nil)

	if def := mgr.DefaultName(); def != "Main" {
		t.Fatalf("DefaultName 应返回 Main（而非字典序首个 BT），实际=%q", def)
	}

	// 1. 私有 PT 站无显式下载器 -> 必须走 default=true 的 Main，且不附带 btSavePath
	dl, btPath := mgr.ResolveTarget("", "", false)
	if dl != "Main" || btPath != "" {
		t.Fatalf("私有站默认路由错误: dl=%q btPath=%q", dl, btPath)
	}

	// 2. 公开 BT 站无显式下载器 -> 必须走 bt_default=true 的 BT 并带 bt_save_path
	dl, btPath = mgr.ResolveTarget("", "", true)
	if dl != "BT" || btPath != "/media/Raw/AnimeBT" {
		t.Fatalf("公开 BT 站路由错误: dl=%q btPath=%q", dl, btPath)
	}

	// 3. 站点绑定下载器优先于公开 BT 默认与系统默认
	dl, btPath = mgr.ResolveTarget("", "Main", true)
	if dl != "Main" || btPath != "" {
		t.Fatalf("站点绑定下载器优先级错误: dl=%q btPath=%q", dl, btPath)
	}

	// 4. 显式指定下载器最高优先级；若显式指定已失效则安全回退
	dl, btPath = mgr.ResolveTarget("BT", "Main", false)
	if dl != "BT" || btPath != "" {
		t.Fatalf("显式指定下载器优先级错误: dl=%q btPath=%q", dl, btPath)
	}
	dl, btPath = mgr.ResolveTarget("RemovedDL", "", false)
	if dl != "Main" || btPath != "" {
		t.Fatalf("失效下载器应回退到默认 Main: dl=%q btPath=%q", dl, btPath)
	}

	// 5. 热重载取消 Main 的 default 后重新切换默认
	mgr.RegisterDriver(InstanceConfig{
		Name:      "Main",
		Type:      TypeQBittorrent,
		Default:   false,
		Enabled:   true,
	}, nil)
	mgr.RegisterDriver(InstanceConfig{
		Name:    "Seed",
		Type:    TypeQBittorrent,
		Default: true,
		Enabled: true,
	}, nil)
	if def := mgr.DefaultName(); def != "Seed" {
		t.Fatalf("热重载更新默认实例后应返回 Seed，实际=%q", def)
	}
}

func TestQBittorrent5_409ConflictAlreadyExists(t *testing.T) {
	ctx := context.Background()
	torrentBytes, expectedHash := buildSampleTorrent(t, "ExistingAnime")
	var existsInQB atomic.Bool
	existsInQB.Store(true)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/torrents/add":
			w.WriteHeader(http.StatusConflict)
		case "/api/v2/torrents/info":
			if existsInQB.Load() && strings.EqualFold(r.URL.Query().Get("hashes"), expectedHash) {
				_ = json.NewEncoder(w).Encode([]map[string]any{{"hash": expectedHash, "name": "ExistingAnime"}})
				return
			}
			_ = json.NewEncoder(w).Encode([]any{})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	drv, err := NewQBittorrentClient(InstanceConfig{
		Name:    "Main",
		Type:    TypeQBittorrent,
		Host:    srv.URL,
		Enabled: true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	// 1. qB5 对已存在种子返回 409 Conflict -> 查询到存在 -> 视作 AlreadyExists=true 无报错
	res, err := drv.AddTorrent(ctx, AddOptions{TorrentBytes: torrentBytes, FileName: "ex.torrent"})
	if err != nil || res == nil || !res.AlreadyExists || !strings.EqualFold(res.Hash, expectedHash) {
		t.Fatalf("qB5 409 已存在种子应返回 AlreadyExists=true，实际 res=%+v err=%v", res, err)
	}

	// 2. 若 qB 中并不存在该 hash 却返回 409 -> 必须保留 409 错误
	existsInQB.Store(false)
	_, errFail := drv.AddTorrent(ctx, AddOptions{TorrentBytes: torrentBytes, FileName: "ex.torrent"})
	var dErr *DriverError
	if !errors.As(errFail, &dErr) || dErr.StatusCode != http.StatusConflict {
		t.Fatalf("非已存在引起的 409 应继续返回 HTTP 409 错误，实际=%v", errFail)
	}
}

func TestQBittorrentAndTransmissionGetTransferStatsFreeSpace(t *testing.T) {
	ctx := context.Background()

	// 1. qBittorrent: /api/v2/transfer/info + /api/v2/sync/maindata?rid=0 (带 15s 缓存)
	var maindataHits atomic.Int32
	qbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/transfer/info":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"dl_info_speed":     1024,
				"up_info_speed":     2048,
				"dl_info_data":      10000,
				"up_info_data":      20000,
				"connection_status": "connected",
			})
		case "/api/v2/sync/maindata":
			maindataHits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"server_state": map[string]any{
					"free_space_on_disk": int64(570572591104),
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer qbSrv.Close()

	qb, err := NewQBittorrentClient(InstanceConfig{Name: "Main", Type: TypeQBittorrent, Host: qbSrv.URL, Enabled: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	st1, err := qb.GetTransferStats(ctx)
	if err != nil || !st1.HasFreeSpace || st1.FreeSpace != 570572591104 || st1.UploadSpeed != 2048 {
		t.Fatalf("qB GetTransferStats 应返回真实 free_space_on_disk，实际 st=%+v err=%v", st1, err)
	}
	// 第二次在 15s TTL 内命中缓存，不重复请求 sync/maindata
	st2, err := qb.GetTransferStats(ctx)
	if err != nil || !st2.HasFreeSpace || st2.FreeSpace != 570572591104 || maindataHits.Load() != 1 {
		t.Fatalf("qB free_space 缓存未生效: st=%+v hits=%d err=%v", st2, maindataHits.Load(), err)
	}

	// 2. qBittorrent 无 maindata 时应标记 HasFreeSpace=false（防下游误判 0G 删种）
	qbNoMain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/transfer/info" {
			_ = json.NewEncoder(w).Encode(map[string]any{"dl_info_speed": 100})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer qbNoMain.Close()
	qb2, err := NewQBittorrentClient(InstanceConfig{Name: "Fallback", Type: TypeQBittorrent, Host: qbNoMain.URL, Enabled: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	stFallback, err := qb2.GetTransferStats(ctx)
	if err != nil || stFallback.HasFreeSpace || stFallback.FreeSpace != 0 {
		t.Fatalf("qB 缺失 maindata 时应回退 HasFreeSpace=false，实际 st=%+v err=%v", stFallback, err)
	}

	// 3. Transmission: session-stats + session-get + free-space
	trSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		switch req.Method {
		case "session-stats":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result": "success",
				"arguments": map[string]any{
					"downloadSpeed":    512,
					"uploadSpeed":      1024,
					"cumulative-stats": map[string]any{"downloadedBytes": 100, "uploadedBytes": 200},
				},
			})
		case "session-get":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result":    "success",
				"arguments": map[string]any{"download-dir": "/media"},
			})
		case "free-space":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result":    "success",
				"arguments": map[string]any{"size-bytes": int64(4000000000000)},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"result": "success"})
		}
	}))
	defer trSrv.Close()
	tr, err := NewTransmissionClient(InstanceConfig{Name: "TR", Type: TypeTransmission, Host: trSrv.URL, Enabled: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	trSt, err := tr.GetTransferStats(ctx)
	if err != nil || !trSt.HasFreeSpace || trSt.FreeSpace != 4000000000000 {
		t.Fatalf("Transmission GetTransferStats 应返回真实 free-space，实际 st=%+v err=%v", trSt, err)
	}
}
