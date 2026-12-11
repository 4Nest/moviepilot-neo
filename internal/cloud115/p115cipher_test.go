package cloud115

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

func TestP115CipherMatchesPythonReferenceVectors(t *testing.T) {
	// 与 Python p115cipher.rsa_encrypt 输出逐字节核对
	const wantPickcodeEV = "VlDrtSKhf7URRHkf5Qbvf9syqh4pj5pzzy56GQT7OkhEr25N8BHhx4Zm59zeDC9RcXYCE8ELbnARDgaCsW9ka3C3XG8mok1HY5r244QpMzj/2d1qijAO4HXbfZkgg7+g8mG0H5Wk3/1m4KQ1Sv+v2R3wp+FuBADkzT9YO/BCPz8="
	const wantPickcodeAB = "Tw8ZkNrWlWXMbpD6Jq6dgWOWFm3PjT8/rJK8iHNtvt/0vEcPKYYlQGlEZJ/jQdD4jZCyaw6rfU8Pz0nMmsbM4uy4PEJ32ibEqMhkm/ADhf3cOncz4thl7W9AbOrbAx1RYxfmYAoxL1uouSRorzfMmXEnMJPc/werMsjh4DW2Dg8="

	gotEV := EncryptChromeDownURLPayload([]byte(`{"pickcode":"evq7tndo04cajzsc9"}`))
	if gotEV != wantPickcodeEV {
		t.Fatalf("evq7tndo04cajzsc9 加密向量不一致:\nwant=%s\n got=%s", wantPickcodeEV, gotEV)
	}
	gotAB := EncryptChromeDownURLPayload([]byte(`{"pickcode":"ab"}`))
	if gotAB != wantPickcodeAB {
		t.Fatalf("ab 加密向量不一致:\nwant=%s\n got=%s", wantPickcodeAB, gotAB)
	}

	// 验证 RSA 公私钥非对称往返加密与解密（模拟 115 服务端私钥签名响应 -> 客户端公钥解包）
	priv, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	pubE := big.NewInt(int64(priv.E))

	// 用服务端视角私钥加密一组随机 randKey 响应并交给 decryptChromePayloadWithKey 使用公钥解出
	samplePlain := []byte(`{"3577041259996382800":{"file_name":"demo.mkv","file_size":1237298815,"url":{"url":"https://cdn.115.test/demo.mkv"}}}`)
	randKey := make([]byte, 16)
	for i := range randKey {
		randKey[i] = byte(i + 1)
	}
	keyL := p115RSAGenKey(randKey, 12)
	tmp := p115Reverse(p115XOR(samplePlain, p115RSAKey))
	payload := append(append([]byte(nil), randKey...), p115XOR(tmp, keyL)...)
	// 私钥按服务端逻辑用 p115PadPKCS1v15 + priv.D 签名，客户端用 pubE 解包
	cipherResp := base64.StdEncoding.EncodeToString(p115RSAEncryptBlocks(payload, priv.N, priv.D))

	dec, err := decryptChromePayloadWithKey(cipherResp, priv.N, pubE)
	if err != nil {
		t.Fatalf("解密服务端响应失败: %v", err)
	}
	if !bytes.Equal(dec, samplePlain) {
		t.Fatalf("服务端响应解密还原不一致:\nwant=%s\n got=%s", string(samplePlain), string(dec))
	}
}

func TestResolveViaCookieChromeDownURLAndOpenAPIRefreshCooldown(t *testing.T) {
	// 临时替换测试用 RSA 公私钥（defer 恢复包级公钥），端到端验证 proapi 加密请求+解密响应流程
	priv, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	origN, origE := p115PubN, p115PubE
	p115PubN = priv.N
	p115PubE = big.NewInt(int64(priv.E))
	defer func() {
		p115PubN = origN
		p115PubE = origE
	}()

	var chromeCalls atomic.Int32
	var webapiCalls atomic.Int32
	var refreshCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app/chrome/downurl":
			chromeCalls.Add(1)
			if err := r.ParseForm(); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			// 服务端使用私钥 D 解开客户端公钥加密的 payload
			plain, err := decryptChromePayloadWithKeyForTestReq(r.Form.Get("data"), priv.N, priv.D)
			if err != nil {
				t.Errorf("proapi 请求 data 解密失败: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			var reqObj struct {
				PickCode string `json:"pickcode"`
			}
			if err := json.Unmarshal(plain, &reqObj); err != nil || reqObj.PickCode != "bigfile_pc" {
				t.Errorf("意外 pickcode: plain=%s err=%v", string(plain), err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			respPlain, _ := json.Marshal(map[string]any{
				"3577041259996382800": map[string]any{
					"file_name": "4K.Remux.mkv",
					"file_size": int64(54321098765),
					"pick_code": "bigfile_pc",
					"url":       map[string]any{"url": "https://cdn-chrome.115.test/video.mkv?t=9999999999&sig=abc"},
				},
			})
			randKey := make([]byte, 16)
			keyL := p115RSAGenKey(randKey, 12)
			tmp := p115Reverse(p115XOR(respPlain, p115RSAKey))
			payload := append(append([]byte(nil), randKey...), p115XOR(tmp, keyL)...)
			cipherB64 := base64.StdEncoding.EncodeToString(p115RSAEncryptBlocks(payload, priv.N, priv.D))
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"errno": 0,
				"data":  cipherB64,
			})
		case "/files/download":
			webapiCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state":    false,
				"msg_code": 50028,
				"msg":      "文件大小超出限制，请使用115电脑端下载",
			})
		case "/open/refreshToken":
			refreshCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":    40140137,
				"message": "refresh_token 已失效",
				"data":    []any{},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cli := NewClient(Config{
		StorageSlug:          "u115",
		OpenAPIBaseURL:       srv.URL,
		ChromeDownURLBaseURL: srv.URL,
		PassportBaseURL:      srv.URL,
		WebAPIBaseURL:        srv.URL,
		ChannelPriority:      PriorityCookieFirst,
		APIQPS:               100,
		DownURLQPS:           100,
		Cookies: []CookieCredential{
			{ID: "web-1", App: AppWeb, Cookie: "UID=1;CID=2;SEID=3;"},
		},
		OpenAPI: OpenAPICredential{
			AccessToken:  "old_tok",
			RefreshToken: "dead_refresh_tok",
			ExpiresIn:    7200,
			RefreshTime:  1,
		},
	})
	defer cli.Close()

	// 1. 验证 Cookie 通道走 proapi /app/chrome/downurl 直接解析 54GB 大文件并透传 UA
	link, err := cli.ResolveDirectLink(context.Background(), domain.CloudLinkRequest{
		StorageSlug: "u115",
		PickCode:    "bigfile_pc",
		UserAgent:   "Infuse/8.0",
		Priority:    domain.QoSP0Realtime,
	})
	if err != nil {
		t.Fatalf("proapi 大文件解析失败: %v", err)
	}
	if !strings.Contains(link.URL, "cdn-chrome.115.test") || link.FileSize != 54321098765 || link.Headers["User-Agent"] != "Infuse/8.0" {
		t.Fatalf("proapi 返回直链不符合预期: %+v", link)
	}
	if chromeCalls.Load() != 1 || webapiCalls.Load() != 0 {
		t.Fatalf("期望仅调用 1 次 proapi 且 0 次 webapi，实际 chrome=%d webapi=%d", chromeCalls.Load(), webapiCalls.Load())
	}

	// 2. 验证并发 ensureOpenAPIToken 触发 singleflight 去重 + 40140137 失活后冷却拦截不再连发
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = cli.ensureOpenAPIToken(context.Background(), false)
		}()
	}
	wg.Wait()
	if _, err2 := cli.ensureOpenAPIToken(context.Background(), false); err2 == nil {
		t.Fatalf("期望 refresh_token 失效后继续返回错误")
	}
	if got := refreshCalls.Load(); got != 1 {
		t.Fatalf("并发与重复调用应仅请求 1 次 /open/refreshToken 防限流雪崩，实际=%d", got)
	}
}

func decryptChromePayloadWithKeyForTestReq(cipherB64 string, n, d *big.Int) ([]byte, error) {
	rawCipher, err := base64.StdEncoding.DecodeString(cipherB64)
	if err != nil {
		return nil, err
	}
	plainBlocks, err := p115RSADecryptBlocks(rawCipher, n, d)
	if err != nil {
		return nil, err
	}
	tmp := p115Reverse(p115XOR(plainBlocks[16:], p115GKeyL))
	return p115XOR(tmp, p115RSAKey), nil
}
