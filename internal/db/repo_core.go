package db

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

func generateUUIDHex() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func decodeJSONValue(raw sql.NullString) any {
	if !raw.Valid || strings.TrimSpace(raw.String) == "" {
		return nil
	}
	var v any
	if err := json.Unmarshal([]byte(raw.String), &v); err != nil {
		// 兼容历史纯字符串未加引号的情况
		return raw.String
	}
	return v
}

func encodeJSONValue(v any) (sql.NullString, error) {
	if v == nil {
		return sql.NullString{Valid: false}, nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return sql.NullString{}, err
	}
	return sql.NullString{String: string(raw), Valid: true}, nil
}

// ==================== SystemConfig (实现 domain.SystemConfigStore) ====================

// GetConfig 读取 systemconfig 中指定键的值。
func (d *DB) GetConfig(ctx context.Context, key string) (any, bool, error) {
	var raw sql.NullString
	err := d.QueryRow(ctx, `SELECT value FROM systemconfig WHERE key = ? ORDER BY id DESC LIMIT 1`, key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return decodeJSONValue(raw), true, nil
}

// SetConfig 写入或更新 systemconfig 中指定键（按 key 原子 upsert，兼容无 UNIQUE 约束的存量表）。
func (d *DB) SetConfig(ctx context.Context, key string, value any) error {
	encoded, err := encodeJSONValue(value)
	if err != nil {
		return err
	}
	return d.WithTx(ctx, func(tx *Tx) error {
		var existingID int64
		err := tx.QueryRow(ctx, `SELECT id FROM systemconfig WHERE key = ? ORDER BY id DESC LIMIT 1`, key).Scan(&existingID)
		if errors.Is(err, sql.ErrNoRows) {
			_, err = tx.Exec(ctx, `INSERT INTO systemconfig (key, value) VALUES (?, ?)`, key, encoded)
			return err
		}
		if err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `UPDATE systemconfig SET value = ? WHERE id = ?`, encoded, existingID); err != nil {
			return err
		}
		// 清理历史无 UNIQUE 约束产生的同名旧重复行，避免读取分裂
		_, err = tx.Exec(ctx, `DELETE FROM systemconfig WHERE key = ? AND id != ?`, key, existingID)
		return err
	})
}

// DeleteConfig 删除 systemconfig 中指定键。
func (d *DB) DeleteConfig(ctx context.Context, key string) error {
	_, err := d.Exec(ctx, `DELETE FROM systemconfig WHERE key = ?`, key)
	return err
}

// ListConfigs 返回全部 systemconfig 键值对映射。
func (d *DB) ListConfigs(ctx context.Context) (map[string]any, error) {
	rows, err := d.Query(ctx, `SELECT key, value FROM systemconfig ORDER BY id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]any)
	for rows.Next() {
		var k sql.NullString
		var v sql.NullString
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		if k.Valid && k.String != "" {
			out[k.String] = decodeJSONValue(v)
		}
	}
	return out, rows.Err()
}

var _ domain.SystemConfigStore = (*DB)(nil)

// ==================== User & UserConfig ====================

func scanUser(row interface{ Scan(...any) error }) (*User, error) {
	var u User
	var email, hash, avatar, otpSecret, settingsRaw, notifID sql.NullString
	var isActive, isSuper, isOTP sql.NullBool
	err := row.Scan(
		&u.ID, &u.Name, &email, &hash, &isActive, &isSuper,
		&avatar, &isOTP, &otpSecret, &settingsRaw, &notifID,
	)
	if err != nil {
		return nil, err
	}
	u.Email = email.String
	u.HashedPassword = hash.String
	u.IsActive = !isActive.Valid || isActive.Bool
	u.IsSuperuser = isSuper.Valid && isSuper.Bool
	u.Avatar = avatar.String
	u.IsOTP = isOTP.Valid && isOTP.Bool
	u.OTPSecret = otpSecret.String
	u.NotificationIdentity = notifID.String
	u.Settings = map[string]any{}
	if settingsRaw.Valid && strings.TrimSpace(settingsRaw.String) != "" {
		_ = json.Unmarshal([]byte(settingsRaw.String), &u.Settings)
	}
	return &u, nil
}

const userSelectCols = `id, name, email, hashed_password, is_active, is_superuser, avatar, is_otp, otp_secret, settings, notification_identity`

// GetUserByID 按主键查询用户。
func (d *DB) GetUserByID(ctx context.Context, id int64) (*User, error) {
	u, err := scanUser(d.QueryRow(ctx, `SELECT `+userSelectCols+` FROM "user" WHERE id = ? LIMIT 1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return u, err
}

// GetUserByName 按用户名查询用户。
func (d *DB) GetUserByName(ctx context.Context, name string) (*User, error) {
	u, err := scanUser(d.QueryRow(ctx, `SELECT `+userSelectCols+` FROM "user" WHERE name = ? LIMIT 1`, name))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return u, err
}

// CountUsers 返回当前用户总数。
func (d *DB) CountUsers(ctx context.Context) (int64, error) {
	var n int64
	err := d.QueryRow(ctx, `SELECT COUNT(*) FROM "user"`).Scan(&n)
	return n, err
}

// CreateUser 创建新用户并返回持久化后的记录。
func (d *DB) CreateUser(ctx context.Context, u *User) (*User, error) {
	if u.NotificationIdentity == "" {
		u.NotificationIdentity = generateUUIDHex()
	}
	if u.Settings == nil {
		u.Settings = map[string]any{}
	}
	settingsJSON, err := encodeJSONValue(u.Settings)
	if err != nil {
		return nil, err
	}
	if d.Dialect == DialectPostgres {
		err = d.QueryRowWrite(ctx,
			`INSERT INTO "user" (name, email, hashed_password, is_active, is_superuser, avatar, is_otp, otp_secret, settings, notification_identity)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`,
			u.Name, u.Email, u.HashedPassword, u.IsActive, u.IsSuperuser,
			u.Avatar, u.IsOTP, u.OTPSecret, settingsJSON, u.NotificationIdentity,
		).Scan(&u.ID)
		return u, err
	}
	res, err := d.Exec(ctx,
		`INSERT INTO "user" (name, email, hashed_password, is_active, is_superuser, avatar, is_otp, otp_secret, settings, notification_identity)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		u.Name, u.Email, u.HashedPassword, u.IsActive, u.IsSuperuser,
		u.Avatar, u.IsOTP, u.OTPSecret, settingsJSON, u.NotificationIdentity,
	)
	if err != nil {
		return nil, err
	}
	u.ID, _ = res.LastInsertId()
	return u, nil
}

// UpdateUserProfile 更新用户资料（只允许安全字段：email, hashed_password, avatar, settings）。
func (d *DB) UpdateUserProfile(ctx context.Context, userID int64, email, hashedPassword, avatar *string, settings map[string]any) error {
	sets := []string{}
	args := []any{}
	if email != nil {
		sets = append(sets, "email = ?")
		args = append(args, *email)
	}
	if hashedPassword != nil {
		sets = append(sets, "hashed_password = ?")
		args = append(args, *hashedPassword)
	}
	if avatar != nil {
		sets = append(sets, "avatar = ?")
		args = append(args, *avatar)
	}
	if settings != nil {
		enc, err := encodeJSONValue(settings)
		if err != nil {
			return err
		}
		sets = append(sets, "settings = ?")
		args = append(args, enc)
	}
	if len(sets) == 0 {
		return nil
	}
	args = append(args, userID)
	_, err := d.Exec(ctx, `UPDATE "user" SET `+strings.Join(sets, ", ")+` WHERE id = ?`, args...)
	return err
}

// UpdateUserOTP 更新用户 TOTP 启用状态与密钥。
func (d *DB) UpdateUserOTP(ctx context.Context, username string, enabled bool, secret string) error {
	_, err := d.Exec(ctx, `UPDATE "user" SET is_otp = ?, otp_secret = ? WHERE name = ?`, enabled, secret, username)
	return err
}

// GetUserConfig 读取 userconfig 中指定用户的配置值。
func (d *DB) GetUserConfig(ctx context.Context, username, key string) (any, bool, error) {
	var raw sql.NullString
	err := d.QueryRow(ctx, `SELECT value FROM userconfig WHERE username = ? AND key = ? LIMIT 1`, username, key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return decodeJSONValue(raw), true, nil
}

// SetUserConfig 写入或更新 userconfig 中指定用户的配置值。
func (d *DB) SetUserConfig(ctx context.Context, username, key string, value any) error {
	enc, err := encodeJSONValue(value)
	if err != nil {
		return err
	}
	return d.WithTx(ctx, func(tx *Tx) error {
		var existingID int64
		err := tx.QueryRow(ctx, `SELECT id FROM userconfig WHERE username = ? AND key = ? LIMIT 1`, username, key).Scan(&existingID)
		if errors.Is(err, sql.ErrNoRows) {
			_, err = tx.Exec(ctx, `INSERT INTO userconfig (username, key, value) VALUES (?, ?, ?)`, username, key, enc)
			return err
		}
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE userconfig SET value = ? WHERE id = ?`, enc, existingID)
		return err
	})
}

// ==================== PassKey ====================

func scanPassKey(row interface{ Scan(...any) error }) (*PassKey, error) {
	var pk PassKey
	var name, aaguid, transports sql.NullString
	var createdAt, lastUsedAt sql.NullTime
	var isActive sql.NullBool
	err := row.Scan(
		&pk.ID, &pk.UserID, &pk.CredentialID, &pk.PublicKey, &pk.SignCount,
		&name, &aaguid, &createdAt, &lastUsedAt, &isActive, &transports,
	)
	if err != nil {
		return nil, err
	}
	pk.Name = name.String
	pk.AAGUID = aaguid.String
	pk.Transports = transports.String
	pk.IsActive = !isActive.Valid || isActive.Bool
	if createdAt.Valid {
		t := createdAt.Time
		pk.CreatedAt = &t
	}
	if lastUsedAt.Valid {
		t := lastUsedAt.Time
		pk.LastUsedAt = &t
	}
	return &pk, nil
}

const passkeyCols = `id, user_id, credential_id, public_key, sign_count, name, aaguid, created_at, last_used_at, is_active, transports`

// ListPassKeysByUserID 列出用户已启用的全部 PassKey。
func (d *DB) ListPassKeysByUserID(ctx context.Context, userID int64) ([]*PassKey, error) {
	rows, err := d.Query(ctx, `SELECT `+passkeyCols+` FROM passkey WHERE user_id = ? AND is_active = ? ORDER BY id ASC`, userID, true)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []*PassKey
	for rows.Next() {
		pk, err := scanPassKey(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, pk)
	}
	return list, rows.Err()
}

// GetPassKeyByCredentialID 按 credential_id 查询活跃 PassKey。
func (d *DB) GetPassKeyByCredentialID(ctx context.Context, credentialID string) (*PassKey, error) {
	pk, err := scanPassKey(d.QueryRow(ctx, `SELECT `+passkeyCols+` FROM passkey WHERE credential_id = ? AND is_active = ? LIMIT 1`, credentialID, true))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return pk, err
}

// CreatePassKey 保存新 PassKey 凭证。
func (d *DB) CreatePassKey(ctx context.Context, pk *PassKey) (*PassKey, error) {
	now := time.Now().UTC()
	if pk.CreatedAt == nil {
		pk.CreatedAt = &now
	}
	if pk.Name == "" {
		pk.Name = "通行密钥"
	}
	if d.Dialect == DialectPostgres {
		err := d.QueryRowWrite(ctx,
			`INSERT INTO passkey (user_id, credential_id, public_key, sign_count, name, aaguid, created_at, is_active, transports)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`,
			pk.UserID, pk.CredentialID, pk.PublicKey, pk.SignCount, pk.Name, pk.AAGUID, pk.CreatedAt, true, pk.Transports,
		).Scan(&pk.ID)
		return pk, err
	}
	res, err := d.Exec(ctx,
		`INSERT INTO passkey (user_id, credential_id, public_key, sign_count, name, aaguid, created_at, is_active, transports)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		pk.UserID, pk.CredentialID, pk.PublicKey, pk.SignCount, pk.Name, pk.AAGUID, pk.CreatedAt, true, pk.Transports,
	)
	if err != nil {
		return nil, err
	}
	pk.ID, _ = res.LastInsertId()
	return pk, nil
}

// UpdatePassKeyUsage 更新 PassKey 最后使用时间与签名计数器。
func (d *DB) UpdatePassKeyUsage(ctx context.Context, id int64, signCount int) error {
	_, err := d.Exec(ctx, `UPDATE passkey SET sign_count = ?, last_used_at = ? WHERE id = ?`, signCount, time.Now().UTC(), id)
	return err
}

// DeletePassKeyByID 删除指定用户的 PassKey。
func (d *DB) DeletePassKeyByID(ctx context.Context, passkeyID, userID int64) (bool, error) {
	res, err := d.Exec(ctx, `DELETE FROM passkey WHERE id = ? AND user_id = ?`, passkeyID, userID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// ==================== PluginData ====================

// GetPluginData 读取指定插件命名空间下的键值。
func (d *DB) GetPluginData(ctx context.Context, pluginID, key string) (any, bool, error) {
	var raw sql.NullString
	err := d.QueryRow(ctx, `SELECT value FROM plugindata WHERE plugin_id = ? AND key = ? ORDER BY id DESC LIMIT 1`, pluginID, key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return decodeJSONValue(raw), true, nil
}

// SetPluginData 写入指定插件命名空间下的键值。
func (d *DB) SetPluginData(ctx context.Context, pluginID, key string, value any) error {
	enc, err := encodeJSONValue(value)
	if err != nil {
		return err
	}
	return d.WithTx(ctx, func(tx *Tx) error {
		var existingID int64
		err := tx.QueryRow(ctx, `SELECT id FROM plugindata WHERE plugin_id = ? AND key = ? ORDER BY id DESC LIMIT 1`, pluginID, key).Scan(&existingID)
		if errors.Is(err, sql.ErrNoRows) {
			_, err = tx.Exec(ctx, `INSERT INTO plugindata (plugin_id, key, value) VALUES (?, ?, ?)`, pluginID, key, enc)
			return err
		}
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE plugindata SET value = ? WHERE id = ?`, enc, existingID)
		return err
	})
}

// DeletePluginData 删除插件某键（key 为空时删除整个插件命名空间）。
func (d *DB) DeletePluginData(ctx context.Context, pluginID, key string) error {
	if key == "" {
		_, err := d.Exec(ctx, `DELETE FROM plugindata WHERE plugin_id = ?`, pluginID)
		return err
	}
	_, err := d.Exec(ctx, `DELETE FROM plugindata WHERE plugin_id = ? AND key = ?`, pluginID, key)
	return err
}

// ==================== SchedulerHistory & Dashboard Stats ====================

// RecordSchedulerHistory 写入一条调度执行记录并按 job_id 滚动保留最新 keepPerJob（默认 20）条。
func (d *DB) RecordSchedulerHistory(ctx context.Context, rec SchedulerHistoryRecord, keepPerJob int) error {
	if keepPerJob <= 0 {
		keepPerJob = 20
	}
	status := "failed"
	successInt := 0
	if rec.Success {
		status = "success"
		successInt = 1
	}
	if rec.FinishedAt == "" {
		rec.FinishedAt = time.Now().Format("2006-01-02 15:04:05")
	}
	return d.WithTx(ctx, func(tx *Tx) error {
		if _, err := tx.Exec(ctx,
			`INSERT INTO schedulerhistory (job_id, name, provider, status, success, started_at, finished_at, error)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			rec.JobID, rec.Name, rec.Provider, status, successInt, rec.StartedAt, rec.FinishedAt, rec.Error,
		); err != nil {
			return err
		}
		// 仅保留最新 keepPerJob 条
		rows, err := tx.Query(ctx,
			`SELECT id FROM schedulerhistory WHERE job_id = ? ORDER BY finished_at DESC, id DESC LIMIT 1000 OFFSET ?`,
			rec.JobID, keepPerJob,
		)
		if err != nil {
			return err
		}
		var staleIDs []int64
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err == nil {
				staleIDs = append(staleIDs, id)
			}
		}
		_ = rows.Close()
		for _, sid := range staleIDs {
			_, _ = tx.Exec(ctx, `DELETE FROM schedulerhistory WHERE id = ?`, sid)
		}
		return nil
	})
}

// ListSchedulerHistory 返回最近的后台任务执行历史。
func (d *DB) ListSchedulerHistory(ctx context.Context, limit int, failedOnly bool) ([]SchedulerHistoryRecord, error) {
	if limit < 1 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}
	q := `SELECT id, job_id, name, provider, status, success, started_at, finished_at, error FROM schedulerhistory`
	args := []any{}
	if failedOnly {
		q += ` WHERE success = 0`
	}
	q += ` ORDER BY finished_at DESC, id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := d.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]SchedulerHistoryRecord, 0)
	for rows.Next() {
		var r SchedulerHistoryRecord
		var name, provider, startedAt, errMsg sql.NullString
		var successInt int
		if err := rows.Scan(&r.ID, &r.JobID, &name, &provider, &r.Status, &successInt, &startedAt, &r.FinishedAt, &errMsg); err != nil {
			return nil, err
		}
		r.Name = name.String
		r.Provider = provider.String
		r.StartedAt = startedAt.String
		r.Error = errMsg.String
		r.Success = successInt != 0
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetTransferDailyCounts 查询近 days 天每日成功整理件数（供 /api/v1/dashboard/transfer 使用）。
func (d *DB) GetTransferDailyCounts(ctx context.Context, days int) ([]int, error) {
	if days < 1 {
		days = 7
	}
	if days > 365 {
		days = 365
	}
	now := time.Now()
	startDay := now.AddDate(0, 0, -(days - 1)).Format("2006-01-02")
	rows, err := d.Query(ctx,
		`SELECT SUBSTR(date, 1, 10) AS day, COUNT(*) FROM transferhistory
		 WHERE status = ? AND date >= ? GROUP BY SUBSTR(date, 1, 10)`,
		true, startDay,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byDay := make(map[string]int, days)
	for rows.Next() {
		var day sql.NullString
		var cnt int
		if err := rows.Scan(&day, &cnt); err != nil {
			return nil, err
		}
		if day.Valid {
			byDay[day.String] = cnt
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	counts := make([]int, days)
	for i := 0; i < days; i++ {
		dayKey := now.AddDate(0, 0, -(days-1)+i).Format("2006-01-02")
		counts[i] = byDay[dayKey]
	}
	return counts, nil
}

// GetMonthlyTransferStats 统计本月电影与电视剧整理数量（兼容存量中文 type "电影"/"电视剧"）。
func (d *DB) GetMonthlyTransferStats(ctx context.Context) (MonthlyTransferStats, error) {
	monthStart := time.Now().Format("2006-01") + "-01"
	var stats MonthlyTransferStats
	rows, err := d.Query(ctx,
		`SELECT type, COUNT(*) FROM transferhistory WHERE status = ? AND date >= ? GROUP BY type`,
		true, monthStart,
	)
	if err != nil {
		return stats, err
	}
	defer rows.Close()
	for rows.Next() {
		var mtype sql.NullString
		var cnt int
		if err := rows.Scan(&mtype, &cnt); err != nil {
			return stats, err
		}
		switch domain.NormalizeMediaType(mtype.String) {
		case domain.MediaTypeMovie:
			stats.MovieCount += cnt
		case domain.MediaTypeTV:
			stats.EpisodeCount += cnt
		}
	}
	if err := rows.Err(); err != nil {
		return stats, err
	}
	// 按不同剧集标题估算本月入库剧集部数
	_ = d.QueryRow(ctx,
		`SELECT COUNT(DISTINCT title) FROM transferhistory WHERE status = ? AND type = ? AND date >= ?`,
		true, string(domain.MediaTypeTV), monthStart,
	).Scan(&stats.TVCount)
	return stats, nil
}

// CountMediaServerItems 按媒体类型汇总 mediaserveritem 去重后的唯一媒体条目数（PG17 + SQLite 双兼容）。
// 当多台媒体服务器（如 Emby + Plex）同步相同影片时，按规范化类型与唯一媒体标识（优先 tmdbid，其次 title）去重计数，避免翻倍。
func (d *DB) CountMediaServerItems(ctx context.Context) (movies, tvs int, err error) {
	rows, err := d.Query(ctx, `
		SELECT norm_type, COUNT(DISTINCT media_key)
		FROM (
			SELECT
				CASE
					WHEN LOWER(TRIM(COALESCE(item_type, ''))) IN ('电影', 'movie', 'films', 'film') THEN 'movie'
					WHEN LOWER(TRIM(COALESCE(item_type, ''))) IN ('电视剧', 'tv', 'series', 'show', 'anime', '动漫') THEN 'tv'
					ELSE ''
				END AS norm_type,
				CASE
					WHEN COALESCE(CAST(tmdbid AS INTEGER), 0) > 0 THEN 'tmdb:' || CAST(CAST(tmdbid AS INTEGER) AS TEXT)
					WHEN TRIM(COALESCE(title, '')) <> '' THEN 'title:' || LOWER(TRIM(title))
					ELSE 'row:' || CAST(id AS TEXT)
				END AS media_key
			FROM mediaserveritem
		) sub
		WHERE norm_type <> ''
		GROUP BY norm_type
	`)
	if err != nil {
		return 0, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var normType string
		var cnt int
		if err := rows.Scan(&normType, &cnt); err != nil {
			return 0, 0, err
		}
		switch normType {
		case "movie":
			movies += cnt
		case "tv":
			tvs += cnt
		}
	}
	return movies, tvs, rows.Err()
}

// ==================== TransferSafetyChecker (供 SeedCleaner 已上云安全锁单次 SQL 校验) ====================

// ListSafeTransferredItems 单次 SQL 联合 transferhistory LEFT JOIN strm_record 返回已整理记录及精确已上云标志。
// 架构铁律：绝不修改 transferhistory 原有列；未上 115（dest_storage != 'u115' 且 strm_record.cloud_uploaded != true）严禁视为已上云安全。
func (d *DB) ListSafeTransferredItems(ctx context.Context) ([]domain.TransferSafetyItem, error) {
	const q = `
		SELECT
			t.id,
			COALESCE(LOWER(t.download_hash), ''),
			COALESCE(t.src, ''),
			COALESCE(t.dest, ''),
			COALESCE(t.dest_storage, ''),
			t.status,
			s.cloud_uploaded,
			COALESCE(s.cloud_path, ''),
			COALESCE(s.strm_path, '')
		FROM transferhistory t
		LEFT JOIN strm_record s ON s.transfer_id = t.id
		WHERE t.status = ?
	`
	rows, err := d.Query(ctx, q, true)
	if err != nil {
		return nil, fmt.Errorf("查询保种安全锁索引失败: %w", err)
	}
	defer rows.Close()

	items := make([]domain.TransferSafetyItem, 0)
	for rows.Next() {
		var item domain.TransferSafetyItem
		var statusBool, uploadedBool sql.NullBool
		if err := rows.Scan(
			&item.TransferID,
			&item.DownloadHash,
			&item.SrcPath,
			&item.DestPath,
			&item.DestStorage,
			&statusBool,
			&uploadedBool,
			&item.CloudPath,
			&item.StrmPath,
		); err != nil {
			return nil, err
		}
		item.Status = statusBool.Valid && statusBool.Bool
		item.CloudUploaded = (uploadedBool.Valid && uploadedBool.Bool) || strings.EqualFold(item.DestStorage, "u115")
		items = append(items, item)
	}
	return items, rows.Err()
}

var _ domain.TransferSafetyChecker = (*DB)(nil)
