package mediaserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/logging"
)

func TestMediaServerDebounceRefreshAndWebhookDeleteLogging(t *testing.T) {
	logMgr, err := logging.NewManager(logging.Config{LogDir: t.TempDir(), DefaultLevel: "INFO"})
	if err != nil {
		t.Fatal(err)
	}
	defer logMgr.Close(context.Background())

	embySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer embySrv.Close()

	mgr := NewManager(30*time.Millisecond, nil)
	mgr.SetLogger(logMgr.Logger(domain.ScopeMediaServer))
	if _, err := mgr.Register(ServerConfig{Name: "Emby-Main", Type: ServerTypeEmby, Host: embySrv.URL, APIKey: "secret_emby_key", Enabled: true}); err != nil {
		t.Fatal(err)
	}

	ctx := logging.WithTraceID(context.Background(), "trace-ms-001")
	_ = mgr.ScheduleRefresh(ctx, "Emby-Main", "/media/TV/Show/S01/E01.mkv", domain.MediaTypeTV)
	_ = mgr.ScheduleRefresh(ctx, "Emby-Main", "/media/TV/Show/S01/E02.mkv", domain.MediaTypeTV)
	if err := mgr.FlushRefreshes(ctx); err != nil {
		t.Fatal(err)
	}

	proc := &WebhookProcessor{
		DeleteConfirmEnabled: true,
		ConfirmStore:         NewMemoryDeleteConfirmStore(),
		Logger:               logMgr.Logger(domain.ScopeMediaServer),
	}
	rec, err := proc.HandleWebhook(ctx, &WebhookEvent{
		Channel:    ServerTypeEmby,
		ServerName: "Emby-Main",
		Event:      "library.deleted",
		ItemName:   "Test Movie",
		ItemPath:   "/strm/Movies/Test.strm",
	})
	if err != nil || rec == nil {
		t.Fatalf("HandleWebhook 失败: %v", err)
	}
	if _, err := proc.ApproveDelete(ctx, rec.ID, true); err != nil {
		t.Fatal(err)
	}

	res, _ := logMgr.Query(domain.LogQueryParams{Scope: domain.ScopeMediaServer, Limit: 20})
	var hasRefresh, hasDeleteQueue, hasApprove bool
	for _, it := range res.Items {
		if strings.Contains(it.Message, "secret_emby_key") {
			t.Fatalf("泄露 Emby APIKey: %+v", it)
		}
		if it.Level == "INFO" && strings.Contains(it.Message, "防抖局部刷新完成（合并 2 条路径）") {
			hasRefresh = true
		}
		if it.Level == "INFO" && strings.Contains(it.Message, "同步删除待确认") {
			hasDeleteQueue = true
		}
		if it.Level == "INFO" && strings.Contains(it.Message, "删片二次审批已执行") {
			hasApprove = true
		}
	}
	if !hasRefresh || !hasDeleteQueue || !hasApprove {
		t.Fatalf("mediaserver 日志覆盖不足: refresh=%v queue=%v approve=%v items=%+v", hasRefresh, hasDeleteQueue, hasApprove, res.Items)
	}
}
