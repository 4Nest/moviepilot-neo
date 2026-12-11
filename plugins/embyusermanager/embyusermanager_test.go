package main

import (
	"strings"
	"testing"
)

func TestApprovalButtonsCallbackDataWithin64Bytes(t *testing.T) {
	reqID := randomHexID(6) // 12 hex chars
	rows := buildApprovalButtons(reqID)
	if len(rows) != 2 || len(rows[0]) != 2 || len(rows[1]) != 1 {
		t.Fatalf("期望 3 个审批按钮（2+1 布局），实际 %+v", rows)
	}
	for _, row := range rows {
		for _, btn := range row {
			if len(btn.CallbackData) > 64 {
				t.Fatalf("Telegram callback_data 超过 64 字节上限: %d (%s)", len(btn.CallbackData), btn.CallbackData)
			}
			if !strings.HasPrefix(btn.CallbackData, "[PLUGIN]EmbyUserManager|sub_") {
				t.Fatalf("callback_data 前缀不符合规范: %s", btn.CallbackData)
			}
		}
	}
}

func TestFormatApprovalMessageAndDedupKey(t *testing.T) {
	s1 := 1
	tmdb := 12345
	vote := 8.64
	longOverview := strings.Repeat("剧情简介", 120) // 480 runes > 340
	rec := ApprovalRecord{
		ID:       "abcdef123456",
		Status:   "pending",
		Username: "alice",
		Title:    "三体",
		Year:     "2023",
		Type:     "电视剧",
		Season:   &s1,
		Vote:     &vote,
		TMDBID:   &tmdb,
		Overview: longOverview,
	}

	if got := buildApprovalDedupKey(rec); got != "tmdb:12345:S1" {
		t.Fatalf("去重键错误: %s", got)
	}

	title, text := formatApprovalMessage(rec)
	if title != "🔔 新订阅审批" {
		t.Fatalf("卡片标题错误: %s", title)
	}
	if !strings.Contains(text, "👤 申请人：alice") || !strings.Contains(text, "🧩 季度：第 1 季") || !strings.Contains(text, "⭐ 评分：8.6") || !strings.Contains(text, "…") {
		t.Fatalf("审批卡片排版缺失关键项:\n%s", text)
	}

	actor := "admin"
	subID := int64(88)
	rec.Status = "approved"
	rec.HandledBy = &actor
	rec.SubscribeID = &subID
	_, approvedText := formatApprovalMessage(rec)
	if !strings.Contains(approvedText, "✅ 已通过并提交 MoviePilot #88（操作人：admin）") {
		t.Fatalf("通过状态页脚错误:\n%s", approvedText)
	}
}

func TestBuildPolicyUpdatesDualCaseCompatibility(t *testing.T) {
	payload := map[string]any{
		"policy": map[string]any{
			"is_admin":                  true,
			"IsDisabled":                false,
			"enable_all_folders":        false,
			"enabled_folders":           "lib1, lib2, lib1",
			"enable_downloading":        false,
			"enable_video_transcoding":  false,
			"simultaneous_stream_limit": "3",
		},
	}
	pol := buildPolicyUpdates(payload)
	if pol["IsAdministrator"] != true || pol["IsDisabled"] != false || pol["EnableAllFolders"] != false {
		t.Fatalf("策略映射错误: %+v", pol)
	}
	if pol["EnableContentDownloading"] != false || pol["EnableVideoPlaybackTranscoding"] != false {
		t.Fatalf("下载/转码策略映射错误: %+v", pol)
	}
	if pol["SimultaneousStreamLimit"] != 3 {
		t.Fatalf("并发流上限解析错误: %+v", pol["SimultaneousStreamLimit"])
	}
	folders, ok := pol["EnabledFolders"].([]string)
	if !ok || len(folders) != 2 || folders[0] != "lib1" || folders[1] != "lib2" {
		t.Fatalf("媒体库列表去重解析错误: %+v", pol["EnabledFolders"])
	}
}
