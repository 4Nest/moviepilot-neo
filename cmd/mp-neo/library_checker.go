package main

import (
	"context"
	"sort"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/chain"
	"github.com/4Nest/moviepilot-neo-go/internal/db"
	"github.com/4Nest/moviepilot-neo-go/internal/mediaserver"
)

// dbAndMediaServerLibraryChecker 组合实时媒体服务器（Emby/Jellyfin）、本地 mediaserveritem 快照与近期成功整理记录，
// 为 SubscribeChain 提供毫秒级高准确度媒体库查重，彻底阻断“库里已有却重复下载”，同时尊重删片后重下。
type dbAndMediaServerLibraryChecker struct {
	database *db.DB
	msMgr    *mediaserver.Manager
	logger   interface {
		InfoContext(context.Context, string, ...any)
		WarnContext(context.Context, string, ...any)
	}
}

func (c *dbAndMediaServerLibraryChecker) CheckLibraryPresence(ctx context.Context, sub *chain.SubscribeRecord) (chain.LibraryPresence, error) {
	out := chain.LibraryPresence{
		SeasonEpisodes: make(map[int][]int),
	}
	if c == nil || sub == nil {
		return out, nil
	}

	// 1. 优先实时查询已启用的媒体服务器（Emby/Jellyfin），精准反映最新入库与删片结果
	liveQueried := false
	if c.msMgr != nil {
		live := c.msMgr.FindMediaPresence(ctx, sub.Type, sub.TMDBID, sub.IMDBID, sub.Name, sub.Year)
		if live.QueriedAny {
			liveQueried = true
			if live.MovieExists {
				out.MovieExists = true
			}
			mergeSeasonMapInto(out.SeasonEpisodes, live.SeasonEpisodes)
			// 顺手将实时命中结果异步/就地回写 mediaserveritem 保持本地缓存鲜活
			if c.database != nil && len(live.MatchedItems) > 0 {
				rows := convertMediaItemsToDBRows(live.MatchedItems)
				_ = c.database.UpsertMediaServerItems(ctx, rows)
			}
		}
	}

	// 2. 若未配置实时媒体服务器或全部实时查询不可达，降级查询本地 mediaserveritem 快照（不误漏库里已有资源）
	if !liveQueried && c.database != nil {
		if dbPres, err := c.database.QueryMediaServerPresence(ctx, sub.Type, sub.TMDBID, sub.IMDBID, sub.Name, sub.Year); err == nil {
			if dbPres.MovieExists {
				out.MovieExists = true
			}
			mergeSeasonMapInto(out.SeasonEpisodes, dbPres.SeasonEpisodes)
		}
	}

	// 3. 叠加近期刚成功整理入库的缓冲窗口（防止刚上传/生成 STRM 尚未被 Emby 扫入库就被下轮 RSS/补搜重复下单）：
	//    实时媒体服务器可达时仅看最近 2 小时（避免多年前删片的历史记录挡住重下）；离线时放宽至 48 小时。
	if c.database != nil && sub.TMDBID > 0 {
		window := 48 * time.Hour
		if liveQueried {
			window = 2 * time.Hour
		}
		if tfPres, err := c.database.QueryRecentTransferPresence(ctx, sub.Type, sub.TMDBID, time.Now().Add(-window)); err == nil {
			if tfPres.MovieExists {
				out.MovieExists = true
			}
			mergeSeasonMapInto(out.SeasonEpisodes, tfPres.SeasonEpisodes)
		}
	}

	return out, nil
}

// syncAllMediaServersToDB 全量同步已启用 Emby/Jellyfin/Plex 媒体服务器的电影与剧集季集快照至 mediaserveritem。
func syncAllMediaServersToDB(
	ctx context.Context,
	msMgr *mediaserver.Manager,
	database *db.DB,
	sysLog interface {
		InfoContext(context.Context, string, ...any)
		WarnContext(context.Context, string, ...any)
	},
) int {
	if msMgr == nil || database == nil {
		return 0
	}
	totalSynced := 0
	for _, cli := range msMgr.ListClients() {
		syncer, ok := cli.(mediaserver.MediaLibrarySyncer)
		if !ok {
			continue
		}
		items, err := syncer.ListAllMediaItemsWithSeasons(ctx)
		if err != nil {
			if sysLog != nil {
				sysLog.WarnContext(ctx, "同步媒体服务器条目失败", "server", cli.Config().Name, "error", err.Error())
			}
			continue
		}
		if len(items) == 0 {
			continue
		}
		rows := convertMediaItemsToDBRows(items)
		if uerr := database.UpsertMediaServerItems(ctx, rows); uerr != nil {
			if sysLog != nil {
				sysLog.WarnContext(ctx, "写入 mediaserveritem 失败", "server", cli.Config().Name, "error", uerr.Error())
			}
			continue
		}
		totalSynced += len(rows)
	}
	if totalSynced > 0 && sysLog != nil {
		sysLog.InfoContext(ctx, "媒体服务器全库条目同步完成", "synced_items", totalSynced)
	}
	return totalSynced
}

func convertMediaItemsToDBRows(items []mediaserver.MediaItem) []db.MediaServerItemRow {
	nowStr := time.Now().Format("2006-01-02 15:04:05")
	rows := make([]db.MediaServerItemRow, 0, len(items))
	for _, it := range items {
		rows = append(rows, db.MediaServerItemRow{
			Server:        it.Server,
			Library:       it.LibraryID,
			ItemID:        it.ItemID,
			ItemType:      it.ItemType,
			Title:         it.Title,
			OriginalTitle: it.OriginalTitle,
			Year:          it.Year,
			TMDBID:        it.TMDBID,
			IMDBID:        it.IMDBID,
			TVDBID:        it.TVDBID,
			Path:          it.Path,
			SeasonInfo:    it.SeasonInfo,
			LstModDate:    nowStr,
		})
	}
	return rows
}

func mergeSeasonMapInto(dst, src map[int][]int) {
	if dst == nil || len(src) == 0 {
		return
	}
	for s, eps := range src {
		if len(eps) == 0 {
			continue
		}
		set := make(map[int]struct{}, len(dst[s])+len(eps))
		for _, e := range dst[s] {
			if e > 0 {
				set[e] = struct{}{}
			}
		}
		for _, e := range eps {
			if e > 0 {
				set[e] = struct{}{}
			}
		}
		merged := make([]int, 0, len(set))
		for e := range set {
			merged = append(merged, e)
		}
		sort.Ints(merged)
		dst[s] = merged
	}
}
