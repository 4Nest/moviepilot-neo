package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/logging"
)

func TestDecodeSiteRowFlexibleAcceptsStringNoteAndPublicBool(t *testing.T) {
	body := `{"name":"MockPT","url":"http://127.0.0.1:18080","rss":"http://127.0.0.1:18080/rss.php","public":true,"proxy":false,"render":false,"is_active":true,"note":"{\"sentinel_alert\":true}"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/site/", bytes.NewBufferString(body))
	row, err := decodeSiteRowFlexible(req)
	if err != nil {
		t.Fatalf("decodeSiteRowFlexible 应兼容字符串 note 与布尔 public，实际错误: %v", err)
	}
	if row.Name != "MockPT" || row.Public != 1 || !row.IsActive {
		t.Fatalf("解析字段不符合预期: %+v", row)
	}
	if row.Note == nil || row.Note["sentinel_alert"] != true {
		t.Fatalf("字符串 note 未正确解码为 map: %+v", row.Note)
	}

	emptyNoteReq := httptest.NewRequest(http.MethodPost, "/api/v1/site/", bytes.NewBufferString(`{"name":"EmptyNote","url":"http://example.com","note":"{}"}`))
	row2, err := decodeSiteRowFlexible(emptyNoteReq)
	if err != nil {
		t.Fatalf("空对象字符串 note='{}' 解析失败: %v", err)
	}
	if row2.Note == nil {
		t.Fatalf("期望非 nil map，实际 nil")
	}
}

func TestTorrentInfoSerializesZeroDownloadVolumeFactor(t *testing.T) {
	item := domain.TorrentInfo{
		Title:                "Free.Release.1080p",
		DownloadVolumeFactor: 0,
		UploadVolumeFactor:   1,
	}
	raw, err := json.Marshal(item)
	if err != nil {
		t.Fatalf("json.Marshal 失败: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("json.Unmarshal 失败: %v", err)
	}
	v, exists := m["downloadvolumefactor"]
	if !exists {
		t.Fatalf("downloadvolumefactor=0 不应被 omitempty 丢弃: %s", string(raw))
	}
	if num, ok := v.(float64); !ok || num != 0 {
		t.Fatalf("downloadvolumefactor 期望 0，实际 %#v", v)
	}
}

func TestLogManagerRestartMonotonicSeqAndTimestampOrder(t *testing.T) {
	dir := t.TempDir()
	mgr1, err := logging.NewManager(logging.Config{LogDir: dir, DefaultLevel: "INFO"})
	if err != nil {
		t.Fatal(err)
	}
	mgr1.Logger(domain.ScopeSystem).Info("first-run-1")
	time.Sleep(5 * time.Millisecond)
	mgr1.Logger(domain.ScopeSystem).Info("first-run-2")
	_ = mgr1.Close(context.Background())

	time.Sleep(10 * time.Millisecond)
	mgr2, err := logging.NewManager(logging.Config{LogDir: dir, DefaultLevel: "INFO"})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr2.Close(context.Background())
	mgr2.Logger(domain.ScopeSystem).Info("second-run-1")

	res, err := mgr2.Query(domain.LogQueryParams{Scope: domain.ScopeSystem, Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) < 3 {
		t.Fatalf("跨重启应保留全部 3 条历史日志且不撞 Seq，实际=%d", len(res.Items))
	}
	for i := 1; i < len(res.Items); i++ {
		prev, cur := res.Items[i-1], res.Items[i]
		if prev.TimestampMs < cur.TimestampMs {
			t.Fatalf("日志未按时间戳倒序排列: [%d]=%d < [%d]=%d", i-1, prev.TimestampMs, i, cur.TimestampMs)
		}
		if prev.Seq <= cur.Seq && prev.TimestampMs == cur.TimestampMs {
			t.Fatalf("同毫秒日志 Seq 未倒序: prev=%d cur=%d", prev.Seq, cur.Seq)
		}
	}
	if res.Items[0].Message != "second-run-1" {
		t.Fatalf("最新日志应排在首位，实际=%q", res.Items[0].Message)
	}
}
