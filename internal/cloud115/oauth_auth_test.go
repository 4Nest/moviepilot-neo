package cloud115

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"
)

func TestOAuthOfficialFlowPendingCompletedExpired(t *testing.T) {
	var pollStep atomic.Int32
	var persisted atomic.Value

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/u115/auth_url":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"data": map[string]any{
					"auth_url": "https://passportapi.115.com/open/authorize?client_id=100197847&state=state_abc",
					"state":    "state_abc",
				},
			})
		case "/u115/token":
			state := r.URL.Query().Get("state")
			if state == "state_expired" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"success": false,
					"status":  "expired",
					"message": "授权已超时",
				})
				return
			}
			step := pollStep.Add(1)
			if step == 1 {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"success": false,
					"status":  "pending",
					"message": "等待用户授权",
				})
				return
			}
			// 刻意使用字符串形式的 expires_in，验证弹性解析
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"status":  "completed",
				"data": map[string]any{
					"access_token":  "oauth_acc_123",
					"refresh_token": "oauth_ref_456",
					"expires_in":    "7200",
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cli := NewClient(Config{
		StorageSlug:    "u115",
		OAuthServerURL: srv.URL,
		OnOpenAPITokenUpdate: func(cred OpenAPICredential) {
			persisted.Store(cred)
		},
	})
	defer cli.Close()

	sess, err := cli.GenerateOAuthURL(context.Background())
	if err != nil {
		t.Fatalf("GenerateOAuthURL failed: %v", err)
	}
	if sess.State != "state_abc" || sess.AuthURL == "" {
		t.Fatalf("unexpected oauth session: %+v", sess)
	}

	// 第 1 次轮询：pending
	res1, err := cli.PollOAuthStatus(context.Background(), sess.State)
	if err != nil || res1.Status != 0 || res1.Authenticated {
		t.Fatalf("expected pending status=0, got res=%+v err=%v", res1, err)
	}

	// 第 2 次轮询：completed -> 自动触发持久化并激活 OpenAPI 通道
	res2, err := cli.PollOAuthStatus(context.Background(), sess.State)
	if err != nil || res2.Status != 2 || !res2.Authenticated {
		t.Fatalf("expected completed status=2, got res=%+v err=%v", res2, err)
	}
	if !cli.HasOpenAPIChannel() {
		t.Fatalf("expected client OpenAPI channel to be active")
	}
	gotCred, ok := persisted.Load().(OpenAPICredential)
	if !ok || gotCred.AccessToken != "oauth_acc_123" || gotCred.RefreshToken != "oauth_ref_456" || gotCred.ExpiresIn != 7200 {
		t.Fatalf("unexpected persisted cred: %+v", gotCred)
	}

	// 过期场景
	resExp, err := cli.PollOAuthStatus(context.Background(), "state_expired")
	if err != nil || resExp.Status != -1 {
		t.Fatalf("expected expired status=-1, got res=%+v err=%v", resExp, err)
	}
}

func TestPKCEAndCookiePollResilientToEmptyArrayDataAndStringNumbers(t *testing.T) {
	var pkceStep atomic.Int32
	var cookieStep atomic.Int32
	var gotClientID atomic.Value

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open/authDeviceCode":
			_ = r.ParseForm()
			gotClientID.Store(r.FormValue("client_id"))
			_, _ = w.Write([]byte(`{"state":1,"code":0,"message":"","data":{"uid":"pkce_u1","time":"1700000100","sign":"sig1","qrcode":"https://115.com/scan/dg-pkce_u1"}}`))
		case "/api/1.0/web/1.0/token":
			_, _ = w.Write([]byte(`{"state":1,"code":0,"message":"","data":{"uid":"ck_u1","time":"1700000200","sign":"sig2","qrcode":""}}`))
		case "/get/status/":
			uid := r.URL.Query().Get("uid")
			if uid == "pkce_u1" {
				switch pkceStep.Add(1) {
				case 1:
					// 模拟 PHP 返回 data: []
					_, _ = w.Write([]byte(`{"state":1,"code":0,"message":"","data":[]}`))
				case 2:
					// 模拟已扫码待确认 status=1
					_, _ = w.Write([]byte(`{"state":1,"code":0,"message":"","data":{"status":"1","msg":"已扫码"}}`))
				default:
					_, _ = w.Write([]byte(`{"state":1,"code":0,"message":"","data":{"status":2,"msg":"已确认"}}`))
				}
				return
			}
			if uid == "ck_u1" {
				if cookieStep.Add(1) == 1 {
					// 模拟 30s 长轮询无事件返回空对象 {}
					_, _ = w.Write([]byte(`{"state":1,"code":0,"message":"","data":{}}`))
					return
				}
				_, _ = w.Write([]byte(`{"state":1,"code":0,"message":"","data":{"status":2,"msg":"确认成功"}}`))
				return
			}
			w.WriteHeader(http.StatusBadRequest)
		case "/open/deviceCodeToToken":
			_, _ = w.Write([]byte(`{"state":1,"code":0,"message":"","data":{"access_token":"pkce_acc","refresh_token":"pkce_ref","expires_in":"7200"}}`))
		case "/app/1.0/web/1.0/login/qrcode":
			_, _ = w.Write([]byte(`{"state":1,"code":0,"message":"","data":{"cookie":{"UID":123456,"CID":"cid_ok","SEID":"seid_ok"}}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cli := NewClient(Config{
		StorageSlug:     "u115",
		PassportBaseURL: srv.URL,
		QRCodeBaseURL:   srv.URL,
		RequestTimeout:  5 * time.Second,
	})
	defer cli.Close()

	// PKCE 自定义 AppID + data: [] / status: "1" / status: 2
	pkceSess, err := cli.GeneratePKCEQRCodeWithAppID(context.Background(), "99887766")
	if err != nil || pkceSess.UID != "pkce_u1" || pkceSess.AppID != "99887766" {
		t.Fatalf("GeneratePKCEQRCodeWithAppID failed: sess=%+v err=%v", pkceSess, err)
	}
	if cid, _ := gotClientID.Load().(string); cid != "99887766" {
		t.Fatalf("client_id=%q, want 99887766", cid)
	}
	p1, err := cli.PollPKCEStatusWithUID(context.Background(), "pkce_u1")
	if err != nil || p1.Status != 0 {
		t.Fatalf("data:[] should return status=0 without error, got p1=%+v err=%v", p1, err)
	}
	p2, err := cli.PollPKCEStatusWithUID(context.Background(), "pkce_u1")
	if err != nil || p2.Status != 1 {
		t.Fatalf("expected status=1 scanned, got p2=%+v err=%v", p2, err)
	}
	p3, err := cli.PollPKCEStatusWithUID(context.Background(), "pkce_u1")
	if err != nil || p3.Status != 2 || !p3.Authenticated {
		t.Fatalf("expected status=2 authenticated, got p3=%+v err=%v", p3, err)
	}

	// Cookie data: {} 与数字 UID 混排 map[string]any 容错
	ckSess, err := cli.GenerateCookieQRCode(context.Background(), AppWeb)
	if err != nil || ckSess.UID != "ck_u1" {
		t.Fatalf("GenerateCookieQRCode failed: %+v %v", ckSess, err)
	}
	c1, err := cli.PollCookieQRCode(context.Background(), "ck_u1")
	if err != nil || c1.Status != 0 {
		t.Fatalf("data:{} should return status=0, got c1=%+v err=%v", c1, err)
	}
	c2, err := cli.PollCookieQRCode(context.Background(), "ck_u1")
	if err != nil || c2.Status != 2 || !c2.Authenticated || !cli.HasCookieChannel() {
		t.Fatalf("expected cookie authenticated, got c2=%+v err=%v", c2, err)
	}
}

func TestAccountInfoAndListDirLimited(t *testing.T) {
	var userInfoCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open/user/info":
			n := userInfoCalls.Add(1)
			name := "Alice115"
			if n > 1 {
				name = "Bob115"
			}
			_, _ = w.Write([]byte(`{
				"state": true,
				"code": 0,
				"data": {
					"user_id": 8888115,
					"user_name": "` + name + `",
					"user_face_m": "https://img.115.test/avatar.jpg",
					"vip_info": {"level_name": "年费VIP", "expire": 2017414400},
					"rt_space_info": {
						"all_total": {"size": 223698002903040, "size_format": "203.45TB"},
						"all_remain": {"size": 144512171112276, "size_format": "131.43TB"},
						"all_use": {"size": 79185831790764, "size_format": "72.02TB"}
					}
				}
			}`))
		case "/open/ufile/files":
			_, _ = w.Write([]byte(`{
				"state": true,
				"code": 0,
				"data": [
					{"fid": "3049440173814466540", "fn": "media", "fc": "0", "fs": 0, "pc": "pc_media", "upt": 1700000100},
					{"fid": "3579535024325658264", "fn": "BT", "fc": "0", "fs": 0, "pc": "pc_bt", "upt": 1700000200},
					{"fid": "999999999", "fn": "demo.mkv", "fc": "1", "fs": 1048576, "ico": "mkv", "pc": "pc_mkv", "upt": 1700000300}
				]
			}`))
		case "/open/folder/get_info":
			// 模拟不存在路径返回业务码 430004 且 PHP 空数组 data: []
			_, _ = w.Write([]byte(`{"state": false, "code": 430004, "message": "not found", "data": []}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cli := NewClient(Config{
		StorageSlug:    "u115",
		OpenAPIBaseURL: srv.URL,
		OpenAPI: OpenAPICredential{
			AccessToken: "tok_1",
			ExpiresIn:   7200,
			RefreshTime: time.Now().Unix(),
		},
		APIQPS: 50,
	})
	defer cli.Close()

	info, err := cli.AccountInfo(context.Background())
	if err != nil {
		t.Fatalf("AccountInfo failed: %v", err)
	}
	if info.UserID != "8888115" || info.UserName != "Alice115" || info.VIPLevel != "年费VIP" || info.Total != 223698002903040 || info.Used != 79185831790764 {
		t.Fatalf("unexpected account info: %+v", info)
	}

	// 再次调用应命中 300s 缓存，不发新请求
	if _, err := cli.AccountInfo(context.Background()); err != nil {
		t.Fatalf("cached AccountInfo failed: %v", err)
	}
	if userInfoCalls.Load() != 1 {
		t.Fatalf("expected 1 cached user/info call, got %d", userInfoCalls.Load())
	}

	// 更新令牌后立即清空缓存，下次拉到新账号信息
	cli.UpdateOpenAPI(OpenAPICredential{AccessToken: "tok_2", ExpiresIn: 7200, RefreshTime: time.Now().Unix()})
	info2, err := cli.AccountInfo(context.Background())
	if err != nil || info2.UserName != "Bob115" {
		t.Fatalf("expected refreshed account info Bob115, got %+v err=%v", info2, err)
	}

	// ListDirLimited 正常返回目录与文件
	items, err := cli.ListDirLimited(context.Background(), 0, "0", "/", 100)
	if err != nil || len(items) != 3 || !items[0].IsDir || items[0].Name != "media" || items[2].Extension != "mkv" {
		t.Fatalf("unexpected ListDirLimited items: %+v err=%v", items, err)
	}

	// GetItemStrict 容错 data: [] 不报错，返回 nil
	missing, err := cli.GetItemStrict(context.Background(), "/nonexistent")
	if err != nil || missing != nil {
		t.Fatalf("expected nil, nil for data:[], got item=%+v err=%v", missing, err)
	}
}

func TestUploadInitHandlesEmptyArrayCallback(t *testing.T) {
	tmpFile := t.TempDir() + "/rapid_sample.mkv"
	if err := os.WriteFile(tmpFile, []byte("hello-115-rapid-upload-sample"), 0o644); err != nil {
		t.Fatal(err)
	}

	var initStep atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open/upload/init":
			if initStep.Add(1) == 1 {
				// 真实 115 700 二次认证响应：callback 为 PHP 空数组 []
				_, _ = w.Write([]byte(`{
					"state": true,
					"code": 0,
					"data": {
						"status": 0,
						"code": 700,
						"pick_code": "pc_700",
						"sign_key": "sk_1",
						"sign_check": "0-5",
						"callback": []
					}
				}`))
				return
			}
			// 真实 115 秒传成功响应：callback 同样为 PHP 空数组 []
			_, _ = w.Write([]byte(`{
				"state": true,
				"code": 0,
				"data": {
					"status": 2,
					"code": 0,
					"file_id": "7788990011",
					"pick_code": "pc_done",
					"callback": []
				}
			}`))
		case "/open/folder/get_info":
			_, _ = w.Write([]byte(`{
				"state": true,
				"code": 0,
				"data": {
					"file_id": "7788990011",
					"file_name": "rapid_sample.mkv",
					"file_category": "1",
					"pick_code": "pc_done",
					"size_byte": 29
				}
			}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cli := NewClient(Config{
		StorageSlug:        "u115",
		OpenAPIBaseURL:     srv.URL,
		OpenAPI:            OpenAPICredential{AccessToken: "tok_ok", ExpiresIn: 7200, RefreshTime: time.Now().Unix()},
		APIQPS:             50,
		RapidConfirmDelays: []time.Duration{5 * time.Millisecond},
	})
	defer cli.Close()

	item, err := cli.Upload(context.Background(), FileItem{FileID: "3049440173814466540", Path: "/media/Test"}, tmpFile, "rapid_sample.mkv", nil)
	if err != nil {
		t.Fatalf("Upload with callback:[] should succeed, got err: %v", err)
	}
	if item.FileID != "7788990011" || item.PickCode != "pc_done" {
		t.Fatalf("unexpected uploaded item: %+v", item)
	}
}
