package db

import (
	"context"
	"fmt"
	"strings"
)

// Migrate 幂等初始化全量 Schema：
// 1. 存量 21 表仅执行 CREATE TABLE IF NOT EXISTS / CREATE INDEX IF NOT EXISTS，
//    严禁对既有表执行 ALTER TABLE 改写列类型与语义，100% 保障随时无损切回 Python 后端。
// 2. 增量创建 5 张新表（strm_record, strm_mediainfo_cache, cloud_file_cache, offline_task_track, emby_delete_confirm）。
func (d *DB) Migrate(ctx context.Context) error {
	isPG := d.Dialect == DialectPostgres

	idPK := "INTEGER PRIMARY KEY"
	subIDPK := "INTEGER PRIMARY KEY AUTOINCREMENT" // 架构约束：subscribe 开启 sqlite_autoincrement 防主键复用
	bigIntType := "INTEGER"
	blobType := "BLOB"
	boolFalse := "0"
	boolTrue := "1"
	if isPG {
		idPK = "BIGSERIAL PRIMARY KEY"
		subIDPK = "BIGSERIAL PRIMARY KEY"
		bigIntType = "BIGINT"
		blobType = "BYTEA"
		boolFalse = "FALSE"
		boolTrue = "TRUE"
	}

	// 注意：仅在空白库或缺失表时创建 21 张存量表，存量库中已存在的表绝不触碰任何列定义。
	legacyDDLs := []string{
		// 1. user
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS "user" (
			id %s,
			name VARCHAR NOT NULL,
			email VARCHAR,
			hashed_password VARCHAR,
			is_active BOOLEAN DEFAULT %s,
			is_superuser BOOLEAN DEFAULT %s,
			avatar VARCHAR,
			is_otp BOOLEAN DEFAULT %s,
			otp_secret VARCHAR,
			settings TEXT,
			notification_identity VARCHAR(32) NOT NULL DEFAULT ''
		)`, idPK, boolTrue, boolFalse, boolFalse),
		`CREATE INDEX IF NOT EXISTS ix_user_name ON "user" (name)`,

		// 2. userconfig
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS userconfig (
			id %s,
			username VARCHAR,
			key VARCHAR,
			value TEXT,
			UNIQUE(username, key)
		)`, idPK),

		// 3. passkey
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS passkey (
			id %s,
			user_id INTEGER NOT NULL,
			credential_id VARCHAR NOT NULL UNIQUE,
			public_key TEXT NOT NULL,
			sign_count INTEGER DEFAULT 0,
			name VARCHAR DEFAULT '通行密钥',
			aaguid VARCHAR,
			created_at TIMESTAMP,
			last_used_at TIMESTAMP,
			is_active BOOLEAN DEFAULT %s,
			transports VARCHAR
		)`, idPK, boolTrue),
		`CREATE INDEX IF NOT EXISTS ix_passkey_user_id ON passkey (user_id)`,
		`CREATE INDEX IF NOT EXISTS ix_passkey_credential_id ON passkey (credential_id)`,

		// 4. mcpapikey
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS mcpapikey (
			id %s,
			user_id INTEGER NOT NULL,
			owner_identity VARCHAR(64) NOT NULL,
			key_id VARCHAR(64) NOT NULL UNIQUE,
			key_hash VARCHAR(128) NOT NULL UNIQUE,
			key_prefix VARCHAR(32) NOT NULL,
			name VARCHAR(128) NOT NULL,
			created_at TIMESTAMP NOT NULL,
			expires_at TIMESTAMP,
			last_used_at TIMESTAMP
		)`, idPK),
		`CREATE INDEX IF NOT EXISTS ix_mcpapikey_user_id ON mcpapikey (user_id)`,
		`CREATE INDEX IF NOT EXISTS ix_mcpapikey_owner_identity ON mcpapikey (owner_identity)`,
		`CREATE INDEX IF NOT EXISTS ix_mcpapikey_key_hash ON mcpapikey (key_hash)`,

		// 5. site
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS site (
			id %s,
			name VARCHAR NOT NULL,
			domain VARCHAR,
			url VARCHAR NOT NULL,
			pri INTEGER DEFAULT 1,
			rss VARCHAR,
			cookie VARCHAR,
			ua VARCHAR,
			apikey VARCHAR,
			token VARCHAR,
			proxy INTEGER,
			filter VARCHAR,
			render INTEGER,
			public INTEGER,
			note TEXT,
			limit_interval INTEGER DEFAULT 0,
			limit_count INTEGER DEFAULT 0,
			limit_seconds INTEGER DEFAULT 0,
			timeout INTEGER DEFAULT 15,
			is_active BOOLEAN DEFAULT %s,
			lst_mod_date VARCHAR,
			downloader VARCHAR
		)`, idPK, boolTrue),
		`CREATE INDEX IF NOT EXISTS ix_site_domain ON site (domain)`,

		// 6. siteicon
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS siteicon (
			id %s,
			name VARCHAR NOT NULL,
			domain VARCHAR,
			url VARCHAR NOT NULL,
			base64 VARCHAR
		)`, idPK),
		`CREATE INDEX IF NOT EXISTS ix_siteicon_domain ON siteicon (domain)`,

		// 7. sitestatistic
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS sitestatistic (
			id %s,
			domain VARCHAR,
			success INTEGER,
			fail INTEGER,
			seconds INTEGER,
			lst_state INTEGER,
			lst_mod_date VARCHAR,
			note TEXT
		)`, idPK),
		`CREATE INDEX IF NOT EXISTS ix_sitestatistic_domain ON sitestatistic (domain)`,

		// 8. siteuserdata
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS siteuserdata (
			id %s,
			domain VARCHAR,
			name VARCHAR,
			username VARCHAR,
			userid VARCHAR,
			user_level VARCHAR,
			join_at VARCHAR,
			bonus REAL DEFAULT 0,
			upload REAL DEFAULT 0,
			download REAL DEFAULT 0,
			ratio REAL DEFAULT 0,
			seeding REAL DEFAULT 0,
			leeching REAL DEFAULT 0,
			seeding_size REAL DEFAULT 0,
			leeching_size REAL DEFAULT 0,
			seeding_info TEXT,
			message_unread INTEGER DEFAULT 0,
			message_unread_contents TEXT,
			err_msg VARCHAR,
			updated_day VARCHAR,
			updated_time VARCHAR
		)`, idPK),
		`CREATE INDEX IF NOT EXISTS ix_siteuserdata_updated_day_id ON siteuserdata (updated_day, id)`,
		`CREATE INDEX IF NOT EXISTS ix_siteuserdata_domain_updated_day_updated_time ON siteuserdata (domain, updated_day, updated_time)`,

		// 9. subscribe (SQLite 强制 AUTOINCREMENT；type 存中文 "电影"/"电视剧"；episode_group 可空三态)
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS subscribe (
			id %s,
			name VARCHAR NOT NULL,
			year VARCHAR,
			type VARCHAR,
			keyword VARCHAR,
			tmdbid INTEGER,
			imdbid VARCHAR,
			tvdbid INTEGER,
			doubanid VARCHAR,
			bangumiid INTEGER,
			anilistid INTEGER,
			mediaid VARCHAR,
			media_source VARCHAR,
			media_id VARCHAR,
			season INTEGER,
			poster VARCHAR,
			backdrop VARCHAR,
			vote REAL,
			description VARCHAR,
			filter VARCHAR,
			include VARCHAR,
			exclude VARCHAR,
			quality VARCHAR,
			resolution VARCHAR,
			effect VARCHAR,
			total_episode INTEGER,
			start_episode INTEGER,
			lack_episode INTEGER,
			note TEXT,
			state VARCHAR NOT NULL DEFAULT 'N',
			last_update VARCHAR,
			date VARCHAR,
			username VARCHAR,
			sites TEXT,
			downloader VARCHAR,
			best_version INTEGER DEFAULT 0,
			best_version_full INTEGER DEFAULT 0,
			current_priority INTEGER,
			episode_priority TEXT,
			version_rules TEXT,
			version_progress TEXT,
			decision_summary TEXT,
			version_mode VARCHAR,
			save_path VARCHAR,
			search_imdbid INTEGER DEFAULT 0,
			skip_library_check INTEGER DEFAULT 0,
			include_variants INTEGER DEFAULT 0,
			include_variant_types TEXT,
			manual_total_episode INTEGER DEFAULT 0,
			custom_words VARCHAR,
			media_category VARCHAR,
			filter_groups TEXT,
			episode_group VARCHAR
		)`, subIDPK),
		`CREATE INDEX IF NOT EXISTS ix_subscribe_name ON subscribe (name)`,
		`CREATE INDEX IF NOT EXISTS ix_subscribe_tmdbid ON subscribe (tmdbid)`,
		`CREATE INDEX IF NOT EXISTS ix_subscribe_state ON subscribe (state)`,
		`CREATE INDEX IF NOT EXISTS ix_subscribe_type_date ON subscribe (type, date)`,
		`CREATE INDEX IF NOT EXISTS ix_subscribe_media_identity ON subscribe (media_source, media_id)`,

		// 10. subscribehistory
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS subscribehistory (
			id %s,
			name VARCHAR NOT NULL,
			year VARCHAR,
			type VARCHAR,
			keyword VARCHAR,
			tmdbid INTEGER,
			imdbid VARCHAR,
			tvdbid INTEGER,
			doubanid VARCHAR,
			bangumiid INTEGER,
			anilistid INTEGER,
			mediaid VARCHAR,
			media_source VARCHAR,
			media_id VARCHAR,
			season INTEGER,
			poster VARCHAR,
			backdrop VARCHAR,
			vote REAL,
			description VARCHAR,
			filter VARCHAR,
			include VARCHAR,
			exclude VARCHAR,
			quality VARCHAR,
			resolution VARCHAR,
			effect VARCHAR,
			total_episode INTEGER,
			start_episode INTEGER,
			date VARCHAR,
			username VARCHAR,
			sites TEXT,
			best_version INTEGER DEFAULT 0,
			best_version_full INTEGER DEFAULT 0,
			episode_priority TEXT,
			version_rules TEXT,
			version_progress TEXT,
			version_mode VARCHAR,
			save_path VARCHAR,
			search_imdbid INTEGER DEFAULT 0,
			custom_words VARCHAR,
			media_category VARCHAR,
			filter_groups TEXT,
			episode_group VARCHAR
		)`, idPK),
		`CREATE INDEX IF NOT EXISTS ix_subscribehistory_type_date ON subscribehistory (type, date)`,
		`CREATE INDEX IF NOT EXISTS ix_subscribehistory_media_identity ON subscribehistory (media_source, media_id)`,

		// 11. downloadhistory
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS downloadhistory (
			id %s,
			path VARCHAR NOT NULL,
			type VARCHAR NOT NULL,
			title VARCHAR NOT NULL,
			year VARCHAR,
			tmdbid INTEGER,
			imdbid VARCHAR,
			tvdbid INTEGER,
			doubanid VARCHAR,
			bangumiid INTEGER,
			anilistid INTEGER,
			media_source VARCHAR,
			media_id VARCHAR,
			seasons VARCHAR,
			episodes VARCHAR,
			image VARCHAR,
			poster VARCHAR,
			downloader VARCHAR,
			download_hash VARCHAR,
			torrent_name VARCHAR,
			torrent_description VARCHAR,
			torrent_site VARCHAR,
			userid VARCHAR,
			username VARCHAR,
			channel VARCHAR,
			date VARCHAR,
			note TEXT,
			subscribe_id INTEGER,
			version_rule_id VARCHAR,
			version_settings TEXT,
			media_category VARCHAR,
			episode_group VARCHAR,
			custom_words VARCHAR
		)`, idPK),
		`CREATE INDEX IF NOT EXISTS ix_downloadhistory_path ON downloadhistory (path)`,
		`CREATE INDEX IF NOT EXISTS ix_downloadhistory_download_hash_date ON downloadhistory (download_hash, date)`,
		`CREATE INDEX IF NOT EXISTS ix_downloadhistory_date_id ON downloadhistory (date, id)`,
		`CREATE INDEX IF NOT EXISTS ix_downloadhistory_media_identity ON downloadhistory (media_source, media_id)`,

		// 12. downloadfiles
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS downloadfiles (
			id %s,
			downloader VARCHAR,
			download_hash VARCHAR,
			fullpath VARCHAR,
			savepath VARCHAR,
			filepath VARCHAR,
			torrentname VARCHAR,
			state INTEGER NOT NULL DEFAULT 1
		)`, idPK),
		`CREATE INDEX IF NOT EXISTS ix_downloadfiles_download_hash_state ON downloadfiles (download_hash, state)`,
		`CREATE INDEX IF NOT EXISTS ix_downloadfiles_fullpath_id ON downloadfiles (fullpath, id)`,

		// 13. downloadfailure
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS downloadfailure (
			id %s,
			fingerprint VARCHAR NOT NULL,
			type VARCHAR,
			title VARCHAR,
			year VARCHAR,
			tmdbid INTEGER,
			doubanid VARCHAR,
			bangumiid INTEGER,
			anilistid INTEGER,
			media_source VARCHAR,
			media_id VARCHAR,
			seasons VARCHAR,
			episodes VARCHAR,
			site INTEGER,
			site_name VARCHAR,
			torrent_id VARCHAR,
			torrent_name VARCHAR,
			torrent_size REAL,
			downloader VARCHAR,
			source VARCHAR,
			error_message VARCHAR,
			retry_count INTEGER DEFAULT 0,
			first_failed_at VARCHAR,
			last_failed_at VARCHAR,
			next_retry_at VARCHAR
		)`, idPK),
		`CREATE UNIQUE INDEX IF NOT EXISTS ux_downloadfailure_fingerprint ON downloadfailure (fingerprint)`,
		`CREATE INDEX IF NOT EXISTS ix_downloadfailure_next_retry_at ON downloadfailure (next_retry_at)`,

		// 14. transferhistory (架构铁律：零改列，cloud_uploaded/cloud_path/strm_path 存于 strm_record 并通过 LEFT JOIN 投影)
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS transferhistory (
			id %s,
			src VARCHAR,
			src_storage VARCHAR,
			src_fileitem TEXT,
			dest VARCHAR,
			dest_storage VARCHAR,
			dest_fileitem TEXT,
			mode VARCHAR,
			type VARCHAR,
			category VARCHAR,
			title VARCHAR,
			year VARCHAR,
			tmdbid INTEGER,
			imdbid VARCHAR,
			tvdbid INTEGER,
			doubanid VARCHAR,
			bangumiid INTEGER,
			anilistid INTEGER,
			media_source VARCHAR,
			media_id VARCHAR,
			seasons VARCHAR,
			episodes VARCHAR,
			image VARCHAR,
			downloader VARCHAR,
			download_hash VARCHAR,
			status BOOLEAN DEFAULT %s,
			errmsg VARCHAR,
			date VARCHAR,
			files TEXT,
			episode_group VARCHAR
		)`, idPK, boolTrue),
		`CREATE INDEX IF NOT EXISTS ix_transferhistory_src ON transferhistory (src)`,
		`CREATE INDEX IF NOT EXISTS ix_transferhistory_download_hash ON transferhistory (download_hash)`,
		`CREATE INDEX IF NOT EXISTS ix_transferhistory_status_date ON transferhistory (status, date)`,
		`CREATE INDEX IF NOT EXISTS ix_transferhistory_date_id ON transferhistory (date, id)`,
		`CREATE INDEX IF NOT EXISTS ix_transferhistory_media_identity ON transferhistory (media_source, media_id)`,
		`CREATE INDEX IF NOT EXISTS ix_transferhistory_tmdbid_type_status_date ON transferhistory (tmdbid, type, status, date)`,

		// 15. workflow
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS workflow (
			id %s,
			name VARCHAR NOT NULL,
			description VARCHAR,
			timer VARCHAR,
			trigger_type VARCHAR DEFAULT 'timer',
			event_type VARCHAR,
			event_conditions TEXT,
			state VARCHAR NOT NULL DEFAULT 'W',
			current_action VARCHAR,
			result VARCHAR,
			run_count INTEGER DEFAULT 0,
			actions TEXT,
			flows TEXT,
			context TEXT,
			execution_config TEXT,
			execution_state TEXT,
			add_time VARCHAR,
			last_time VARCHAR
		)`, idPK),
		`CREATE INDEX IF NOT EXISTS ix_workflow_name ON workflow (name)`,
		`CREATE INDEX IF NOT EXISTS ix_workflow_trigger_type_state ON workflow (trigger_type, state)`,

		// 16. schedulerhistory
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS schedulerhistory (
			id %s,
			job_id VARCHAR NOT NULL,
			name VARCHAR,
			provider VARCHAR,
			status VARCHAR NOT NULL,
			success INTEGER NOT NULL DEFAULT 0,
			started_at VARCHAR,
			finished_at VARCHAR NOT NULL,
			error TEXT
		)`, idPK),
		`CREATE INDEX IF NOT EXISTS ix_schedulerhistory_job_finished ON schedulerhistory (job_id, finished_at)`,
		`CREATE INDEX IF NOT EXISTS ix_schedulerhistory_finished ON schedulerhistory (finished_at)`,

		// 17. mediaserveritem (关键约束：tvdbid 为 VARCHAR 字符串列！)
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS mediaserveritem (
			id %s,
			server VARCHAR,
			library VARCHAR,
			item_id VARCHAR,
			item_type VARCHAR,
			title VARCHAR,
			original_title VARCHAR,
			year VARCHAR,
			tmdbid INTEGER,
			imdbid VARCHAR,
			tvdbid VARCHAR,
			path VARCHAR,
			seasoninfo TEXT,
			note TEXT,
			lst_mod_date VARCHAR
		)`, idPK),
		`CREATE UNIQUE INDEX IF NOT EXISTS ux_mediaserveritem_server_item_id ON mediaserveritem (server, item_id)`,
		`CREATE INDEX IF NOT EXISTS ix_mediaserveritem_tmdbid_item_type ON mediaserveritem (tmdbid, item_type)`,
		`CREATE INDEX IF NOT EXISTS ix_mediaserveritem_tvdbid ON mediaserveritem (tvdbid)`,
		`CREATE INDEX IF NOT EXISTS ix_mediaserveritem_imdbid ON mediaserveritem (imdbid)`,
		`CREATE INDEX IF NOT EXISTS ix_mediaserveritem_server_library ON mediaserveritem (server, library)`,

		// 18. message
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS message (
			id %s,
			channel VARCHAR,
			source VARCHAR,
			mtype VARCHAR,
			title VARCHAR,
			text VARCHAR,
			image VARCHAR,
			link VARCHAR,
			userid VARCHAR,
			reg_time VARCHAR,
			action INTEGER,
			note TEXT
		)`, idPK),
		`CREATE INDEX IF NOT EXISTS ix_message_reg_time_id ON message (reg_time, id)`,

		// 19. plugindata
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS plugindata (
			id %s,
			plugin_id VARCHAR NOT NULL,
			key VARCHAR NOT NULL,
			value TEXT
		)`, idPK),
		`CREATE INDEX IF NOT EXISTS ix_plugindata_plugin_id_key ON plugindata (plugin_id, key)`,

		// 20. systemconfig
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS systemconfig (
			id %s,
			key VARCHAR,
			value TEXT
		)`, idPK),
		`CREATE INDEX IF NOT EXISTS ix_systemconfig_key ON systemconfig (key)`,

		// 21. alembic_version
		`CREATE TABLE IF NOT EXISTS alembic_version (
			version_num VARCHAR(32) NOT NULL PRIMARY KEY
		)`,
	}

	// 5 张内聚扩展表（完整对齐计划第 4.2 节）
	extDDLs := []string{
		// 扩展表 1: strm_record
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS strm_record (
			id %s,
			strm_path TEXT NOT NULL,
			media_rel_path TEXT NOT NULL,
			storage_slug TEXT NOT NULL DEFAULT 'u115',
			remote_file_id TEXT DEFAULT '',
			pick_code TEXT DEFAULT '',
			share_code TEXT DEFAULT '',
			share_receive_code TEXT DEFAULT '',
			cloud_path TEXT NOT NULL,
			file_size %s DEFAULT 0,
			sha1 TEXT DEFAULT '',
			source TEXT NOT NULL DEFAULT 'organize',
			transfer_id %s,
			cloud_uploaded BOOLEAN NOT NULL DEFAULT %s,
			play_ok_count %s NOT NULL DEFAULT 0,
			play_fail_count %s NOT NULL DEFAULT 0,
			last_play_at TIMESTAMP,
			updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
			UNIQUE(strm_path)
		)`, idPK, bigIntType, bigIntType, boolFalse, bigIntType, bigIntType),
		`CREATE INDEX IF NOT EXISTS idx_strm_record_storage_pick ON strm_record (storage_slug, pick_code)`,
		`CREATE INDEX IF NOT EXISTS idx_strm_record_transfer_id ON strm_record (transfer_id)`,
		`CREATE INDEX IF NOT EXISTS idx_strm_record_storage_cloud_path ON strm_record (storage_slug, cloud_path)`,
		`CREATE INDEX IF NOT EXISTS idx_strm_record_media_rel_path ON strm_record (media_rel_path)`,

		// 扩展表 2: strm_mediainfo_cache
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS strm_mediainfo_cache (
			id %s,
			storage_slug TEXT NOT NULL,
			media_key TEXT NOT NULL,
			media_rel_path TEXT DEFAULT '',
			pick_code TEXT DEFAULT '',
			file_size %s DEFAULT 0,
			container TEXT DEFAULT '',
			runtime_ticks %s DEFAULT 0,
			video_range TEXT DEFAULT '',
			dv_profile TEXT DEFAULT '',
			media_streams_zst %s,
			probed_source TEXT DEFAULT 'local_ingest',
			probe_status TEXT NOT NULL DEFAULT 'ready',
			last_error TEXT DEFAULT '',
			updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
			UNIQUE(storage_slug, media_key)
		)`, idPK, bigIntType, bigIntType, blobType),
		`CREATE INDEX IF NOT EXISTS idx_strm_mediainfo_cache_rel_path ON strm_mediainfo_cache (media_rel_path)`,
		`CREATE INDEX IF NOT EXISTS idx_strm_mediainfo_cache_status ON strm_mediainfo_cache (probe_status)`,

		// 扩展表 3: cloud_file_cache
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS cloud_file_cache (
			id %s,
			storage_slug TEXT NOT NULL,
			remote_file_id TEXT NOT NULL,
			parent_cid TEXT DEFAULT '',
			pick_code TEXT DEFAULT '',
			cloud_path TEXT NOT NULL,
			sha1 TEXT DEFAULT '',
			file_size %s DEFAULT 0,
			is_dir BOOLEAN NOT NULL DEFAULT %s,
			updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
			UNIQUE(storage_slug, remote_file_id)
		)`, idPK, bigIntType, boolFalse),
		`CREATE INDEX IF NOT EXISTS idx_cloud_file_cache_path ON cloud_file_cache (storage_slug, cloud_path)`,
		`CREATE INDEX IF NOT EXISTS idx_cloud_file_cache_parent ON cloud_file_cache (parent_cid)`,

		// 扩展表 4: offline_task_track
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS offline_task_track (
			id %s,
			storage_slug TEXT NOT NULL,
			info_hash TEXT NOT NULL,
			name TEXT DEFAULT '',
			wp_path_id TEXT DEFAULT '',
			target_cid TEXT DEFAULT '',
			status TEXT DEFAULT '',
			percent REAL DEFAULT 0,
			transfer_state TEXT NOT NULL DEFAULT 'pending',
			retries INTEGER NOT NULL DEFAULT 0,
			last_error TEXT DEFAULT '',
			updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
			UNIQUE(storage_slug, info_hash)
		)`, idPK),

		// 扩展表 5: emby_delete_confirm
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS emby_delete_confirm (
			id %s,
			server_name TEXT NOT NULL DEFAULT '',
			item_id TEXT NOT NULL DEFAULT '',
			item_name TEXT DEFAULT '',
			item_path TEXT DEFAULT '',
			cloud_path TEXT DEFAULT '',
			strm_path TEXT DEFAULT '',
			event_raw TEXT DEFAULT '',
			status TEXT NOT NULL DEFAULT 'pending',
			tg_msg_id TEXT DEFAULT '',
			created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`, idPK),
		`CREATE INDEX IF NOT EXISTS idx_emby_delete_confirm_status ON emby_delete_confirm (status)`,
	}

	// 拆分表创建与存量表可选索引：
	// 1) 在原子事务内完成全部 21 存量表（CREATE TABLE IF NOT EXISTS）+ 5 张新表及新表全部索引，
	//    杜绝在 PostgreSQL 单事务中因存量表缺列触发 25P02 aborted 状态阻断扩展表创建。
	// 2) 存量表补充索引逐条独立执行，遇到存量旧库列缺失安全忽略。
	var legacyTableDDLs, legacyIndexDDLs []string
	for _, ddl := range legacyDDLs {
		trimmed := strings.ToUpper(strings.TrimSpace(ddl))
		if strings.HasPrefix(trimmed, "CREATE INDEX") || strings.HasPrefix(trimmed, "CREATE UNIQUE INDEX") {
			legacyIndexDDLs = append(legacyIndexDDLs, ddl)
		} else {
			legacyTableDDLs = append(legacyTableDDLs, ddl)
		}
	}

	if err := d.WithTx(ctx, func(tx *Tx) error {
		for _, ddl := range legacyTableDDLs {
			if _, err := tx.Exec(ctx, ddl); err != nil {
				return fmt.Errorf("初始化存量兼容表失败: %w\nSQL: %s", err, ddl)
			}
		}
		for _, ddl := range extDDLs {
			if _, err := tx.Exec(ctx, ddl); err != nil {
				return fmt.Errorf("初始化扩展 Schema 失败: %w\nSQL: %s", err, ddl)
			}
		}
		return nil
	}); err != nil {
		return err
	}

	for _, idxDDL := range legacyIndexDDLs {
		if _, err := d.Exec(ctx, idxDDL); err != nil {
			msg := strings.ToLower(err.Error())
			// 兼容不同历史版本的存量库（SQLite "no such column" / PostgreSQL "does not exist" / 42703）
			if strings.Contains(msg, "no such column") || strings.Contains(msg, "does not exist") || strings.Contains(msg, "42703") {
				continue
			}
			return fmt.Errorf("初始化存量表索引失败: %w\nSQL: %s", err, idxDDL)
		}
	}

	// 增量维护 strm_record.mediainfo_status 冗余状态列及部分索引（将 ListPendingMediaInfoStrms 从 2.54s 全表 HashJoin 压至 <0.1ms）
	addedMIStatus := false
	if _, err := d.Exec(ctx, `ALTER TABLE strm_record ADD COLUMN mediainfo_status TEXT NOT NULL DEFAULT 'pending'`); err == nil {
		addedMIStatus = true
	} else {
		msg := strings.ToLower(err.Error())
		if !strings.Contains(msg, "duplicate column") && !strings.Contains(msg, "already exists") && !strings.Contains(msg, "42701") {
			return fmt.Errorf("扩展 strm_record.mediainfo_status 失败: %w", err)
		}
	}
	if addedMIStatus {
		// 首次加列后按 strm_mediainfo_cache 一次性同步历史 ready/failed 状态
		_, _ = d.Exec(ctx, `
			UPDATE strm_record
			SET mediainfo_status = COALESCE(
				(SELECT c.probe_status FROM strm_mediainfo_cache c WHERE c.media_rel_path = strm_record.media_rel_path AND strm_record.media_rel_path != '' ORDER BY c.id DESC LIMIT 1),
				'pending'
			)
			WHERE media_rel_path != ''
		`)
	}
	_, _ = d.Exec(ctx, `CREATE INDEX IF NOT EXISTS ix_strm_record_pending_mi ON strm_record (updated_at DESC) WHERE mediainfo_status = 'pending' AND media_rel_path != ''`)
	return nil
}
