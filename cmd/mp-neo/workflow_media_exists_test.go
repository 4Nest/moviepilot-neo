package main

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/internal/db"
	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

func TestWorkflowMediaGatewayMediaExistsPopulatesSeasons(t *testing.T) {
	ctx := context.Background()
	database, err := db.Open(ctx, db.Config{
		Type:       "sqlite",
		SQLitePath: filepath.Join(t.TempDir(), "wf_media_exists.db"),
		WALEnable:  true,
	})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	defer database.Close()

	// 写入剧集（带完整季集 seasoninfo）与电影快照
	if err := database.UpsertMediaServerItems(ctx, []db.MediaServerItemRow{
		{
			Server:     "Emby",
			ItemID:     "series-1",
			ItemType:   "Series",
			Title:      "关于我转生变成史莱姆这档事",
			Year:       "2018",
			TMDBID:     82684,
			SeasonInfo: map[int][]int{1: {1, 2, 3}, 4: {1, 2, 3, 4}},
		},
		{
			Server:   "Emby",
			ItemID:   "movie-1",
			ItemType: "Movie",
			Title:    "测试电影",
			Year:     "2026",
			TMDBID:   555001,
		},
	}); err != nil {
		t.Fatalf("写入 mediaserveritem 失败: %v", err)
	}

	checker := &dbAndMediaServerLibraryChecker{database: database}
	gw := &workflowMediaGateway{database: database, libChecker: checker}

	// 1. 剧集查询必须完整填充 Seasons，保证工作流 only_lack: true 能正确跳过已有集数
	tvExist, err := gw.MediaExists(ctx, &domain.MediaInfo{
		Type:   domain.MediaTypeTV,
		TMDBID: 82684,
		Title:  "关于我转生变成史莱姆这档事",
		Year:   "2018",
	})
	if err != nil {
		t.Fatalf("剧集 MediaExists 报错: %v", err)
	}
	if !tvExist.Exists || !reflect.DeepEqual(tvExist.Seasons[4], []int{1, 2, 3, 4}) {
		t.Fatalf("剧集 MediaExists 必须填充 Seasons[4]=[1,2,3,4]，实际=%+v", tvExist)
	}

	// 2. 电影命中
	movExist, err := gw.MediaExists(ctx, &domain.MediaInfo{
		Type:   domain.MediaTypeMovie,
		TMDBID: 555001,
		Title:  "测试电影",
		Year:   "2026",
	})
	if err != nil || !movExist.Exists {
		t.Fatalf("电影 MediaExists 应返回 Exists=true，实际=%+v err=%v", movExist, err)
	}

	// 3. 无 libChecker 降级走 database 同样应填充 Seasons
	gwFallback := &workflowMediaGateway{database: database}
	fbExist, err := gwFallback.MediaExists(ctx, &domain.MediaInfo{
		Type:   domain.MediaTypeTV,
		TMDBID: 82684,
	})
	if err != nil || !fbExist.Exists || !reflect.DeepEqual(fbExist.Seasons[1], []int{1, 2, 3}) {
		t.Fatalf("降级路径必须同样填充 Seasons，实际=%+v err=%v", fbExist, err)
	}
}
