package db

import (
	"context"
	"encoding/json"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

// MediaServerItemRow 描述 mediaserveritem 持久化行（PG17 json/integer 与 SQLite TEXT/VARCHAR 双兼容）。
type MediaServerItemRow struct {
	Server        string
	Library       string
	ItemID        string
	ItemType      string // "电影" | "电视剧"
	Title         string
	OriginalTitle string
	Year          string
	TMDBID        int
	IMDBID        string
	TVDBID        string
	Path          string
	SeasonInfo    map[int][]int
	LstModDate    string
}

// MediaServerPresenceResult 汇总本地 mediaserveritem 中某作品的存在情况。
type MediaServerPresenceResult struct {
	HasRows        bool
	MovieExists    bool
	SeasonEpisodes map[int][]int
}

// QueryMediaServerPresence 从本地 mediaserveritem 表高速检索某作品（电影/剧集季集）的存在快照。
func (d *DB) QueryMediaServerPresence(
	ctx context.Context,
	mtype domain.MediaType,
	tmdbID int,
	imdbID string,
	title string,
	year string,
) (MediaServerPresenceResult, error) {
	out := MediaServerPresenceResult{SeasonEpisodes: make(map[int][]int)}
	if d == nil {
		return out, nil
	}

	var typeCond string
	if mtype == domain.MediaTypeTV {
		typeCond = `item_type IN ('电视剧','Series','TV','tv','show')`
	} else {
		typeCond = `item_type IN ('电影','Movie','movie')`
	}

	queryRows := func(where string, args ...any) (bool, error) {
		q := `SELECT COALESCE(item_type,''), COALESCE(CAST(seasoninfo AS TEXT),'') FROM mediaserveritem WHERE ` + typeCond + ` AND ` + where
		rows, err := d.Query(ctx, q, args...)
		if err != nil {
			return false, err
		}
		defer rows.Close()
		found := false
		for rows.Next() {
			var itType, seasonRaw string
			if serr := rows.Scan(&itType, &seasonRaw); serr != nil {
				continue
			}
			found = true
			out.HasRows = true
			if mtype == domain.MediaTypeMovie {
				out.MovieExists = true
				continue
			}
			if parsed := parseSeasonInfoJSON(seasonRaw); len(parsed) > 0 {
				mergeIntSliceMap(out.SeasonEpisodes, parsed)
			}
		}
		return found, rows.Err()
	}

	if tmdbID > 0 {
		if found, err := queryRows(`tmdbid = ?`, tmdbID); err != nil {
			return out, err
		} else if found {
			return out, nil
		}
	}
	if iid := strings.TrimSpace(imdbID); iid != "" {
		if found, err := queryRows(`LOWER(COALESCE(imdbid,'')) = LOWER(?)`, iid); err != nil {
			return out, err
		} else if found {
			return out, nil
		}
	}
	if tmdbID <= 0 && strings.TrimSpace(title) != "" {
		if yr := strings.TrimSpace(year); len(yr) >= 4 {
			if _, err := queryRows(`LOWER(COALESCE(title,'')) = LOWER(?) AND COALESCE(year,'') = ?`, strings.TrimSpace(title), yr[:4]); err != nil {
				return out, err
			}
		} else {
			if _, err := queryRows(`LOWER(COALESCE(title,'')) = LOWER(?)`, strings.TrimSpace(title)); err != nil {
				return out, err
			}
		}
	}
	return out, nil
}

var (
	reTransferSeasonNum  = regexp.MustCompile(`(?i)S(\d{1,3})`)
	reTransferEpisodeNum = regexp.MustCompile(`(?i)E(\d{1,4})(?:\s*-\s*E?(\d{1,4}))?`)
)

// QueryRecentTransferPresence 查询指定时间窗内已成功整理入库的记录（防止刚入库 Emby 尚未扫库时触发重复下载）。
func (d *DB) QueryRecentTransferPresence(
	ctx context.Context,
	mtype domain.MediaType,
	tmdbID int,
	since time.Time,
) (MediaServerPresenceResult, error) {
	out := MediaServerPresenceResult{SeasonEpisodes: make(map[int][]int)}
	if d == nil || tmdbID <= 0 {
		return out, nil
	}
	sinceStr := since.Format("2006-01-02 15:04:05")
	typeVal := string(mtype)
	q := `SELECT COALESCE(seasons,''), COALESCE(episodes,'') FROM transferhistory
		WHERE status = ? AND tmdbid = ? AND type = ? AND date >= ?`
	rows, err := d.Query(ctx, q, true, tmdbID, typeVal, sinceStr)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var sRaw, eRaw string
		if serr := rows.Scan(&sRaw, &eRaw); serr != nil {
			continue
		}
		out.HasRows = true
		if mtype == domain.MediaTypeMovie {
			out.MovieExists = true
			continue
		}
		season := 1
		if sm := reTransferSeasonNum.FindStringSubmatch(sRaw); len(sm) >= 2 {
			if v, cerr := strconv.Atoi(sm[1]); cerr == nil && v >= 0 {
				season = v
			}
		}
		matches := reTransferEpisodeNum.FindAllStringSubmatch(eRaw, -1)
		var eps []int
		for _, em := range matches {
			startEp, cerr1 := strconv.Atoi(em[1])
			if cerr1 != nil || startEp <= 0 {
				continue
			}
			endEp := startEp
			if len(em) >= 3 && em[2] != "" {
				if v2, cerr2 := strconv.Atoi(em[2]); cerr2 == nil && v2 >= startEp && v2-startEp <= 500 {
					endEp = v2
				}
			}
			for ep := startEp; ep <= endEp; ep++ {
				eps = append(eps, ep)
			}
		}
		if len(eps) > 0 {
			mergeIntSliceMap(out.SeasonEpisodes, map[int][]int{season: eps})
		}
	}
	return out, rows.Err()
}

// UpsertMediaServerItems 将媒体服务器条目按每批 200 行 multi-row 批量安全 upsert 至 mediaserveritem，
// 并带变更保护（PG: IS DISTINCT FROM / SQLite: IS NOT），零变更条目零 WAL 写放大、零死元组。
func (d *DB) UpsertMediaServerItems(ctx context.Context, items []MediaServerItemRow) error {
	if d == nil || len(items) == 0 {
		return nil
	}
	nowStr := time.Now().Format("2006-01-02 15:04:05")
	// 过滤有效条目并去重 (server, item_id)，避免同批 multi-row INSERT 触发 PG "ON CONFLICT DO UPDATE command cannot affect row a second time"
	valid := make([]MediaServerItemRow, 0, len(items))
	idxByKey := make(map[string]int, len(items))
	for _, it := range items {
		srv := strings.TrimSpace(it.Server)
		iid := strings.TrimSpace(it.ItemID)
		if srv == "" || iid == "" {
			continue
		}
		key := srv + "\x00" + iid
		if prevIdx, exists := idxByKey[key]; exists {
			valid[prevIdx] = it
		} else {
			idxByKey[key] = len(valid)
			valid = append(valid, it)
		}
	}
	if len(valid) == 0 {
		return nil
	}

	diffCond := `mediaserveritem.library IS NOT excluded.library
		OR mediaserveritem.item_type IS NOT excluded.item_type
		OR mediaserveritem.title IS NOT excluded.title
		OR mediaserveritem.original_title IS NOT excluded.original_title
		OR mediaserveritem.year IS NOT excluded.year
		OR mediaserveritem.tmdbid IS NOT excluded.tmdbid
		OR mediaserveritem.imdbid IS NOT excluded.imdbid
		OR mediaserveritem.tvdbid IS NOT excluded.tvdbid
		OR mediaserveritem.path IS NOT excluded.path
		OR mediaserveritem.seasoninfo IS NOT excluded.seasoninfo`
	if d.Dialect == DialectPostgres {
		diffCond = `mediaserveritem.library IS DISTINCT FROM excluded.library
		OR mediaserveritem.item_type IS DISTINCT FROM excluded.item_type
		OR mediaserveritem.title IS DISTINCT FROM excluded.title
		OR mediaserveritem.original_title IS DISTINCT FROM excluded.original_title
		OR mediaserveritem.year IS DISTINCT FROM excluded.year
		OR mediaserveritem.tmdbid IS DISTINCT FROM excluded.tmdbid
		OR mediaserveritem.imdbid IS DISTINCT FROM excluded.imdbid
		OR mediaserveritem.tvdbid IS DISTINCT FROM excluded.tvdbid
		OR mediaserveritem.path IS DISTINCT FROM excluded.path
		OR mediaserveritem.seasoninfo::text IS DISTINCT FROM excluded.seasoninfo::text`
	}

	const batchSize = 200
	return d.WithTx(ctx, func(tx *Tx) error {
		for start := 0; start < len(valid); start += batchSize {
			end := start + batchSize
			if end > len(valid) {
				end = len(valid)
			}
			chunk := valid[start:end]
			placeholders := make([]string, len(chunk))
			args := make([]any, 0, len(chunk)*14)
			for i, it := range chunk {
				placeholders[i] = "(?,?,?,?,?,?,?,?,?,?,?,?,?,?)"
				seasonJSON := "{}"
				if len(it.SeasonInfo) > 0 {
					m := make(map[string][]int, len(it.SeasonInfo))
					for s, eps := range it.SeasonInfo {
						m[strconv.Itoa(s)] = eps
					}
					if raw, err := json.Marshal(m); err == nil {
						seasonJSON = string(raw)
					}
				}
				var tmdbArg any
				if it.TMDBID > 0 {
					tmdbArg = it.TMDBID
				}
				var tvdbArg any
				if tv := strings.TrimSpace(it.TVDBID); tv != "" {
					if n, err := strconv.Atoi(tv); err == nil {
						tvdbArg = n
					} else if d.Dialect != DialectPostgres {
						tvdbArg = tv
					}
				}
				modDate := strings.TrimSpace(it.LstModDate)
				if modDate == "" {
					modDate = nowStr
				}
				args = append(args,
					strings.TrimSpace(it.Server),
					strings.TrimSpace(it.Library),
					strings.TrimSpace(it.ItemID),
					strings.TrimSpace(it.ItemType),
					strings.TrimSpace(it.Title),
					strings.TrimSpace(it.OriginalTitle),
					strings.TrimSpace(it.Year),
					tmdbArg,
					strings.ToLower(strings.TrimSpace(it.IMDBID)),
					tvdbArg,
					strings.TrimSpace(it.Path),
					seasonJSON,
					"{}",
					modDate,
				)
			}
			q := `INSERT INTO mediaserveritem (
				server, library, item_id, item_type, title, original_title, year,
				tmdbid, imdbid, tvdbid, path, seasoninfo, note, lst_mod_date
			) VALUES ` + strings.Join(placeholders, ",") + `
			ON CONFLICT (server, item_id) DO UPDATE SET
				library = excluded.library,
				item_type = excluded.item_type,
				title = excluded.title,
				original_title = excluded.original_title,
				year = excluded.year,
				tmdbid = excluded.tmdbid,
				imdbid = excluded.imdbid,
				tvdbid = excluded.tvdbid,
				path = excluded.path,
				seasoninfo = excluded.seasoninfo,
				lst_mod_date = excluded.lst_mod_date
			WHERE ` + diffCond
			if _, err := tx.Exec(ctx, q, args...); err != nil {
				return err
			}
		}
		return nil
	})
}

func parseSeasonInfoJSON(raw string) map[int][]int {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "null" || trimmed == "{}" {
		return nil
	}
	var m map[string][]int
	if err := json.Unmarshal([]byte(trimmed), &m); err != nil {
		return nil
	}
	out := make(map[int][]int, len(m))
	for k, eps := range m {
		s, err := strconv.Atoi(strings.TrimSpace(k))
		if err != nil || s < 0 {
			continue
		}
		var clean []int
		for _, ep := range eps {
			if ep > 0 {
				clean = append(clean, ep)
			}
		}
		if len(clean) > 0 {
			sort.Ints(clean)
			out[s] = clean
		}
	}
	return out
}

func mergeIntSliceMap(dst, src map[int][]int) {
	if dst == nil || len(src) == 0 {
		return
	}
	for k, vals := range src {
		if len(vals) == 0 {
			continue
		}
		set := make(map[int]struct{}, len(dst[k])+len(vals))
		for _, v := range dst[k] {
			if v > 0 {
				set[v] = struct{}{}
			}
		}
		for _, v := range vals {
			if v > 0 {
				set[v] = struct{}{}
			}
		}
		merged := make([]int, 0, len(set))
		for v := range set {
			merged = append(merged, v)
		}
		sort.Ints(merged)
		dst[k] = merged
	}
}
