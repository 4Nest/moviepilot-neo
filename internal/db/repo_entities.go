package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

// ==================== McpApiKey (个人 mpm_ 令牌持久化) ====================

// CreateMcpApiKey 创建个人 MCP 令牌记录（仅保存 SHA-256 哈希与前缀，严禁存明文）。
func (d *DB) CreateMcpApiKey(ctx context.Context, k *McpApiKey) (*McpApiKey, error) {
	if k.CreatedAt.IsZero() {
		k.CreatedAt = time.Now().UTC()
	}
	if d.Dialect == DialectPostgres {
		err := d.QueryRowWrite(ctx,
			`INSERT INTO mcpapikey (user_id, owner_identity, key_id, key_hash, key_prefix, name, created_at, expires_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`,
			k.UserID, k.OwnerIdentity, k.KeyID, k.KeyHash, k.KeyPrefix, k.Name, k.CreatedAt, k.ExpiresAt,
		).Scan(&k.ID)
		return k, err
	}
	res, err := d.Exec(ctx,
		`INSERT INTO mcpapikey (user_id, owner_identity, key_id, key_hash, key_prefix, name, created_at, expires_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		k.UserID, k.OwnerIdentity, k.KeyID, k.KeyHash, k.KeyPrefix, k.Name, k.CreatedAt, k.ExpiresAt,
	)
	if err != nil {
		return nil, err
	}
	k.ID, _ = res.LastInsertId()
	return k, nil
}

// ListMcpApiKeysByUser 按用户 ID（及可选 owner_identity）列出个人 MCP 令牌。
func (d *DB) ListMcpApiKeysByUser(ctx context.Context, userID int64, ownerIdentity string) ([]McpApiKey, error) {
	q := `SELECT id, user_id, owner_identity, key_id, key_hash, key_prefix, name, created_at, expires_at, last_used_at
		  FROM mcpapikey WHERE user_id = ?`
	args := []any{userID}
	if ownerIdentity != "" {
		q += ` AND owner_identity = ?`
		args = append(args, ownerIdentity)
	}
	q += ` ORDER BY created_at DESC, id DESC`
	rows, err := d.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]McpApiKey, 0)
	for rows.Next() {
		k, err := scanMcpApiKey(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *k)
	}
	return out, rows.Err()
}

// GetMcpApiKeyByHash 按 SHA-256 哈希查询个人 MCP 令牌记录。
func (d *DB) GetMcpApiKeyByHash(ctx context.Context, keyHash string) (*McpApiKey, error) {
	k, err := scanMcpApiKey(d.QueryRow(ctx,
		`SELECT id, user_id, owner_identity, key_id, key_hash, key_prefix, name, created_at, expires_at, last_used_at
		 FROM mcpapikey WHERE key_hash = ? LIMIT 1`, keyHash))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return k, err
}

// ListAllMcpApiKeys 供超级管理员列出全部个人 MCP 令牌元数据（严禁含明文）。
func (d *DB) ListAllMcpApiKeys(ctx context.Context) ([]McpApiKey, error) {
	rows, err := d.Query(ctx,
		`SELECT id, user_id, owner_identity, key_id, key_hash, key_prefix, name, created_at, expires_at, last_used_at
		 FROM mcpapikey ORDER BY created_at DESC, id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]McpApiKey, 0)
	for rows.Next() {
		k, err := scanMcpApiKey(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *k)
	}
	return out, rows.Err()
}

// DeleteMcpApiKey 按用户与 key_id 删除吊销令牌。
func (d *DB) DeleteMcpApiKey(ctx context.Context, userID int64, keyID, ownerIdentity string) (bool, error) {
	q := `DELETE FROM mcpapikey WHERE user_id = ? AND key_id = ?`
	args := []any{userID, keyID}
	if ownerIdentity != "" {
		q += ` AND owner_identity = ?`
		args = append(args, ownerIdentity)
	}
	res, err := d.Exec(ctx, q, args...)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// DeleteMcpApiKeyByKeyID 供超级管理员按 key_id 强制吊销任意用户的 MCP 个人令牌。
func (d *DB) DeleteMcpApiKeyByKeyID(ctx context.Context, keyID string) (bool, error) {
	res, err := d.Exec(ctx, `DELETE FROM mcpapikey WHERE key_id = ?`, keyID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// TouchMcpApiKeyLastUsed 更新个人 MCP 令牌最近使用时间。
func (d *DB) TouchMcpApiKeyLastUsed(ctx context.Context, keyID string, usedAt time.Time) error {
	_, err := d.Exec(ctx, `UPDATE mcpapikey SET last_used_at = ? WHERE key_id = ?`, usedAt.UTC(), keyID)
	return err
}

func scanMcpApiKey(row interface{ Scan(...any) error }) (*McpApiKey, error) {
	var k McpApiKey
	var expiresAt, lastUsedAt sql.NullTime
	if err := row.Scan(
		&k.ID, &k.UserID, &k.OwnerIdentity, &k.KeyID, &k.KeyHash,
		&k.KeyPrefix, &k.Name, &k.CreatedAt, &expiresAt, &lastUsedAt,
	); err != nil {
		return nil, err
	}
	if expiresAt.Valid {
		t := expiresAt.Time
		k.ExpiresAt = &t
	}
	if lastUsedAt.Valid {
		t := lastUsedAt.Time
		k.LastUsedAt = &t
	}
	return &k, nil
}

// ==================== Site / SiteStatistic / SiteUserData ====================

// SiteRow 对应存量 site 表（安全投影：敏感 cookie/apikey/token 仅内部使用，API 层按需脱敏）。
type SiteRow struct {
	ID            int64          `json:"id"`
	Name          string         `json:"name"`
	Domain        string         `json:"domain"`
	URL           string         `json:"url"`
	Pri           int            `json:"pri"`
	RSS           string         `json:"rss,omitempty"`
	Cookie        string         `json:"cookie,omitempty"`
	UA            string         `json:"ua,omitempty"`
	APIKey        string         `json:"apikey,omitempty"`
	Token         string         `json:"token,omitempty"`
	Proxy         int            `json:"proxy"`
	Filter        string         `json:"filter,omitempty"`
	Render        int            `json:"render"`
	Public        int            `json:"public"`
	Note          map[string]any `json:"note,omitempty"`
	LimitInterval int            `json:"limit_interval"`
	LimitCount    int            `json:"limit_count"`
	LimitSeconds  int            `json:"limit_seconds"`
	Timeout       int            `json:"timeout"`
	IsActive      bool           `json:"is_active"`
	LstModDate    string         `json:"lst_mod_date,omitempty"`
	Downloader    string         `json:"downloader,omitempty"`
}

func cloneSiteRow(r SiteRow) SiteRow {
	if r.Note != nil {
		cp := make(map[string]any, len(r.Note))
		for k, v := range r.Note {
			cp[k] = cloneConfigValue(v)
		}
		r.Note = cp
	}
	return r
}

func (d *DB) loadSiteSnapshot(ctx context.Context) (*siteCacheSnapshot, error) {
	if snap := d.siteCache.Load(); snap != nil {
		return snap, nil
	}
	const q = `SELECT id, name, COALESCE(domain,''), url, COALESCE(pri,1), COALESCE(rss,''),
		COALESCE(cookie,''), COALESCE(ua,''), COALESCE(apikey,''), COALESCE(token,''),
		COALESCE(proxy,0), COALESCE(filter,''), COALESCE(render,0), COALESCE(public,0),
		note, COALESCE(limit_interval,0), COALESCE(limit_count,0), COALESCE(limit_seconds,0),
		COALESCE(timeout,15), is_active, COALESCE(lst_mod_date,''), COALESCE(downloader,'')
		FROM site ORDER BY pri ASC, id ASC`
	rows, err := d.Query(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]SiteRow, 0, 32)
	byID := make(map[int64]int, 32)
	for rows.Next() {
		var r SiteRow
		var noteRaw sql.NullString
		var isActive sql.NullBool
		if err := rows.Scan(
			&r.ID, &r.Name, &r.Domain, &r.URL, &r.Pri, &r.RSS,
			&r.Cookie, &r.UA, &r.APIKey, &r.Token,
			&r.Proxy, &r.Filter, &r.Render, &r.Public,
			&noteRaw, &r.LimitInterval, &r.LimitCount, &r.LimitSeconds,
			&r.Timeout, &isActive, &r.LstModDate, &r.Downloader,
		); err != nil {
			return nil, err
		}
		r.IsActive = !isActive.Valid || isActive.Bool
		if v, ok := decodeJSONValue(noteRaw).(map[string]any); ok {
			r.Note = v
		}
		byID[r.ID] = len(out)
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	snap := &siteCacheSnapshot{list: out, byID: byID}
	d.siteCache.Store(snap)
	return snap, nil
}

// ListSites 按优先级顺序列出全部站点（命中进程内原子快照缓存，写操作自动失效）。
func (d *DB) ListSites(ctx context.Context) ([]SiteRow, error) {
	snap, err := d.loadSiteSnapshot(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]SiteRow, len(snap.list))
	for i := range snap.list {
		out[i] = cloneSiteRow(snap.list[i])
	}
	return out, nil
}

// GetSiteByID 按主键 O(1) 查询站点（命中进程内原子快照缓存，消除 170 万次全表扫描）。
func (d *DB) GetSiteByID(ctx context.Context, id int64) (*SiteRow, error) {
	snap, err := d.loadSiteSnapshot(ctx)
	if err != nil {
		return nil, err
	}
	idx, ok := snap.byID[id]
	if !ok {
		return nil, nil
	}
	cp := cloneSiteRow(snap.list[idx])
	return &cp, nil
}

// UpsertSite 新增或更新站点记录。
func (d *DB) UpsertSite(ctx context.Context, s *SiteRow) (*SiteRow, error) {
	if s.LstModDate == "" {
		s.LstModDate = time.Now().Format("2006-01-02 15:04:05")
	}
	if s.Timeout <= 0 {
		s.Timeout = 15
	}
	noteEnc, _ := encodeJSONValue(s.Note)
	if s.ID > 0 {
		_, err := d.Exec(ctx,
			`UPDATE site SET name=?, domain=?, url=?, pri=?, rss=?, cookie=?, ua=?, apikey=?, token=?,
			 proxy=?, filter=?, render=?, public=?, note=?, limit_interval=?, limit_count=?, limit_seconds=?,
			 timeout=?, is_active=?, lst_mod_date=?, downloader=? WHERE id=?`,
			s.Name, s.Domain, s.URL, s.Pri, s.RSS, s.Cookie, s.UA, s.APIKey, s.Token,
			s.Proxy, s.Filter, s.Render, s.Public, noteEnc, s.LimitInterval, s.LimitCount, s.LimitSeconds,
			s.Timeout, s.IsActive, s.LstModDate, s.Downloader, s.ID,
		)
		return s, err
	}
	if d.Dialect == DialectPostgres {
		err := d.QueryRowWrite(ctx,
			`INSERT INTO site (name, domain, url, pri, rss, cookie, ua, apikey, token, proxy, filter, render, public, note, limit_interval, limit_count, limit_seconds, timeout, is_active, lst_mod_date, downloader)
			 VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) RETURNING id`,
			s.Name, s.Domain, s.URL, s.Pri, s.RSS, s.Cookie, s.UA, s.APIKey, s.Token,
			s.Proxy, s.Filter, s.Render, s.Public, noteEnc, s.LimitInterval, s.LimitCount, s.LimitSeconds,
			s.Timeout, s.IsActive, s.LstModDate, s.Downloader,
		).Scan(&s.ID)
		return s, err
	}
	res, err := d.Exec(ctx,
		`INSERT INTO site (name, domain, url, pri, rss, cookie, ua, apikey, token, proxy, filter, render, public, note, limit_interval, limit_count, limit_seconds, timeout, is_active, lst_mod_date, downloader)
		 VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		s.Name, s.Domain, s.URL, s.Pri, s.RSS, s.Cookie, s.UA, s.APIKey, s.Token,
		s.Proxy, s.Filter, s.Render, s.Public, noteEnc, s.LimitInterval, s.LimitCount, s.LimitSeconds,
		s.Timeout, s.IsActive, s.LstModDate, s.Downloader,
	)
	if err != nil {
		return nil, err
	}
	s.ID, _ = res.LastInsertId()
	return s, nil
}

// DeleteSiteByID 删除站点。
func (d *DB) DeleteSiteByID(ctx context.Context, id int64) error {
	_, err := d.Exec(ctx, `DELETE FROM site WHERE id = ?`, id)
	return err
}

// SiteStatisticRow 对应 sitestatistic 表。
type SiteStatisticRow struct {
	ID         int64  `json:"id"`
	Domain     string `json:"domain"`
	Success    int    `json:"success"`
	Fail       int    `json:"fail"`
	Seconds    int    `json:"seconds"`
	LstState   int    `json:"lst_state"`
	LstModDate string `json:"lst_mod_date,omitempty"`
	Note       any    `json:"note,omitempty"`
}

// ListSiteStatistics 查询全部站点统计记录。
func (d *DB) ListSiteStatistics(ctx context.Context) ([]SiteStatisticRow, error) {
	rows, err := d.Query(ctx, `SELECT id, COALESCE(domain,''), COALESCE(success,0), COALESCE(fail,0), COALESCE(seconds,0), COALESCE(lst_state,0), COALESCE(lst_mod_date,''), note FROM sitestatistic ORDER BY id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]SiteStatisticRow, 0)
	for rows.Next() {
		var r SiteStatisticRow
		var noteRaw sql.NullString
		if err := rows.Scan(&r.ID, &r.Domain, &r.Success, &r.Fail, &r.Seconds, &r.LstState, &r.LstModDate, &noteRaw); err != nil {
			return nil, err
		}
		r.Note = decodeJSONValue(noteRaw)
		out = append(out, r)
	}
	return out, rows.Err()
}

// SiteUserDataRow 对应 siteuserdata 表（API 层自动将 seeding_info 投影为二维数组 [[seeders, size], ...]）。
type SiteUserDataRow struct {
	ID                    int64   `json:"id"`
	Domain                string  `json:"domain"`
	Name                  string  `json:"name"`
	Username              string  `json:"username"`
	UserID                string  `json:"userid"`
	UserLevel             string  `json:"user_level"`
	JoinAt                string  `json:"join_at"`
	Bonus                 float64 `json:"bonus"`
	Upload                float64 `json:"upload"`
	Download              float64 `json:"download"`
	Ratio                 float64 `json:"ratio"`
	Seeding               float64 `json:"seeding"`
	Leeching              float64 `json:"leeching"`
	SeedingSize           float64 `json:"seeding_size"`
	LeechingSize          float64 `json:"leeching_size"`
	SeedingInfo           [][]any `json:"seeding_info"`
	MessageUnread         int     `json:"message_unread"`
	MessageUnreadContents any     `json:"message_unread_contents,omitempty"`
	ErrMsg                string  `json:"err_msg,omitempty"`
	UpdatedDay            string  `json:"updated_day"`
	UpdatedTime           string  `json:"updated_time"`
}

// ListLatestSiteUserData 获取各站点最新一天的用户数据快照，并将 seeding_info 投影为二维数组契约。
func (d *DB) ListLatestSiteUserData(ctx context.Context) ([]SiteUserDataRow, error) {
	const q = `
		SELECT u.id, COALESCE(u.domain,''), COALESCE(u.name,''), COALESCE(u.username,''), COALESCE(u.userid,''),
		       COALESCE(u.user_level,''), COALESCE(u.join_at,''), COALESCE(u.bonus,0), COALESCE(u.upload,0),
		       COALESCE(u.download,0), COALESCE(u.ratio,0), COALESCE(u.seeding,0), COALESCE(u.leeching,0),
		       COALESCE(u.seeding_size,0), COALESCE(u.leeching_size,0), u.seeding_info,
		       COALESCE(u.message_unread,0), u.message_unread_contents, COALESCE(u.err_msg,''),
		       COALESCE(u.updated_day,''), COALESCE(u.updated_time,'')
		FROM siteuserdata u
		INNER JOIN (
			SELECT domain, MAX(updated_day) AS latest_day
			FROM siteuserdata
			WHERE err_msg IS NULL OR err_msg = ''
			GROUP BY domain
		) sub ON u.domain = sub.domain AND u.updated_day = sub.latest_day
		ORDER BY u.updated_time DESC, u.id DESC
	`
	rows, err := d.Query(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	seen := make(map[string]bool)
	out := make([]SiteUserDataRow, 0)
	for rows.Next() {
		var r SiteUserDataRow
		var seedInfoRaw, msgRaw sql.NullString
		if err := rows.Scan(
			&r.ID, &r.Domain, &r.Name, &r.Username, &r.UserID,
			&r.UserLevel, &r.JoinAt, &r.Bonus, &r.Upload,
			&r.Download, &r.Ratio, &r.Seeding, &r.Leeching,
			&r.SeedingSize, &r.LeechingSize, &seedInfoRaw,
			&r.MessageUnread, &msgRaw, &r.ErrMsg,
			&r.UpdatedDay, &r.UpdatedTime,
		); err != nil {
			return nil, err
		}
		if seen[r.Domain] {
			continue
		}
		seen[r.Domain] = true
		r.SeedingInfo = projectSeedingInfoMatrix(decodeJSONValue(seedInfoRaw))
		r.MessageUnreadContents = decodeJSONValue(msgRaw)
		out = append(out, r)
	}
	return out, rows.Err()
}

// projectSeedingInfoMatrix 按契约将数据库中的 seeding_info ({} / list) 统一投影为二维数组 [[seeders, size], ...]。
func projectSeedingInfoMatrix(v any) [][]any {
	out := make([][]any, 0)
	switch x := v.(type) {
	case []any:
		for _, item := range x {
			if pair, ok := item.([]any); ok {
				out = append(out, pair)
			}
		}
	case map[string]any:
		for _, item := range x {
			if pair, ok := item.([]any); ok {
				out = append(out, pair)
			}
		}
	}
	return out
}

// ==================== TransferHistory (LEFT JOIN strm_record 投影) ====================

// TransferHistoryView 对应 /api/v1/history/transfer API 投影视图（含 cloud_uploaded/cloud_path/strm_path 联合字段）。
type TransferHistoryView struct {
	ID            int64  `json:"id"`
	Src           string `json:"src"`
	SrcStorage    string `json:"src_storage"`
	SrcFileItem   any    `json:"src_fileitem,omitempty"`
	Dest          string `json:"dest"`
	DestStorage   string `json:"dest_storage"`
	DestFileItem  any    `json:"dest_fileitem,omitempty"`
	Size          int64  `json:"size,omitempty"`
	Mode          string `json:"mode"`
	Type          string `json:"type"`
	Category      string `json:"category,omitempty"`
	Title         string `json:"title"`
	Year          string `json:"year,omitempty"`
	TMDBID        int    `json:"tmdbid,omitempty"`
	IMDBID        string `json:"imdbid,omitempty"`
	Seasons       string `json:"seasons,omitempty"`
	Episodes      string `json:"episodes,omitempty"`
	Image         string `json:"image,omitempty"`
	Downloader    string `json:"downloader,omitempty"`
	DownloadHash  string `json:"download_hash,omitempty"`
	Status        bool   `json:"status"`
	ErrMsg        string `json:"errmsg,omitempty"`
	Date          string `json:"date"`
	Files         any    `json:"files,omitempty"`
	EpisodeGroup  string `json:"episode_group,omitempty"`
	CloudUploaded bool   `json:"cloud_uploaded"`
	CloudPath     string `json:"cloud_path,omitempty"`
	StrmPath      string `json:"strm_path,omitempty"`
}

// buildWildcardLikePattern 将用户输入的搜索词转换为 SQL LIKE 模式（支持 * 与 ? 通配符，反斜杠转义）。
func buildWildcardLikePattern(raw string) string {
	var b strings.Builder
	hasWildcard := strings.ContainsAny(raw, "*?")
	if !hasWildcard {
		b.WriteByte('%')
	}
	for _, ch := range raw {
		switch ch {
		case '\\', '%', '_':
			b.WriteByte('\\')
			b.WriteRune(ch)
		case '*':
			b.WriteByte('%')
		case '?':
			b.WriteByte('_')
		default:
			b.WriteRune(ch)
		}
	}
	if !hasWildcard {
		b.WriteByte('%')
	}
	return b.String()
}

// extractSizeFromFileItem 从 transferhistory.src_fileitem / dest_fileitem JSON 中提取字节数。
func extractSizeFromFileItem(v any) int64 {
	m, ok := v.(map[string]any)
	if !ok || m == nil {
		return 0
	}
	switch n := m["size"].(type) {
	case float64:
		if n > 0 {
			return int64(n)
		}
	case int64:
		if n > 0 {
			return n
		}
	case int:
		if n > 0 {
			return int64(n)
		}
	case json.Number:
		if iv, err := n.Int64(); err == nil && iv > 0 {
			return iv
		}
	}
	return 0
}

// isZeroEpisodePlaceholder 判断是否为早期电影记录误写入的占位集号（E00 / E0）。
func isZeroEpisodePlaceholder(ep string) bool {
	trimmed := strings.ToUpper(strings.TrimSpace(ep))
	return trimmed == "E00" || trimmed == "E0" || trimmed == "0"
}

// ListTransferHistory 分页查询整理历史，并通过 LEFT JOIN strm_record 投影云端安全状态（绝不改写原表列）。
func (d *DB) ListTransferHistory(ctx context.Context, title string, statusFilter *bool, page, count int) ([]TransferHistoryView, int, error) {
	if page < 1 {
		page = 1
	}
	if count <= 0 {
		count = 30
	}
	if count > 1000 {
		count = 1000
	}
	where := []string{"1=1"}
	args := []any{}
	trimmedTitle := strings.TrimSpace(title)
	if trimmedTitle != "" {
		switch trimmedTitle {
		case "成功":
			if statusFilter == nil {
				where = append(where, "t.status = ?")
				args = append(args, true)
			}
		case "失败":
			if statusFilter == nil {
				where = append(where, "t.status = ?")
				args = append(args, false)
			}
		default:
			like := buildWildcardLikePattern(trimmedTitle)
			where = append(where, `(t.title LIKE ? ESCAPE '\' OR t.src LIKE ? ESCAPE '\' OR t.dest LIKE ? ESCAPE '\' OR t.category LIKE ? ESCAPE '\')`)
			args = append(args, like, like, like, like)
		}
	}
	if statusFilter != nil {
		where = append(where, "t.status = ?")
		args = append(args, *statusFilter)
	}
	whereSQL := strings.Join(where, " AND ")

	var total int
	_ = d.QueryRow(ctx, `SELECT COUNT(*) FROM transferhistory t WHERE `+whereSQL, args...).Scan(&total)

	q := `SELECT t.id, COALESCE(t.src,''), COALESCE(t.src_storage,''), t.src_fileitem,
		COALESCE(t.dest,''), COALESCE(t.dest_storage,''), t.dest_fileitem,
		COALESCE(t.mode,''), COALESCE(t.type,''), COALESCE(t.category,''), COALESCE(t.title,''), COALESCE(t.year,''),
		COALESCE(t.tmdbid,0), COALESCE(t.imdbid,''), COALESCE(t.seasons,''), COALESCE(t.episodes,''), COALESCE(t.image,''),
		COALESCE(t.downloader,''), COALESCE(t.download_hash,''), t.status, COALESCE(t.errmsg,''), COALESCE(t.date,''),
		t.files, COALESCE(t.episode_group,''), s.cloud_uploaded, COALESCE(s.cloud_path,''), COALESCE(s.strm_path,''),
		COALESCE(s.file_size, 0)
		FROM transferhistory t
		LEFT JOIN strm_record s ON s.transfer_id = t.id
		WHERE ` + whereSQL + `
		ORDER BY t.date DESC, t.id DESC LIMIT ? OFFSET ?`
	queryArgs := append(append([]any{}, args...), count, (page-1)*count)
	rows, err := d.Query(ctx, q, queryArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	out := make([]TransferHistoryView, 0)
	for rows.Next() {
		var r TransferHistoryView
		var statusBool, uploadedBool sql.NullBool
		var srcItemRaw, destItemRaw, filesRaw sql.NullString
		var strmFileSize int64
		if err := rows.Scan(
			&r.ID, &r.Src, &r.SrcStorage, &srcItemRaw,
			&r.Dest, &r.DestStorage, &destItemRaw,
			&r.Mode, &r.Type, &r.Category, &r.Title, &r.Year,
			&r.TMDBID, &r.IMDBID, &r.Seasons, &r.Episodes, &r.Image,
			&r.Downloader, &r.DownloadHash, &statusBool, &r.ErrMsg, &r.Date,
			&filesRaw, &r.EpisodeGroup, &uploadedBool, &r.CloudPath, &r.StrmPath,
			&strmFileSize,
		); err != nil {
			return nil, 0, err
		}
		r.Status = statusBool.Valid && statusBool.Bool
		r.CloudUploaded = (uploadedBool.Valid && uploadedBool.Bool) || strings.EqualFold(r.DestStorage, "u115")
		r.SrcFileItem = decodeJSONValue(srcItemRaw)
		r.DestFileItem = decodeJSONValue(destItemRaw)
		r.Files = decodeJSONValue(filesRaw)
		// 清洗早期存量电影记录误写的 E00 占位集号
		if (r.Type == "电影" || strings.EqualFold(r.Type, "movie")) && isZeroEpisodePlaceholder(r.Episodes) {
			r.Episodes = ""
		}
		// 体积多级回填：src_fileitem.size -> dest_fileitem.size -> strm_record.file_size -> 本地文件 os.Stat
		r.Size = extractSizeFromFileItem(r.SrcFileItem)
		if r.Size <= 0 {
			r.Size = extractSizeFromFileItem(r.DestFileItem)
		}
		if r.Size <= 0 && strmFileSize > 0 {
			r.Size = strmFileSize
		}
		if r.Size <= 0 {
			if (r.DestStorage == "" || strings.EqualFold(r.DestStorage, "local")) && strings.TrimSpace(r.Dest) != "" {
				if fi, statErr := os.Stat(r.Dest); statErr == nil && !fi.IsDir() {
					r.Size = fi.Size()
				}
			}
			if r.Size <= 0 && (r.SrcStorage == "" || strings.EqualFold(r.SrcStorage, "local")) && strings.TrimSpace(r.Src) != "" {
				if fi, statErr := os.Stat(r.Src); statErr == nil && !fi.IsDir() {
					r.Size = fi.Size()
				}
			}
		}
		out = append(out, r)
	}
	return out, total, rows.Err()
}

// ClearTransferHistory 清空全部整理历史记录（仅删库记录，不删任何物理或云端文件）。
func (d *DB) ClearTransferHistory(ctx context.Context) (int64, error) {
	res, err := d.Exec(ctx, `DELETE FROM transferhistory`)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// DeleteTransferHistory 删除指定整理历史记录。
func (d *DB) DeleteTransferHistory(ctx context.Context, id int64) error {
	_, err := d.Exec(ctx, `DELETE FROM transferhistory WHERE id = ?`, id)
	return err
}

// TransferHashState 描述单个种子 download_hash 在 transferhistory 中的汇总状态。
type TransferHashState struct {
	Handled   bool
	Succeeded bool
}

// BatchGetTransferHashStates 一次索引查询批量获取多个 download_hash 的已处理/成功状态，将 JobTransfer 2N 次全表扫描压缩为 1 次索引查找。
func (d *DB) BatchGetTransferHashStates(ctx context.Context, hashes []string) (map[string]TransferHashState, error) {
	out := make(map[string]TransferHashState, len(hashes))
	uniq := make([]string, 0, len(hashes))
	seen := make(map[string]struct{}, len(hashes))
	for _, h := range hashes {
		norm := strings.ToLower(strings.TrimSpace(h))
		if norm == "" {
			continue
		}
		if _, dup := seen[norm]; dup {
			continue
		}
		seen[norm] = struct{}{}
		uniq = append(uniq, norm)
	}
	if len(uniq) == 0 {
		return out, nil
	}
	// 分块每批 500 个 hash，兼容 SQLite 变量上限并稳定命中 download_hash 索引
	const chunkSize = 500
	for start := 0; start < len(uniq); start += chunkSize {
		end := start + chunkSize
		if end > len(uniq) {
			end = len(uniq)
		}
		chunk := uniq[start:end]
		placeholders := make([]string, len(chunk))
		args := make([]any, len(chunk))
		for i, h := range chunk {
			placeholders[i] = "?"
			args[i] = h
		}
		q := `SELECT download_hash, status, COALESCE(errmsg, '') FROM transferhistory WHERE download_hash IN (` + strings.Join(placeholders, ",") + `)`
		rows, err := d.Query(ctx, q, args...)
		if err != nil {
			return out, err
		}
		for rows.Next() {
			var dh, errMsg string
			var status bool
			if err := rows.Scan(&dh, &status, &errMsg); err != nil {
				_ = rows.Close()
				return out, err
			}
			key := strings.ToLower(strings.TrimSpace(dh))
			st := out[key]
			if status {
				st.Succeeded = true
				st.Handled = true
			} else {
				lowErr := strings.ToLower(errMsg)
				if !strings.Contains(lowErr, "context canceled") && !strings.Contains(lowErr, "context deadline exceeded") {
					st.Handled = true
				}
			}
			out[key] = st
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return out, err
		}
		_ = rows.Close()
	}
	return out, nil
}

// HasSuccessfulTransferByHash 检查指定种子 download_hash 是否已存在成功整理记录（直接命中 download_hash 索引，移除 LOWER() 全表扫）。
func (d *DB) HasSuccessfulTransferByHash(ctx context.Context, downloadHash string) (bool, error) {
	norm := strings.ToLower(strings.TrimSpace(downloadHash))
	if norm == "" {
		return false, nil
	}
	var exists int
	err := d.QueryRow(ctx, `SELECT 1 FROM transferhistory WHERE download_hash = ? AND status = ? LIMIT 1`, norm, true).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// HasHandledTransferByHash 检查指定种子 download_hash 是否已产生过整理记录（成功或非取消类失败，直接命中 download_hash 索引）。
func (d *DB) HasHandledTransferByHash(ctx context.Context, downloadHash string) (bool, error) {
	norm := strings.ToLower(strings.TrimSpace(downloadHash))
	if norm == "" {
		return false, nil
	}
	var exists int
	err := d.QueryRow(ctx, `SELECT 1 FROM transferhistory
		WHERE download_hash = ?
		  AND (status = ? OR (LOWER(COALESCE(errmsg, '')) NOT LIKE '%context canceled%' AND LOWER(COALESCE(errmsg, '')) NOT LIKE '%context deadline exceeded%'))
		LIMIT 1`, norm, true).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// ==================== DownloadHistory ====================

// DownloadHistoryRow 对应 downloadhistory 表。
type DownloadHistoryRow struct {
	ID                 int64  `json:"id"`
	Path               string `json:"path"`
	Type               string `json:"type"`
	Title              string `json:"title"`
	Year               string `json:"year,omitempty"`
	TMDBID             int    `json:"tmdbid,omitempty"`
	Seasons            string `json:"seasons,omitempty"`
	Episodes           string `json:"episodes,omitempty"`
	Image              string `json:"image,omitempty"`
	Poster             string `json:"poster,omitempty"`
	Downloader         string `json:"downloader,omitempty"`
	DownloadHash       string `json:"download_hash,omitempty"`
	TorrentName        string `json:"torrent_name,omitempty"`
	TorrentDescription string `json:"torrent_description,omitempty"`
	TorrentSite        string `json:"torrent_site,omitempty"`
	Username           string `json:"username,omitempty"`
	Channel            string `json:"channel,omitempty"`
	Date               string `json:"date,omitempty"`
	SubscribeID        *int64 `json:"subscribe_id,omitempty"`
}

// ListDownloadHistory 分页查询下载历史。
func (d *DB) ListDownloadHistory(ctx context.Context, page, count int) ([]DownloadHistoryRow, error) {
	if page < 1 {
		page = 1
	}
	if count <= 0 || count > 500 {
		count = 30
	}
	rows, err := d.Query(ctx,
		`SELECT id, COALESCE(path,''), COALESCE(type,''), COALESCE(title,''), COALESCE(year,''), COALESCE(tmdbid,0),
		 COALESCE(seasons,''), COALESCE(episodes,''), COALESCE(image,''), COALESCE(poster,''),
		 COALESCE(downloader,''), COALESCE(download_hash,''),
		 COALESCE(torrent_name,''), COALESCE(torrent_description,''), COALESCE(torrent_site,''),
		 COALESCE(username,''), COALESCE(channel,''), COALESCE(date,''), subscribe_id
		 FROM downloadhistory ORDER BY date DESC, id DESC LIMIT ? OFFSET ?`,
		count, (page-1)*count,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]DownloadHistoryRow, 0)
	for rows.Next() {
		var r DownloadHistoryRow
		var subID sql.NullInt64
		if err := rows.Scan(
			&r.ID, &r.Path, &r.Type, &r.Title, &r.Year, &r.TMDBID,
			&r.Seasons, &r.Episodes, &r.Image, &r.Poster,
			&r.Downloader, &r.DownloadHash,
			&r.TorrentName, &r.TorrentDescription, &r.TorrentSite,
			&r.Username, &r.Channel, &r.Date, &subID,
		); err != nil {
			return nil, err
		}
		if subID.Valid {
			v := subID.Int64
			r.SubscribeID = &v
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetDownloadHistoryByHashes 批量按 download_hash（忽略大小写）查询最新一条下载历史，用于下载队列任务媒体信息回填。
func (d *DB) GetDownloadHistoryByHashes(ctx context.Context, hashes []string) (map[string]DownloadHistoryRow, error) {
	result := make(map[string]DownloadHistoryRow)
	uniq := make([]string, 0, len(hashes))
	seen := make(map[string]bool, len(hashes))
	for _, h := range hashes {
		lh := strings.ToLower(strings.TrimSpace(h))
		if lh == "" || seen[lh] {
			continue
		}
		seen[lh] = true
		uniq = append(uniq, lh)
	}
	if len(uniq) == 0 {
		return result, nil
	}
	placeholders := make([]string, len(uniq))
	args := make([]any, len(uniq))
	for i, h := range uniq {
		placeholders[i] = "?"
		args[i] = h
	}
	q := `SELECT id, COALESCE(path,''), COALESCE(type,''), COALESCE(title,''), COALESCE(year,''), COALESCE(tmdbid,0),
		 COALESCE(seasons,''), COALESCE(episodes,''), COALESCE(image,''), COALESCE(poster,''),
		 COALESCE(downloader,''), COALESCE(download_hash,''),
		 COALESCE(torrent_name,''), COALESCE(torrent_description,''), COALESCE(torrent_site,''),
		 COALESCE(username,''), COALESCE(channel,''), COALESCE(date,''), subscribe_id
		 FROM downloadhistory WHERE download_hash IN (` + strings.Join(placeholders, ",") + `) ORDER BY id DESC`
	rows, err := d.Query(ctx, q, args...)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	for rows.Next() {
		var r DownloadHistoryRow
		var subID sql.NullInt64
		if err := rows.Scan(
			&r.ID, &r.Path, &r.Type, &r.Title, &r.Year, &r.TMDBID,
			&r.Seasons, &r.Episodes, &r.Image, &r.Poster,
			&r.Downloader, &r.DownloadHash,
			&r.TorrentName, &r.TorrentDescription, &r.TorrentSite,
			&r.Username, &r.Channel, &r.Date, &subID,
		); err != nil {
			return result, err
		}
		if subID.Valid {
			v := subID.Int64
			r.SubscribeID = &v
		}
		key := strings.ToLower(strings.TrimSpace(r.DownloadHash))
		if key != "" {
			if _, exists := result[key]; !exists {
				result[key] = r
			}
		}
	}
	return result, rows.Err()
}

// UpdateDownloadHistoryImages 补填下载历史记录的背景图与竖版海报 URL。
func (d *DB) UpdateDownloadHistoryImages(ctx context.Context, id int64, image, poster string) error {
	if id <= 0 {
		return nil
	}
	_, err := d.Exec(ctx, `UPDATE downloadhistory SET image = ?, poster = ? WHERE id = ?`, image, poster, id)
	return err
}

// UpdateDownloadHistorySeasonEpisodes 补填或更新下载历史记录的季号与集数范围。
func (d *DB) UpdateDownloadHistorySeasonEpisodes(ctx context.Context, id int64, seasons, episodes string) error {
	if id <= 0 {
		return nil
	}
	_, err := d.Exec(ctx, `UPDATE downloadhistory SET seasons = ?, episodes = ? WHERE id = ?`, seasons, episodes, id)
	return err
}

// InsertDownloadHistory 写入一条下载历史记录（严格对齐存量 downloadhistory 表列）。
func (d *DB) InsertDownloadHistory(ctx context.Context, r *DownloadHistoryRow) (int64, error) {
	if r == nil {
		return 0, errors.New("下载历史记录为空")
	}
	if strings.TrimSpace(r.Path) == "" {
		r.Path = "/"
	}
	if strings.TrimSpace(r.Type) == "" {
		r.Type = "未知"
	}
	if strings.TrimSpace(r.Title) == "" {
		r.Title = strings.TrimSpace(r.TorrentName)
	}
	if strings.TrimSpace(r.Date) == "" {
		r.Date = time.Now().Format("2006-01-02 15:04:05")
	}
	r.DownloadHash = strings.ToLower(strings.TrimSpace(r.DownloadHash))
	const cols = `path, type, title, year, tmdbid, seasons, episodes, image, poster, downloader, download_hash,
		torrent_name, torrent_description, torrent_site, username, channel, date, subscribe_id`
	args := []any{
		r.Path, r.Type, r.Title, r.Year, r.TMDBID, r.Seasons, r.Episodes, r.Image, r.Poster, r.Downloader, r.DownloadHash,
		r.TorrentName, r.TorrentDescription, r.TorrentSite, r.Username, r.Channel, r.Date, r.SubscribeID,
	}
	if d.Dialect == DialectPostgres {
		if err := d.QueryRowWrite(ctx,
			`INSERT INTO downloadhistory (`+cols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) RETURNING id`,
			args...,
		).Scan(&r.ID); err != nil {
			return 0, err
		}
		return r.ID, nil
	}
	res, err := d.Exec(ctx,
		`INSERT INTO downloadhistory (`+cols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		args...,
	)
	if err != nil {
		return 0, err
	}
	r.ID, _ = res.LastInsertId()
	return r.ID, nil
}

// DeleteDownloadHistory 删除单条下载历史记录。
func (d *DB) DeleteDownloadHistory(ctx context.Context, id int64) error {
	_, err := d.Exec(ctx, `DELETE FROM downloadhistory WHERE id = ?`, id)
	return err
}

// ==================== Workflow (100% 保留 @vue-flow / React Flow JSON 与 execution_state) ====================

// WorkflowRow 对应存量 workflow 表。
type WorkflowRow struct {
	ID              int64          `json:"id"`
	Name            string         `json:"name"`
	Description     string         `json:"description,omitempty"`
	Timer           string         `json:"timer,omitempty"`
	TriggerType     string         `json:"trigger_type"`
	EventType       string         `json:"event_type,omitempty"`
	EventConditions map[string]any `json:"event_conditions,omitempty"`
	State           string         `json:"state"`
	CurrentAction   string         `json:"current_action,omitempty"`
	Result          string         `json:"result,omitempty"`
	RunCount        int            `json:"run_count"`
	Actions         []any          `json:"actions"`
	Flows           []any          `json:"flows"`
	Context         map[string]any `json:"context"`
	ExecutionConfig map[string]any `json:"execution_config"`
	ExecutionState  map[string]any `json:"execution_state"`
	AddTime         string         `json:"add_time,omitempty"`
	LastTime        string         `json:"last_time,omitempty"`
}

func scanWorkflowRow(row interface{ Scan(...any) error }) (*WorkflowRow, error) {
	var w WorkflowRow
	var desc, timer, evType, curAct, resStr, addTime, lastTime sql.NullString
	var evCondRaw, actionsRaw, flowsRaw, ctxRaw, cfgRaw, stateRaw sql.NullString
	if err := row.Scan(
		&w.ID, &w.Name, &desc, &timer, &w.TriggerType, &evType, &evCondRaw,
		&w.State, &curAct, &resStr, &w.RunCount, &actionsRaw, &flowsRaw,
		&ctxRaw, &cfgRaw, &stateRaw, &addTime, &lastTime,
	); err != nil {
		return nil, err
	}
	w.Description = desc.String
	w.Timer = timer.String
	w.EventType = evType.String
	w.CurrentAction = curAct.String
	w.Result = resStr.String
	w.AddTime = addTime.String
	w.LastTime = lastTime.String
	w.EventConditions = asMap(decodeJSONValue(evCondRaw))
	w.Actions = asSlice(decodeJSONValue(actionsRaw))
	w.Flows = asSlice(decodeJSONValue(flowsRaw))
	w.Context = asMap(decodeJSONValue(ctxRaw))
	w.ExecutionConfig = asMap(decodeJSONValue(cfgRaw))
	w.ExecutionState = asMap(decodeJSONValue(stateRaw))
	return &w, nil
}

const workflowSelectCols = `id, name, description, timer, COALESCE(trigger_type,'timer'), event_type, event_conditions,
	COALESCE(state,'W'), current_action, result, COALESCE(run_count,0), actions, flows, context, execution_config, execution_state, add_time, last_time`

// workflowSummaryCols 列表摘要查询列：严格排除 context 与 execution_state 两个 PostgreSQL TOAST 大字段，消除百兆级 I/O 读放大。
const workflowSummaryCols = `id, name, description, timer, COALESCE(trigger_type,'timer'), event_type, event_conditions,
	COALESCE(state,'W'), current_action, result, COALESCE(run_count,0), actions, flows, execution_config, add_time, last_time`

// ListWorkflowSummaries 查询工作流列表摘要（不读取 context/execution_state 大字段）。
func (d *DB) ListWorkflowSummaries(ctx context.Context) ([]WorkflowRow, error) {
	rows, err := d.Query(ctx, `SELECT `+workflowSummaryCols+` FROM workflow ORDER BY id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]WorkflowRow, 0)
	for rows.Next() {
		var w WorkflowRow
		var desc, timer, evType, curAct, res, addT, lastT sql.NullString
		var evCondRaw, actionsRaw, flowsRaw, cfgRaw sql.NullString
		if err := rows.Scan(
			&w.ID, &w.Name, &desc, &timer, &w.TriggerType, &evType, &evCondRaw,
			&w.State, &curAct, &res, &w.RunCount, &actionsRaw, &flowsRaw, &cfgRaw, &addT, &lastT,
		); err != nil {
			return nil, err
		}
		w.Description = desc.String
		w.Timer = timer.String
		w.EventType = evType.String
		w.CurrentAction = curAct.String
		w.Result = res.String
		w.AddTime = addT.String
		w.LastTime = lastT.String
		w.EventConditions = asMap(decodeJSONValue(evCondRaw))
		w.Actions = asSlice(decodeJSONValue(actionsRaw))
		w.Flows = asSlice(decodeJSONValue(flowsRaw))
		w.ExecutionConfig = asMap(decodeJSONValue(cfgRaw))
		out = append(out, w)
	}
	return out, rows.Err()
}

// WorkflowActionRef 表示工作流引用扫描所需的最小投影（仅 id/name/actions）。
type WorkflowActionRef struct {
	ID      int64
	Name    string
	Actions []any
}

// ListWorkflowActionRefs 仅查询工作流动作定义，供插件引用反查使用，避免触发 TOAST 全行拉取。
func (d *DB) ListWorkflowActionRefs(ctx context.Context) ([]WorkflowActionRef, error) {
	rows, err := d.Query(ctx, `SELECT id, name, actions FROM workflow ORDER BY id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]WorkflowActionRef, 0)
	for rows.Next() {
		var r WorkflowActionRef
		var actionsRaw sql.NullString
		if err := rows.Scan(&r.ID, &r.Name, &actionsRaw); err != nil {
			return nil, err
		}
		r.Actions = asSlice(decodeJSONValue(actionsRaw))
		out = append(out, r)
	}
	return out, rows.Err()
}

func (d *DB) ListWorkflows(ctx context.Context) ([]WorkflowRow, error) {
	rows, err := d.Query(ctx, `SELECT `+workflowSelectCols+` FROM workflow ORDER BY id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]WorkflowRow, 0)
	for rows.Next() {
		w, err := scanWorkflowRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *w)
	}
	return out, rows.Err()
}

func (d *DB) GetWorkflowByID(ctx context.Context, id int64) (*WorkflowRow, error) {
	w, err := scanWorkflowRow(d.QueryRow(ctx, `SELECT `+workflowSelectCols+` FROM workflow WHERE id = ? LIMIT 1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return w, err
}

func (d *DB) CreateWorkflow(ctx context.Context, w *WorkflowRow) (*WorkflowRow, error) {
	if w.TriggerType == "" {
		w.TriggerType = "timer"
	}
	if w.State == "" {
		w.State = "W"
	}
	if w.AddTime == "" {
		w.AddTime = time.Now().Format("2006-01-02 15:04:05")
	}
	evCond, _ := encodeJSONValue(w.EventConditions)
	acts, _ := encodeJSONValue(w.Actions)
	flows, _ := encodeJSONValue(w.Flows)
	wctx, _ := encodeJSONValue(w.Context)
	ecfg, _ := encodeJSONValue(w.ExecutionConfig)
	estate, _ := encodeJSONValue(w.ExecutionState)
	if d.Dialect == DialectPostgres {
		err := d.QueryRowWrite(ctx,
			`INSERT INTO workflow (name, description, timer, trigger_type, event_type, event_conditions, state, actions, flows, context, execution_config, execution_state, add_time)
			 VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?) RETURNING id`,
			w.Name, w.Description, w.Timer, w.TriggerType, w.EventType, evCond, w.State, acts, flows, wctx, ecfg, estate, w.AddTime,
		).Scan(&w.ID)
		return w, err
	}
	res, err := d.Exec(ctx,
		`INSERT INTO workflow (name, description, timer, trigger_type, event_type, event_conditions, state, actions, flows, context, execution_config, execution_state, add_time)
		 VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		w.Name, w.Description, w.Timer, w.TriggerType, w.EventType, evCond, w.State, acts, flows, wctx, ecfg, estate, w.AddTime,
	)
	if err != nil {
		return nil, err
	}
	w.ID, _ = res.LastInsertId()
	return w, nil
}

// UpdateWorkflowCanvas 更新工作流画布定义与配置，严格不覆盖 execution_state / run_count / last_time 运行态！
func (d *DB) UpdateWorkflowCanvas(ctx context.Context, w *WorkflowRow) error {
	evCond, _ := encodeJSONValue(w.EventConditions)
	acts, _ := encodeJSONValue(w.Actions)
	flows, _ := encodeJSONValue(w.Flows)
	ecfg, _ := encodeJSONValue(w.ExecutionConfig)
	_, err := d.Exec(ctx,
		`UPDATE workflow SET name=?, description=?, timer=?, trigger_type=?, event_type=?, event_conditions=?, actions=?, flows=?, execution_config=? WHERE id=?`,
		w.Name, w.Description, w.Timer, w.TriggerType, w.EventType, evCond, acts, flows, ecfg, w.ID,
	)
	return err
}

// UpdateWorkflowRuntimeState 更新工作流运行态字段（状态、执行结果、运行计数、execution_state、context）。
func (d *DB) UpdateWorkflowRuntimeState(ctx context.Context, id int64, state, curAction, result string, runCount int, wctx, estate map[string]any) error {
	ctxEnc, _ := encodeJSONValue(wctx)
	stEnc, _ := encodeJSONValue(estate)
	lastTime := time.Now().Format("2006-01-02 15:04:05")
	_, err := d.Exec(ctx,
		`UPDATE workflow SET state=?, current_action=?, result=?, run_count=?, context=?, execution_state=?, last_time=? WHERE id=?`,
		state, curAction, result, runCount, ctxEnc, stEnc, lastTime, id,
	)
	return err
}

func (d *DB) UpdateWorkflowStateOnly(ctx context.Context, id int64, state string) error {
	_, err := d.Exec(ctx, `UPDATE workflow SET state = ? WHERE id = ?`, state, id)
	return err
}

// UpdateWorkflowProgress 仅更新工作流运行状态与当前节点名称，避免运行中反复改写巨型 execution_state。
// UpdateWorkflowProgress 更新工作流当前执行节点进度；若 state 为空则仅更新未建索引的 current_action 以保留 PostgreSQL HOT Update。
func (d *DB) UpdateWorkflowProgress(ctx context.Context, id int64, state, curAction string) error {
	if strings.TrimSpace(state) == "" {
		_, err := d.Exec(ctx, `UPDATE workflow SET current_action = ? WHERE id = ?`, curAction, id)
		return err
	}
	_, err := d.Exec(ctx, `UPDATE workflow SET state = ?, current_action = ? WHERE id = ?`, state, curAction, id)
	return err
}

func (d *DB) DeleteWorkflow(ctx context.Context, id int64) error {
	_, err := d.Exec(ctx, `DELETE FROM workflow WHERE id = ?`, id)
	return err
}

// ==================== Message ====================

type MessageRow struct {
	ID      int64  `json:"id"`
	Channel string `json:"channel,omitempty"`
	Source  string `json:"source,omitempty"`
	MType   string `json:"mtype,omitempty"`
	Title   string `json:"title,omitempty"`
	Text    string `json:"text,omitempty"`
	Image   string `json:"image,omitempty"`
	Link    string `json:"link,omitempty"`
	UserID  string `json:"userid,omitempty"`
	RegTime string `json:"reg_time,omitempty"`
	Action  int    `json:"action"`
	Note    any    `json:"note,omitempty"`
}

func (d *DB) ListMessages(ctx context.Context, page, count int) ([]MessageRow, error) {
	if page < 1 {
		page = 1
	}
	if count <= 0 || count > 200 {
		count = 30
	}
	rows, err := d.Query(ctx,
		`SELECT id, COALESCE(channel,''), COALESCE(source,''), COALESCE(mtype,''), COALESCE(title,''),
		 COALESCE(text,''), COALESCE(image,''), COALESCE(link,''), COALESCE(userid,''), COALESCE(reg_time,''),
		 COALESCE(action,1), note FROM message ORDER BY reg_time DESC, id DESC LIMIT ? OFFSET ?`,
		count, (page-1)*count,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]MessageRow, 0)
	for rows.Next() {
		var r MessageRow
		var noteRaw sql.NullString
		if err := rows.Scan(&r.ID, &r.Channel, &r.Source, &r.MType, &r.Title, &r.Text, &r.Image, &r.Link, &r.UserID, &r.RegTime, &r.Action, &noteRaw); err != nil {
			return nil, err
		}
		r.Note = decodeJSONValue(noteRaw)
		out = append(out, r)
	}
	return out, rows.Err()
}

func (d *DB) InsertMessage(ctx context.Context, m *MessageRow) error {
	if m.RegTime == "" {
		m.RegTime = time.Now().Format("2006-01-02 15:04:05")
	}
	noteEnc, _ := encodeJSONValue(m.Note)
	_, err := d.Exec(ctx,
		`INSERT INTO message (channel, source, mtype, title, text, image, link, userid, reg_time, action, note)
		 VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
		m.Channel, m.Source, m.MType, m.Title, m.Text, m.Image, m.Link, m.UserID, m.RegTime, m.Action, noteEnc,
	)
	return err
}

// ==================== 5 扩展表补充查询 (Strm / CloudFileCache / OfflineTask / EmbyDeleteConfirm) ====================

// ListStrmRecords 按关键词与分页列出 strm_record。
func (d *DB) ListStrmRecords(ctx context.Context, keyword string, limit, offset int) ([]domain.StrmRecord, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}
	q := `SELECT ` + strmRecordCols + ` FROM strm_record`
	args := []any{}
	if strings.TrimSpace(keyword) != "" {
		like := "%" + strings.TrimSpace(keyword) + "%"
		q += ` WHERE strm_path LIKE ? OR media_rel_path LIKE ? OR cloud_path LIKE ? OR pick_code LIKE ?`
		args = append(args, like, like, like, like)
	}
	q += ` ORDER BY updated_at DESC, id DESC LIMIT ? OFFSET ?`
	args = append(args, limit, offset)
	rows, err := d.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]domain.StrmRecord, 0)
	for rows.Next() {
		r, err := scanStrmRecord(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

// ListStrmRecordsAfterID 按主键升序游标分批读取 strm_record（适合全库格式迁移，零偏移漂移）。
func (d *DB) ListStrmRecordsAfterID(ctx context.Context, afterID int64, limit int) ([]domain.StrmRecord, error) {
	if limit <= 0 || limit > 2000 {
		limit = 1000
	}
	q := `SELECT ` + strmRecordCols + ` FROM strm_record WHERE id > ? ORDER BY id ASC LIMIT ?`
	rows, err := d.Query(ctx, q, afterID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]domain.StrmRecord, 0, limit)
	for rows.Next() {
		r, err := scanStrmRecord(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

// StrmPartitionStat 描述单个 STRM 媒体库分区的真实巡检汇总。
type StrmPartitionStat struct {
	Name     string `json:"name"`
	Total    int    `json:"total"`
	Dead     int    `json:"dead"`
	Orphaned int    `json:"orphaned"`
}

// SummarizeStrmPartitions 真实读取 strm_record 表并按媒体库分区汇总数量、失效数与孤儿数。
func (d *DB) SummarizeStrmPartitions(ctx context.Context, partitions []string) ([]StrmPartitionStat, error) {
	stats := make([]StrmPartitionStat, 0, len(partitions)+1)
	byName := make(map[string]int, len(partitions)+1)
	for _, p := range partitions {
		byName[p] = len(stats)
		stats = append(stats, StrmPartitionStat{Name: p})
	}
	otherIdx := -1
	if idx, ok := byName["其他"]; ok {
		otherIdx = idx
	}

	rows, err := d.Query(ctx,
		`SELECT COALESCE(strm_path,''), COALESCE(media_rel_path,''), COALESCE(cloud_path,''),
		        COALESCE(play_fail_count,0), cloud_uploaded, transfer_id
		 FROM strm_record`)
	if err != nil {
		return stats, err
	}
	defer rows.Close()

	for rows.Next() {
		var strmPath, relPath, cloudPath string
		var failCnt int64
		var uploaded sql.NullBool
		var transferID sql.NullInt64
		if err := rows.Scan(&strmPath, &relPath, &cloudPath, &failCnt, &uploaded, &transferID); err != nil {
			return stats, err
		}
		matchIdx := -1
		for _, p := range partitions {
			lp := strings.Trim(p, "/")
			if lp == "" {
				continue
			}
			if strings.HasPrefix(strings.TrimLeft(relPath, "/"), lp+"/") ||
				strings.Contains(strmPath, "/"+lp+"/") ||
				strings.Contains(cloudPath, "/"+lp+"/") {
				matchIdx = byName[p]
				break
			}
		}
		if matchIdx < 0 {
			if otherIdx < 0 {
				otherIdx = len(stats)
				stats = append(stats, StrmPartitionStat{Name: "其他"})
			}
			matchIdx = otherIdx
		}
		stats[matchIdx].Total++
		isDead := failCnt > 0
		if !isDead && strings.TrimSpace(strmPath) != "" {
			if _, statErr := os.Stat(strmPath); statErr != nil && os.IsNotExist(statErr) {
				isDead = true
			}
		}
		if isDead {
			stats[matchIdx].Dead++
		}
		if !(uploaded.Valid && uploaded.Bool) && !transferID.Valid {
			stats[matchIdx].Orphaned++
		}
	}
	return stats, rows.Err()
}

// UpsertCloudFileCache 写入或更新 115 本地目录树节点。
func (d *DB) UpsertCloudFileCache(ctx context.Context, rec CloudFileCacheRecord) error {
	now := time.Now().UTC()
	_, err := d.Exec(ctx,
		`INSERT INTO cloud_file_cache (storage_slug, remote_file_id, parent_cid, pick_code, cloud_path, sha1, file_size, is_dir, updated_at)
		 VALUES (?,?,?,?,?,?,?,?,?)
		 ON CONFLICT(storage_slug, remote_file_id) DO UPDATE SET
		 parent_cid=excluded.parent_cid, pick_code=excluded.pick_code, cloud_path=excluded.cloud_path,
		 sha1=excluded.sha1, file_size=excluded.file_size, is_dir=excluded.is_dir, updated_at=excluded.updated_at`,
		rec.StorageSlug, rec.RemoteFileID, rec.ParentCID, rec.PickCode, rec.CloudPath, rec.SHA1, rec.FileSize, rec.IsDir, now,
	)
	return err
}

func (d *DB) DeleteCloudFileCache(ctx context.Context, storageSlug, remoteFileID string) error {
	_, err := d.Exec(ctx, `DELETE FROM cloud_file_cache WHERE storage_slug = ? AND remote_file_id = ?`, storageSlug, remoteFileID)
	return err
}

const cloudFileCacheCols = `id, storage_slug, remote_file_id, parent_cid, pick_code, cloud_path, sha1, file_size, is_dir, updated_at`

func scanCloudFileCache(row interface{ Scan(...any) error }) (*CloudFileCacheRecord, error) {
	var r CloudFileCacheRecord
	var storageSlug, remoteFileID, parentCID, pickCode, cloudPath, sha1 sql.NullString
	var fileSize sql.NullInt64
	var isDir sql.NullBool
	var updatedAt sql.NullTime
	if err := row.Scan(&r.ID, &storageSlug, &remoteFileID, &parentCID, &pickCode, &cloudPath, &sha1, &fileSize, &isDir, &updatedAt); err != nil {
		return nil, err
	}
	r.StorageSlug = storageSlug.String
	r.RemoteFileID = remoteFileID.String
	r.ParentCID = parentCID.String
	r.PickCode = pickCode.String
	r.CloudPath = cloudPath.String
	r.SHA1 = sha1.String
	if fileSize.Valid {
		r.FileSize = fileSize.Int64
	}
	if isDir.Valid {
		r.IsDir = isDir.Bool
	}
	if updatedAt.Valid {
		r.UpdatedAt = updatedAt.Time
	}
	return &r, nil
}

func (d *DB) GetCloudFileCacheByID(ctx context.Context, storageSlug, remoteFileID string) (*CloudFileCacheRecord, error) {
	r, err := scanCloudFileCache(d.QueryRow(ctx,
		`SELECT `+cloudFileCacheCols+` FROM cloud_file_cache WHERE storage_slug = ? AND remote_file_id = ? LIMIT 1`,
		storageSlug, remoteFileID,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return r, err
}

func (d *DB) GetCloudFileCacheByPath(ctx context.Context, storageSlug, cloudPath string) (*CloudFileCacheRecord, error) {
	r, err := scanCloudFileCache(d.QueryRow(ctx,
		`SELECT `+cloudFileCacheCols+` FROM cloud_file_cache WHERE storage_slug = ? AND cloud_path = ? LIMIT 1`,
		storageSlug, cloudPath,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return r, err
}

func (d *DB) ListCloudFileCacheChildren(ctx context.Context, storageSlug, parentCID string) ([]CloudFileCacheRecord, error) {
	rows, err := d.Query(ctx,
		`SELECT `+cloudFileCacheCols+` FROM cloud_file_cache WHERE storage_slug = ? AND parent_cid = ? ORDER BY is_dir DESC, cloud_path ASC`,
		storageSlug, parentCID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]CloudFileCacheRecord, 0)
	for rows.Next() {
		r, err := scanCloudFileCache(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

// UpsertOfflineTaskTrack 写入或更新 115 离线防重追踪记录。
func (d *DB) UpsertOfflineTaskTrack(ctx context.Context, rec OfflineTaskTrackRecord) error {
	now := time.Now().UTC()
	_, err := d.Exec(ctx,
		`INSERT INTO offline_task_track (storage_slug, info_hash, name, wp_path_id, target_cid, status, percent, transfer_state, retries, last_error, updated_at)
		 VALUES (?,?,?,?,?,?,?,?,?,?,?)
		 ON CONFLICT(storage_slug, info_hash) DO UPDATE SET
		 name=excluded.name, wp_path_id=excluded.wp_path_id, target_cid=excluded.target_cid, status=excluded.status,
		 percent=excluded.percent, transfer_state=excluded.transfer_state, retries=excluded.retries, last_error=excluded.last_error, updated_at=excluded.updated_at`,
		rec.StorageSlug, strings.ToLower(rec.InfoHash), rec.Name, rec.WPPathID, rec.TargetCID, rec.Status,
		rec.Percent, rec.TransferState, rec.Retries, rec.LastError, now,
	)
	return err
}

const offlineTaskTrackCols = `id, storage_slug, info_hash, name, wp_path_id, target_cid, status, percent, transfer_state, retries, last_error, updated_at`

func scanOfflineTaskTrack(row interface{ Scan(...any) error }) (*OfflineTaskTrackRecord, error) {
	var r OfflineTaskTrackRecord
	var storageSlug, infoHash, name, wpPathID, targetCID, status, transferState, lastError sql.NullString
	var percent sql.NullFloat64
	var retries sql.NullInt64
	var updatedAt sql.NullTime
	if err := row.Scan(&r.ID, &storageSlug, &infoHash, &name, &wpPathID, &targetCID, &status, &percent, &transferState, &retries, &lastError, &updatedAt); err != nil {
		return nil, err
	}
	r.StorageSlug = storageSlug.String
	r.InfoHash = infoHash.String
	r.Name = name.String
	r.WPPathID = wpPathID.String
	r.TargetCID = targetCID.String
	r.Status = status.String
	if percent.Valid {
		r.Percent = percent.Float64
	}
	r.TransferState = transferState.String
	if retries.Valid {
		r.Retries = int(retries.Int64)
	}
	r.LastError = lastError.String
	if updatedAt.Valid {
		r.UpdatedAt = updatedAt.Time
	}
	return &r, nil
}

func (d *DB) GetOfflineTaskTrack(ctx context.Context, storageSlug, infoHash string) (*OfflineTaskTrackRecord, error) {
	r, err := scanOfflineTaskTrack(d.QueryRow(ctx,
		`SELECT `+offlineTaskTrackCols+` FROM offline_task_track WHERE storage_slug = ? AND info_hash = ? LIMIT 1`,
		storageSlug, strings.ToLower(infoHash),
	))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return r, err
}

func (d *DB) ListOfflineTaskTracks(ctx context.Context, storageSlug string) ([]OfflineTaskTrackRecord, error) {
	q := `SELECT ` + offlineTaskTrackCols + ` FROM offline_task_track`
	args := []any{}
	if storageSlug != "" {
		q += ` WHERE storage_slug = ?`
		args = append(args, storageSlug)
	}
	q += ` ORDER BY updated_at DESC, id DESC LIMIT 200`
	rows, err := d.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]OfflineTaskTrackRecord, 0)
	for rows.Next() {
		r, err := scanOfflineTaskTrack(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

// CreateEmbyDeleteConfirm 写入一条 Emby 删片二次确认记录。
func (d *DB) CreateEmbyDeleteConfirm(ctx context.Context, rec *EmbyDeleteConfirmRecord) (int64, error) {
	if rec.Status == "" {
		rec.Status = "pending"
	}
	now := time.Now().UTC()
	rec.CreatedAt = now
	if d.Dialect == DialectPostgres {
		err := d.QueryRowWrite(ctx,
			`INSERT INTO emby_delete_confirm (server_name, item_id, item_name, item_path, cloud_path, strm_path, event_raw, status, tg_msg_id, created_at)
			 VALUES (?,?,?,?,?,?,?,?,?,?) RETURNING id`,
			rec.ServerName, rec.ItemID, rec.ItemName, rec.ItemPath, rec.CloudPath, rec.StrmPath, rec.EventRaw, rec.Status, rec.TGMsgID, now,
		).Scan(&rec.ID)
		return rec.ID, err
	}
	res, err := d.Exec(ctx,
		`INSERT INTO emby_delete_confirm (server_name, item_id, item_name, item_path, cloud_path, strm_path, event_raw, status, tg_msg_id, created_at)
		 VALUES (?,?,?,?,?,?,?,?,?,?)`,
		rec.ServerName, rec.ItemID, rec.ItemName, rec.ItemPath, rec.CloudPath, rec.StrmPath, rec.EventRaw, rec.Status, rec.TGMsgID, now,
	)
	if err != nil {
		return 0, err
	}
	rec.ID, _ = res.LastInsertId()
	return rec.ID, nil
}

const embyDeleteConfirmCols = `id, server_name, item_id, item_name, item_path, cloud_path, strm_path, event_raw, status, tg_msg_id, created_at`

func scanEmbyDeleteConfirm(row interface{ Scan(...any) error }) (*EmbyDeleteConfirmRecord, error) {
	var r EmbyDeleteConfirmRecord
	var serverName, itemID, itemName, itemPath, cloudPath, strmPath, eventRaw, status, tgMsgID sql.NullString
	var createdAt sql.NullTime
	if err := row.Scan(&r.ID, &serverName, &itemID, &itemName, &itemPath, &cloudPath, &strmPath, &eventRaw, &status, &tgMsgID, &createdAt); err != nil {
		return nil, err
	}
	r.ServerName = serverName.String
	r.ItemID = itemID.String
	r.ItemName = itemName.String
	r.ItemPath = itemPath.String
	r.CloudPath = cloudPath.String
	r.StrmPath = strmPath.String
	r.EventRaw = eventRaw.String
	r.Status = status.String
	r.TGMsgID = tgMsgID.String
	if createdAt.Valid {
		r.CreatedAt = createdAt.Time
	}
	return &r, nil
}

func (d *DB) GetEmbyDeleteConfirmByID(ctx context.Context, id int64) (*EmbyDeleteConfirmRecord, error) {
	r, err := scanEmbyDeleteConfirm(d.QueryRow(ctx,
		`SELECT `+embyDeleteConfirmCols+` FROM emby_delete_confirm WHERE id = ? LIMIT 1`, id,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return r, err
}

func (d *DB) ListEmbyDeleteConfirms(ctx context.Context, status string) ([]EmbyDeleteConfirmRecord, error) {
	q := `SELECT ` + embyDeleteConfirmCols + ` FROM emby_delete_confirm`
	args := []any{}
	if status != "" && status != "all" {
		q += ` WHERE status = ?`
		args = append(args, status)
	}
	q += ` ORDER BY created_at DESC, id DESC LIMIT 200`
	rows, err := d.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]EmbyDeleteConfirmRecord, 0)
	for rows.Next() {
		r, err := scanEmbyDeleteConfirm(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

func (d *DB) UpdateEmbyDeleteConfirmStatus(ctx context.Context, id int64, status, tgMsgID string) error {
	if tgMsgID != "" {
		_, err := d.Exec(ctx, `UPDATE emby_delete_confirm SET status = ?, tg_msg_id = ? WHERE id = ?`, status, tgMsgID, id)
		return err
	}
	_, err := d.Exec(ctx, `UPDATE emby_delete_confirm SET status = ? WHERE id = ?`, status, id)
	return err
}

// ==================== Subscribe 补充查询 ====================

func (d *DB) DeleteSubscribeByID(ctx context.Context, id int64) error {
	_, err := d.Exec(ctx, `DELETE FROM subscribe WHERE id = ?`, id)
	return err
}

func (d *DB) UpdateSubscribeState(ctx context.Context, id int64, state string) error {
	_, err := d.Exec(ctx, `UPDATE subscribe SET state = ?, last_update = ? WHERE id = ?`, state, time.Now().Format("2006-01-02 15:04:05"), id)
	return err
}

// ListSubscribeHistory 按媒体类型分页查询订阅历史。
func (d *DB) ListSubscribeHistory(ctx context.Context, mtype string, page, count int) ([]map[string]any, error) {
	if page < 1 {
		page = 1
	}
	if count <= 0 {
		count = 100
	}
	if count > 500 {
		count = 500
	}
	normType := string(domain.NormalizeMediaType(mtype))
	q := `SELECT id, name, COALESCE(year,''), COALESCE(type,''), COALESCE(tmdbid,0), COALESCE(season,0),
		COALESCE(poster,''), COALESCE(date,''), COALESCE(username,''), COALESCE(episode_group,''), COALESCE(total_episode,0)
		FROM subscribehistory`
	args := []any{}
	if normType != "" && normType != string(domain.MediaTypeUnknown) {
		q += ` WHERE type = ?`
		args = append(args, normType)
	}
	q += ` ORDER BY date DESC, id DESC LIMIT ? OFFSET ?`
	args = append(args, count, (page-1)*count)
	rows, err := d.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]map[string]any, 0)
	for rows.Next() {
		var id int64
		var tmdbid, season, totalEp int
		var name, year, tp, poster, dt, uname, eg string
		if err := rows.Scan(&id, &name, &year, &tp, &tmdbid, &season, &poster, &dt, &uname, &eg, &totalEp); err != nil {
			return nil, err
		}
		out = append(out, map[string]any{
			"id": id, "name": name, "year": year, "type": tp, "tmdbid": tmdbid,
			"season": season, "poster": poster, "date": dt, "username": uname,
			"episode_group": eg, "total_episode": totalEp,
		})
	}
	return out, rows.Err()
}

func (d *DB) DeleteSubscribeHistory(ctx context.Context, id int64) error {
	_, err := d.Exec(ctx, `DELETE FROM subscribehistory WHERE id = ?`, id)
	return err
}

// UpdateUserNameCascade 供 EmbyUserManager 改名级联迁移使用（事务内原子迁移 user/subscribe/subscribehistory/userconfig）。
func (d *DB) UpdateUserNameCascade(ctx context.Context, oldName, newName string) error {
	if strings.TrimSpace(oldName) == "" || strings.TrimSpace(newName) == "" || oldName == newName {
		return errors.New("用户名变更参数无效")
	}
	return d.WithTx(ctx, func(tx *Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE "user" SET name = ? WHERE name = ?`, newName, oldName); err != nil {
			return err
		}
		_, _ = tx.Exec(ctx, `UPDATE subscribe SET username = ? WHERE username = ?`, newName, oldName)
		_, _ = tx.Exec(ctx, `UPDATE subscribehistory SET username = ? WHERE username = ?`, newName, oldName)
		_, _ = tx.Exec(ctx, `UPDATE userconfig SET username = ? WHERE username = ?`, newName, oldName)
		return nil
	})
}

// ListAllUsers 列出全部用户（供插件宿主 EmbyUserManager 同步本地账号状态）。
func (d *DB) ListAllUsers(ctx context.Context) ([]User, error) {
	rows, err := d.Query(ctx, `SELECT `+userSelectCols+` FROM "user" ORDER BY id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]User, 0)
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *u)
	}
	return out, rows.Err()
}

// SetUserActive 更新指定用户的启用状态。
func (d *DB) SetUserActive(ctx context.Context, username string, active bool) error {
	_, err := d.Exec(ctx, `UPDATE "user" SET is_active = ? WHERE name = ?`, active, username)
	return err
}

// DeleteUserByName 删除指定非超管用户。
func (d *DB) DeleteUserByName(ctx context.Context, username string) error {
	_, err := d.Exec(ctx, `DELETE FROM "user" WHERE name = ? AND is_superuser = ?`, username, false)
	return err
}

func asMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return map[string]any{}
}

func asSlice(v any) []any {
	if s, ok := v.([]any); ok {
		return s
	}
	return []any{}
}

// Unused json guard
var _ = fmt.Sprint
var _ = json.Marshal
