package chain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/db"
	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/indexer"
)

// ==================== DBSiteRepository ====================

// DBSiteRepository 直连存量 site 与 siteuserdata 表，实现 chain.SiteRepository。
type DBSiteRepository struct {
	db          *db.DB
	publicCache map[string]bool
}

// NewDBSiteRepository 创建基于 internal/db 的站点仓库适配器（自动回填内置 bundle 的公开站标记）。
func NewDBSiteRepository(database *db.DB) *DBSiteRepository {
	pubMap := make(map[string]bool)
	if reg, err := indexer.NewBundleRegistry(""); err == nil {
		for dom, def := range reg.GetIndexSites() {
			if def.Public {
				pubMap[indexer.NormalizeDomain(dom)] = true
			}
		}
	}
	return &DBSiteRepository{
		db:          database,
		publicCache: pubMap,
	}
}

// WithBundleRegistry 允许显式注入带热更覆盖的 BundleRegistry 以刷新公开站标记。
func (r *DBSiteRepository) WithBundleRegistry(reg *indexer.BundleRegistry) *DBSiteRepository {
	if reg == nil {
		return r
	}
	pubMap := make(map[string]bool)
	for dom, def := range reg.GetIndexSites() {
		if def.Public {
			pubMap[indexer.NormalizeDomain(dom)] = true
		}
	}
	r.publicCache = pubMap
	return r
}

func (r *DBSiteRepository) ListActiveSites(ctx context.Context) ([]indexer.RuntimeSiteConfig, error) {
	rows, err := r.db.Query(ctx, `
		SELECT id, name, domain, url, pri, rss, cookie, ua, apikey, token,
		       proxy, filter, render, public, limit_interval, limit_count,
		       limit_seconds, timeout, is_active, downloader
		FROM site
		WHERE is_active = ?
		ORDER BY pri ASC, id ASC`, true)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []indexer.RuntimeSiteConfig
	for rows.Next() {
		var (
			cfg                                                                  indexer.RuntimeSiteConfig
			domainStr, rss, cookie, ua, apikey, token, filterStr, downloaderStr  sql.NullString
			pri, proxyInt, renderInt, pubInt, limInt, limCnt, limSec, timeoutInt sql.NullInt64
			isActive                                                             sql.NullBool
		)
		if err := rows.Scan(
			&cfg.ID, &cfg.Name, &domainStr, &cfg.URL, &pri, &rss, &cookie, &ua, &apikey, &token,
			&proxyInt, &filterStr, &renderInt, &pubInt, &limInt, &limCnt,
			&limSec, &timeoutInt, &isActive, &downloaderStr,
		); err != nil {
			return nil, err
		}
		cfg.Domain = domainStr.String
		cfg.Pri = int(pri.Int64)
		cfg.RSS = rss.String
		cfg.Cookie = cookie.String
		cfg.UA = ua.String
		cfg.APIKey = apikey.String
		cfg.Token = token.String
		cfg.Proxy = proxyInt.Int64 != 0
		cfg.Filter = filterStr.String
		cfg.Render = renderInt.Int64 != 0
		cfg.Public = pubInt.Int64 != 0
		if !cfg.Public && len(r.publicCache) > 0 {
			norm := indexer.NormalizeDomain(firstNonEmptyStr(cfg.Domain, cfg.URL))
			if r.publicCache[norm] {
				cfg.Public = true
			}
		}
		cfg.LimitInterval = int(limInt.Int64)
		cfg.LimitCount = int(limCnt.Int64)
		cfg.LimitSeconds = int(limSec.Int64)
		cfg.Timeout = int(timeoutInt.Int64)
		if cfg.Timeout <= 0 {
			cfg.Timeout = 15
		}
		cfg.IsActive = !isActive.Valid || isActive.Bool
		cfg.Downloader = downloaderStr.String
		out = append(out, cfg)
	}
	return out, rows.Err()
}

func (r *DBSiteRepository) UpdateSiteCredentials(ctx context.Context, siteID int64, cookie, ua string) error {
	nowStr := time.Now().Format("2006-01-02 15:04:05")
	_, err := r.db.Exec(ctx, `UPDATE site SET cookie = ?, ua = ?, lst_mod_date = ? WHERE id = ?`, cookie, ua, nowStr, siteID)
	return err
}

func (r *DBSiteRepository) SaveSiteUserData(ctx context.Context, data *indexer.SiteUserData) error {
	if data == nil {
		return nil
	}
	now := data.UpdatedAt
	if now.IsZero() {
		now = time.Now()
	}
	// 严格兼容存量 siteuserdata.seeding_info 表存 JSON 对象 {} 约束
	seedingJSON, _ := json.Marshal(data.SeedingInfoDBMap())
	_, err := r.db.Exec(ctx, `
		INSERT INTO siteuserdata (
			domain, name, username, userid, user_level, join_at, bonus,
			upload, download, ratio, seeding, leeching, seeding_size, leeching_size,
			seeding_info, message_unread, err_msg, updated_day, updated_time
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		data.Domain, data.SiteName, data.Username, data.UserID, data.UserLevel, data.JoinAt, data.Bonus,
		float64(data.Upload), float64(data.Download), data.Ratio, float64(data.Seeding), float64(data.Leeching),
		float64(data.SeedingSize), float64(data.LeechingSize), string(seedingJSON), data.MessageUnread, data.ErrMsg,
		now.Format("2006-01-02"), now.Format("15:04:05"),
	)
	return err
}

// ==================== DBSubscribeRepository ====================

// DBSubscribeRepository 直连存量 subscribe / subscribehistory / downloadfailure 表（零改列），实现 chain.SubscribeRepository。
type DBSubscribeRepository struct {
	db *db.DB
}

// NewDBSubscribeRepository 创建基于 internal/db 的订阅仓库适配器。
func NewDBSubscribeRepository(database *db.DB) *DBSubscribeRepository {
	return &DBSubscribeRepository{db: database}
}

const subscribeSelectCols = `
	id, name, year, type, keyword, tmdbid, imdbid, doubanid, bangumiid, season,
	poster, backdrop, description, vote, custom_words,
	total_episode, start_episode, lack_episode, note, state, last_update,
	username, sites, downloader, best_version, best_version_full, current_priority,
	episode_priority, version_rules, version_progress, decision_summary, version_mode,
	save_path, search_imdbid, skip_library_check, include_variants, include_variant_types,
	include, exclude, quality, resolution, effect, media_category, filter_groups, episode_group`

func scanSubscribeRow(row interface{ Scan(...any) error }) (*SubscribeRecord, error) {
	var (
		rec                                                                                                  SubscribeRecord
		year, mtype, keyword, imdb, douban, poster, backdrop, desc, customWords                              sql.NullString
		noteRaw, lastUpdate, username, sitesRaw, downloader                                                  sql.NullString
		epPriRaw, verRulesRaw, verProgRaw, decSumRaw, verMode, savePath, incVarTypesRaw                      sql.NullString
		inc, exc, qual, res, eff, mediaCat, filterGroupsRaw, epGroup                                         sql.NullString
		tmdbID, bangumiID, season, totalEp, startEp, lackEp, bestVer, bestVerFull, curPri, searchIMDB, skipL sql.NullInt64
		incVar                                                                                               sql.NullInt64
		vote                                                                                                 sql.NullFloat64
	)
	err := row.Scan(
		&rec.ID, &rec.Name, &year, &mtype, &keyword, &tmdbID, &imdb, &douban, &bangumiID, &season,
		&poster, &backdrop, &desc, &vote, &customWords,
		&totalEp, &startEp, &lackEp, &noteRaw, &rec.State, &lastUpdate,
		&username, &sitesRaw, &downloader, &bestVer, &bestVerFull, &curPri,
		&epPriRaw, &verRulesRaw, &verProgRaw, &decSumRaw, &verMode,
		&savePath, &searchIMDB, &skipL, &incVar, &incVarTypesRaw,
		&inc, &exc, &qual, &res, &eff, &mediaCat, &filterGroupsRaw, &epGroup,
	)
	if err != nil {
		return nil, err
	}
	rec.Year = year.String
	rec.Type = domain.NormalizeMediaType(mtype.String)
	rec.Keyword = keyword.String
	rec.TMDBID = int(tmdbID.Int64)
	rec.IMDBID = imdb.String
	rec.DoubanID = douban.String
	rec.BangumiID = int(bangumiID.Int64)
	rec.Season = int(season.Int64)
	rec.Poster = poster.String
	rec.Backdrop = backdrop.String
	rec.Description = desc.String
	rec.Vote = vote.Float64
	rec.CustomWords = customWords.String
	rec.TotalEpisode = int(totalEp.Int64)
	rec.StartEpisode = int(startEp.Int64)
	rec.LackEpisode = int(lackEp.Int64)
	rec.LastUpdate = lastUpdate.String
	rec.Username = username.String
	rec.Downloader = downloader.String
	rec.BestVersion = bestVer.Int64 != 0
	rec.BestVersionFull = bestVerFull.Int64 != 0
	rec.CurrentPriority = int(curPri.Int64)
	rec.VersionMode = verMode.String
	rec.SavePath = savePath.String
	rec.SearchIMDBID = searchIMDB.Int64 != 0
	rec.SkipLibraryCheck = skipL.Int64 != 0
	rec.IncludeVariants = incVar.Int64 != 0
	rec.Include = inc.String
	rec.Exclude = exc.String
	rec.Quality = qual.String
	rec.Resolution = res.String
	rec.Effect = eff.String
	rec.MediaCategory = mediaCat.String
	if epGroup.Valid {
		v := epGroup.String
		rec.EpisodeGroup = &v
	}

	unmarshalNullJSON(sitesRaw, &rec.Sites)
	unmarshalNullJSON(epPriRaw, &rec.EpisodePriority)
	unmarshalNullJSON(verRulesRaw, &rec.VersionRules)
	unmarshalNullJSON(verProgRaw, &rec.VersionProgress)
	unmarshalNullJSON(incVarTypesRaw, &rec.IncludeVariantTypes)
	unmarshalNullJSON(filterGroupsRaw, &rec.FilterGroups)
	if decSumRaw.Valid && strings.TrimSpace(decSumRaw.String) != "" {
		var hist SubscribeDecisionHistory
		if json.Unmarshal([]byte(decSumRaw.String), &hist) == nil {
			rec.DecisionSummary = &hist
		}
	}
	if noteRaw.Valid && strings.TrimSpace(noteRaw.String) != "" {
		trimmedNote := strings.TrimSpace(noteRaw.String)
		// 兼容存量 Python note 列为 JSON 数组 [1,2,3]（已存在/已完成集数）
		if strings.HasPrefix(trimmedNote, "[") {
			var epArr []int
			if json.Unmarshal([]byte(trimmedNote), &epArr) == nil {
				rec.CompletedEpisodes = epArr
			} else {
				var anyArr []any
				if json.Unmarshal([]byte(trimmedNote), &anyArr) == nil {
					for _, item := range anyArr {
						if n := toIntAny(item); n > 0 {
							rec.CompletedEpisodes = appendUniqueInt(rec.CompletedEpisodes, n)
						}
					}
				}
			}
		} else {
			var noteObj map[string]any
			if json.Unmarshal([]byte(trimmedNote), &noteObj) == nil && noteObj != nil {
				rec.Note = noteObj
				if h, ok := noteObj["hold_for_best_version"].(bool); ok {
					rec.HoldForBestVersion = h
				}
				if b, ok := noteObj["backfill_on_first_download"].(bool); ok {
					rec.BackfillOnFirstDL = b
				}
				if d, ok := noteObj["upgrade_min_delta"].(float64); ok {
					rec.UpgradeMinDelta = int(d)
				}
				if un, ok := noteObj["user_note"].(string); ok {
					rec.UserNote = un
				}
				if rg, ok := noteObj["release_group"].(string); ok {
					rec.ReleaseGroup = strings.TrimSpace(rg)
				}
				if eo, ok := noteObj["episode_offset"].(string); ok {
					rec.EpisodeOffset = strings.TrimSpace(eo)
				}
				if ts, ok := noteObj["target_storage"].(string); ok {
					rec.TargetStorage = strings.TrimSpace(ts)
				}
				if er, ok := noteObj["early_release"].(bool); ok {
					rec.EarlyRelease = er
				}
				if erd, ok := noteObj["early_release_days"]; ok {
					if days := toIntAny(erd); days > 0 {
						rec.EarlyReleaseDays = days
						rec.EarlyRelease = true
					}
				}
				if rawMissing, ok := noteObj["missing_episodes"]; ok {
					b, _ := json.Marshal(rawMissing)
					_ = json.Unmarshal(b, &rec.MissingEpisodes)
				}
				if rawComp, ok := noteObj["completed_episodes"]; ok {
					b, _ := json.Marshal(rawComp)
					_ = json.Unmarshal(b, &rec.CompletedEpisodes)
				}
				if rawRel, ok := noteObj["existing_rel_paths"]; ok {
					b, _ := json.Marshal(rawRel)
					_ = json.Unmarshal(b, &rec.ExistingRelPaths)
				}
			} else {
				// 兼容存量纯文本备注
				rec.UserNote = trimmedNote
			}
		}
	}
	return &rec, nil
}

func (r *DBSubscribeRepository) GetSubscribe(ctx context.Context, id int64) (*SubscribeRecord, error) {
	rec, err := scanSubscribeRow(r.db.QueryRow(ctx, `SELECT `+subscribeSelectCols+` FROM subscribe WHERE id = ? LIMIT 1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return rec, err
}

func (r *DBSubscribeRepository) ListActiveSubscribes(ctx context.Context) ([]*SubscribeRecord, error) {
	rows, err := r.db.Query(ctx, `SELECT `+subscribeSelectCols+` FROM subscribe WHERE state IN ('N', 'R', 'H') ORDER BY id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*SubscribeRecord
	for rows.Next() {
		rec, err := scanSubscribeRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

// ListAllSubscribes 查询全部未归档订阅（N/R/H/S/P 全部返回给前端列表与日历，暂停后绝不消失）。
func (r *DBSubscribeRepository) ListAllSubscribes(ctx context.Context) ([]*SubscribeRecord, error) {
	rows, err := r.db.Query(ctx, `SELECT `+subscribeSelectCols+` FROM subscribe ORDER BY id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*SubscribeRecord
	for rows.Next() {
		rec, err := scanSubscribeRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

func (r *DBSubscribeRepository) CreateSubscribe(ctx context.Context, sub *SubscribeRecord) (int64, error) {
	noteStr := encodeSubscribeNote(sub)
	sitesStr := marshalJSONStr(sub.Sites)
	epPriStr := marshalJSONStr(sub.EpisodePriority)
	verRulesStr := marshalJSONStr(sub.VersionRules)
	verProgStr := marshalJSONStr(sub.VersionProgress)
	decSumStr := marshalJSONStr(sub.DecisionSummary)
	incVarTypesStr := marshalJSONStr(sub.IncludeVariantTypes)
	filterGroupsStr := marshalJSONStr(sub.FilterGroups)
	var epGroupArg any
	if sub.EpisodeGroup != nil {
		epGroupArg = *sub.EpisodeGroup
	}
	nowStr := time.Now().Format("2006-01-02 15:04:05")
	args := []any{
		sub.Name, sub.Year, string(sub.Type), sub.Keyword, sub.TMDBID, sub.IMDBID, sub.DoubanID, sub.BangumiID, sub.Season,
		sub.Poster, sub.Backdrop, sub.Description, sub.Vote, sub.CustomWords,
		sub.TotalEpisode, sub.StartEpisode, sub.LackEpisode, noteStr, sub.State, nowStr, nowStr,
		sub.Username, sitesStr, sub.Downloader, boolToInt(sub.BestVersion), boolToInt(sub.BestVersionFull), sub.CurrentPriority,
		epPriStr, verRulesStr, verProgStr, decSumStr, sub.VersionMode,
		sub.SavePath, boolToInt(sub.SearchIMDBID), boolToInt(sub.SkipLibraryCheck), boolToInt(sub.IncludeVariants), incVarTypesStr,
		sub.Include, sub.Exclude, sub.Quality, sub.Resolution, sub.Effect, sub.MediaCategory, filterGroupsStr, epGroupArg,
	}
	q := `INSERT INTO subscribe (
		name, year, type, keyword, tmdbid, imdbid, doubanid, bangumiid, season,
		poster, backdrop, description, vote, custom_words,
		total_episode, start_episode, lack_episode, note, state, last_update, date,
		username, sites, downloader, best_version, best_version_full, current_priority,
		episode_priority, version_rules, version_progress, decision_summary, version_mode,
		save_path, search_imdbid, skip_library_check, include_variants, include_variant_types,
		include, exclude, quality, resolution, effect, media_category, filter_groups, episode_group
	) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`

	if r.db.Dialect == db.DialectPostgres {
		var id int64
		err := r.db.QueryRowWrite(ctx, q+` RETURNING id`, args...).Scan(&id)
		return id, err
	}
	res, err := r.db.Exec(ctx, q, args...)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (r *DBSubscribeRepository) SaveSubscribe(ctx context.Context, sub *SubscribeRecord) error {
	noteStr := encodeSubscribeNote(sub)
	var epGroupArg any
	if sub.EpisodeGroup != nil {
		epGroupArg = *sub.EpisodeGroup
	}
	_, err := r.db.Exec(ctx, `
		UPDATE subscribe SET
			name = ?, year = ?, type = ?, keyword = ?, tmdbid = ?, imdbid = ?, doubanid = ?, bangumiid = ?, season = ?,
			poster = ?, backdrop = ?, description = ?, vote = ?, custom_words = ?,
			total_episode = ?, start_episode = ?,
			lack_episode = ?, note = ?, state = ?, last_update = ?, sites = ?, downloader = ?,
			best_version = ?, best_version_full = ?, current_priority = ?, episode_priority = ?,
			version_rules = ?, version_progress = ?, decision_summary = ?, version_mode = ?,
			save_path = ?, search_imdbid = ?, skip_library_check = ?, include_variants = ?,
			include_variant_types = ?, include = ?, exclude = ?, quality = ?, resolution = ?,
			effect = ?, media_category = ?, filter_groups = ?, episode_group = ?
		WHERE id = ?`,
		sub.Name, sub.Year, string(sub.Type), sub.Keyword, sub.TMDBID, sub.IMDBID, sub.DoubanID, sub.BangumiID, sub.Season,
		sub.Poster, sub.Backdrop, sub.Description, sub.Vote, sub.CustomWords,
		sub.TotalEpisode, sub.StartEpisode,
		sub.LackEpisode, noteStr, sub.State, sub.LastUpdate, marshalJSONStr(sub.Sites), sub.Downloader,
		boolToInt(sub.BestVersion), boolToInt(sub.BestVersionFull), sub.CurrentPriority, marshalJSONStr(sub.EpisodePriority),
		marshalJSONStr(sub.VersionRules), marshalJSONStr(sub.VersionProgress), marshalJSONStr(sub.DecisionSummary), sub.VersionMode,
		sub.SavePath, boolToInt(sub.SearchIMDBID), boolToInt(sub.SkipLibraryCheck), boolToInt(sub.IncludeVariants),
		marshalJSONStr(sub.IncludeVariantTypes), sub.Include, sub.Exclude, sub.Quality, sub.Resolution,
		sub.Effect, sub.MediaCategory, marshalJSONStr(sub.FilterGroups), epGroupArg,
		sub.ID,
	)
	return err
}

func (r *DBSubscribeRepository) ArchiveSubscribe(ctx context.Context, sub *SubscribeRecord) error {
	return r.db.WithTx(ctx, func(tx *db.Tx) error {
		var epGroupArg any
		if sub.EpisodeGroup != nil {
			epGroupArg = *sub.EpisodeGroup
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO subscribehistory (
				name, year, type, keyword, tmdbid, imdbid, doubanid, bangumiid, season,
				poster, backdrop, description, vote, custom_words,
				total_episode, start_episode, date, username, sites, best_version, best_version_full,
				episode_priority, version_rules, version_progress, version_mode, save_path,
				search_imdbid, media_category, filter_groups, episode_group
			) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			sub.Name, sub.Year, string(sub.Type), sub.Keyword, sub.TMDBID, sub.IMDBID, sub.DoubanID, sub.BangumiID, sub.Season,
			sub.Poster, sub.Backdrop, sub.Description, sub.Vote, sub.CustomWords,
			sub.TotalEpisode, sub.StartEpisode, time.Now().Format("2006-01-02 15:04:05"), sub.Username,
			marshalJSONStr(sub.Sites), boolToInt(sub.BestVersion), boolToInt(sub.BestVersionFull),
			marshalJSONStr(sub.EpisodePriority), marshalJSONStr(sub.VersionRules), marshalJSONStr(sub.VersionProgress),
			sub.VersionMode, sub.SavePath, boolToInt(sub.SearchIMDBID), sub.MediaCategory,
			marshalJSONStr(sub.FilterGroups), epGroupArg,
		)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `DELETE FROM subscribe WHERE id = ?`, sub.ID)
		return err
	})
}

func (r *DBSubscribeRepository) RecordDownloadFailure(ctx context.Context, rec DownloadFailureRecord) error {
	fp := strings.ToLower(strings.TrimSpace(rec.Fingerprint))
	if fp == "" {
		return nil
	}
	failedAt := rec.FailedAt.UTC().Format(time.RFC3339)
	nextRetry := rec.CooldownEnd.UTC().Format(time.RFC3339)
	return r.db.WithTx(ctx, func(tx *db.Tx) error {
		var existingID int64
		err := tx.QueryRow(ctx, `SELECT id FROM downloadfailure WHERE fingerprint = ? LIMIT 1`, fp).Scan(&existingID)
		if errors.Is(err, sql.ErrNoRows) {
			_, err = tx.Exec(ctx, `
				INSERT INTO downloadfailure (
					fingerprint, torrent_id, torrent_name, error_message, retry_count,
					first_failed_at, last_failed_at, next_retry_at
				) VALUES (?, ?, ?, ?, 1, ?, ?, ?)`,
				fp, rec.InfoHash, rec.Title, rec.Reason, failedAt, failedAt, nextRetry,
			)
			return err
		}
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `
			UPDATE downloadfailure
			SET error_message = ?, retry_count = retry_count + 1, last_failed_at = ?, next_retry_at = ?
			WHERE id = ?`,
			rec.Reason, failedAt, nextRetry, existingID,
		)
		return err
	})
}

func parseDownloadFailureTime(raw string) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{
		time.RFC3339Nano,
		time.RFC3339,
	} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	// 兼容存量 Python 写入的无时区本地时间格式（如 "2026-12-05 19:12:29" / "2026-12-05T19:12:29"）
	for _, layout := range []string{
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05.999999999",
		"2006-01-02T15:04:05",
	} {
		if t, err := time.ParseInLocation(layout, s, time.Local); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func (r *DBSubscribeRepository) IsDownloadBlacklisted(ctx context.Context, fingerprint string, now time.Time) (bool, error) {
	fp := strings.ToLower(strings.TrimSpace(fingerprint))
	if fp == "" {
		return false, nil
	}
	var nextRetry sql.NullString
	err := r.db.QueryRow(ctx, `SELECT next_retry_at FROM downloadfailure WHERE fingerprint = ? LIMIT 1`, fp).Scan(&nextRetry)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !nextRetry.Valid || strings.TrimSpace(nextRetry.String) == "" {
		return false, nil
	}
	until, ok := parseDownloadFailureTime(nextRetry.String)
	if !ok {
		return false, nil
	}
	return now.UTC().Before(until.UTC()), nil
}

// HasDownloadOrTransferHashForOtherTMDB 检查指定 info_hash 是否已被另一个不同 TMDBID 的作品下载或入库占用，避免跨代翻拍冲突。
func (r *DBSubscribeRepository) HasDownloadOrTransferHashForOtherTMDB(ctx context.Context, infoHash string, tmdbID int, _ domain.MediaType) (bool, int, error) {
	if r == nil {
		return false, 0, nil
	}
	return hasDownloadHashConflictForOtherTMDB(ctx, r.db, infoHash, tmdbID)
}

func hasDownloadHashConflictForOtherTMDB(ctx context.Context, database *db.DB, infoHash string, tmdbID int) (bool, int, error) {
	h := strings.ToLower(strings.TrimSpace(infoHash))
	if database == nil || h == "" || tmdbID <= 0 {
		return false, 0, nil
	}
	var conflictTMDB sql.NullInt64
	// 仅当冲突 TMDBID 仍存在对应订阅（未删除）、已归档历史或已成功整理入库时视为有效占用；
	// 若用户已主动 DELETE 删除了未入库的误匹配订阅，其历史 downloadhistory 不应永久封锁重新识别订阅。
	err := database.QueryRow(ctx, `
		SELECT tmdbid FROM (
			SELECT dh.tmdbid AS tmdbid
			FROM downloadhistory dh
			WHERE LOWER(TRIM(dh.download_hash)) = ?
			  AND COALESCE(dh.tmdbid, 0) > 0
			  AND dh.tmdbid != ?
			  AND (
				EXISTS (SELECT 1 FROM subscribe s WHERE COALESCE(s.tmdbid, 0) = dh.tmdbid)
				OR EXISTS (SELECT 1 FROM subscribehistory sh WHERE COALESCE(sh.tmdbid, 0) = dh.tmdbid)
				OR EXISTS (SELECT 1 FROM transferhistory th WHERE LOWER(TRIM(th.download_hash)) = ? AND COALESCE(th.tmdbid, 0) = dh.tmdbid AND th.status = ?)
			  )
			UNION ALL
			SELECT th.tmdbid AS tmdbid
			FROM transferhistory th
			WHERE LOWER(TRIM(th.download_hash)) = ?
			  AND COALESCE(th.tmdbid, 0) > 0
			  AND th.tmdbid != ?
			  AND th.status = ?
		) AS t LIMIT 1`,
		h, tmdbID, h, true, h, tmdbID, true,
	).Scan(&conflictTMDB)
	if errors.Is(err, sql.ErrNoRows) {
		return false, 0, nil
	}
	if err != nil {
		return false, 0, err
	}
	return conflictTMDB.Int64 > 0, int(conflictTMDB.Int64), nil
}

// ==================== DBTransferHistoryStore ====================

// DBTransferHistoryStore 直连存量 transferhistory 表（严禁改写原表列定义），实现 chain.TransferHistoryStore。
type DBTransferHistoryStore struct {
	db *db.DB
}

// NewDBTransferHistoryStore 创建基于 internal/db 的整理历史写入器。
func NewDBTransferHistoryStore(database *db.DB) *DBTransferHistoryStore {
	return &DBTransferHistoryStore{db: database}
}

func (s *DBTransferHistoryStore) InsertTransferHistory(ctx context.Context, rec *TransferHistoryRecord) (int64, error) {
	// 对齐老 Neo TransferHistoryOper.add_force：同一源文件（src + src_storage）再次整理或重新整理时，
	// 自动清理历史旧记录后再写入最新记录，避免同一文件在整理记录页重复堆叠。
	srcTrim := strings.TrimSpace(rec.Src)
	if srcTrim != "" {
		normSrcStorage := strings.ToLower(strings.TrimSpace(rec.SrcStorage))
		if normSrcStorage == "" {
			normSrcStorage = "local"
		}
		_, _ = s.db.Exec(ctx,
			`DELETE FROM transferhistory WHERE src = ? AND COALESCE(NULLIF(LOWER(TRIM(src_storage)), ''), 'local') = ?`,
			srcTrim, normSrcStorage,
		)
	}
	var srcItemJSON, destItemJSON sql.NullString
	if len(rec.SrcFileItem) > 0 {
		if b, err := json.Marshal(rec.SrcFileItem); err == nil {
			srcItemJSON = sql.NullString{String: string(b), Valid: true}
		}
	}
	if len(rec.DestFileItem) > 0 {
		if b, err := json.Marshal(rec.DestFileItem); err == nil {
			destItemJSON = sql.NullString{String: string(b), Valid: true}
		}
	}
	q := `INSERT INTO transferhistory (
		src, src_storage, src_fileitem, dest, dest_storage, dest_fileitem,
		mode, type, category, title, year,
		tmdbid, imdbid, seasons, episodes, episode_group, image, download_hash, status, errmsg, date
	) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`
	args := []any{
		rec.Src, rec.SrcStorage, srcItemJSON, rec.Dest, rec.DestStorage, destItemJSON,
		rec.Mode, string(rec.Type), strings.TrimSpace(rec.Category), rec.Title, rec.Year,
		rec.TMDBID, rec.IMDBID, rec.Seasons, rec.Episodes, strings.TrimSpace(rec.EpisodeGroup), strings.TrimSpace(rec.Image),
		strings.ToLower(strings.TrimSpace(rec.DownloadHash)),
		rec.Status, rec.ErrMsg, rec.Date,
	}
	if s.db.Dialect == db.DialectPostgres {
		var id int64
		err := s.db.QueryRowWrite(ctx, q+` RETURNING id`, args...).Scan(&id)
		return id, err
	}
	res, err := s.db.Exec(ctx, q, args...)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// DeleteTransferHistoryByID 按 ID 删除单条整理历史记录（供异步重新整理完成后清理旧 ID）。
func (s *DBTransferHistoryStore) DeleteTransferHistoryByID(ctx context.Context, id int64) error {
	if s == nil || s.db == nil || id <= 0 {
		return nil
	}
	return s.db.DeleteTransferHistory(ctx, id)
}

// ---------- 辅助函数 ----------

func encodeSubscribeNote(sub *SubscribeRecord) string {
	note := make(map[string]any)
	for k, v := range sub.Note {
		note[k] = v
	}
	note["hold_for_best_version"] = sub.HoldForBestVersion
	note["backfill_on_first_download"] = sub.BackfillOnFirstDL
	if sub.UpgradeMinDelta > 0 {
		note["upgrade_min_delta"] = sub.UpgradeMinDelta
	}
	if len(sub.MissingEpisodes) > 0 {
		note["missing_episodes"] = sub.MissingEpisodes
	} else {
		delete(note, "missing_episodes")
	}
	if len(sub.CompletedEpisodes) > 0 {
		note["completed_episodes"] = sub.CompletedEpisodes
	} else {
		delete(note, "completed_episodes")
	}
	if len(sub.ExistingRelPaths) > 0 {
		note["existing_rel_paths"] = sub.ExistingRelPaths
	} else {
		delete(note, "existing_rel_paths")
	}
	if sub.EarlyRelease || sub.EarlyReleaseDays > 0 {
		note["early_release"] = true
		if sub.EarlyReleaseDays > 0 {
			note["early_release_days"] = sub.EarlyReleaseDays
		} else {
			delete(note, "early_release_days")
		}
	} else {
		delete(note, "early_release")
		delete(note, "early_release_days")
	}
	if sub.UserNote != "" {
		note["user_note"] = sub.UserNote
	} else {
		delete(note, "user_note")
	}
	if strings.TrimSpace(sub.ReleaseGroup) != "" {
		note["release_group"] = strings.TrimSpace(sub.ReleaseGroup)
	} else {
		delete(note, "release_group")
	}
	if strings.TrimSpace(sub.EpisodeOffset) != "" {
		note["episode_offset"] = strings.TrimSpace(sub.EpisodeOffset)
	} else {
		delete(note, "episode_offset")
	}
	if strings.TrimSpace(sub.TargetStorage) != "" {
		note["target_storage"] = strings.TrimSpace(sub.TargetStorage)
	} else {
		delete(note, "target_storage")
	}
	raw, _ := json.Marshal(note)
	return string(raw)
}

func marshalJSONStr(v any) sql.NullString {
	if v == nil {
		return sql.NullString{Valid: false}
	}
	raw, err := json.Marshal(v)
	if err != nil || len(raw) == 0 {
		return sql.NullString{Valid: false}
	}
	return sql.NullString{String: string(raw), Valid: true}
}

func unmarshalNullJSON(ns sql.NullString, dst any) {
	if !ns.Valid || strings.TrimSpace(ns.String) == "" {
		return
	}
	_ = json.Unmarshal([]byte(ns.String), dst)
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
