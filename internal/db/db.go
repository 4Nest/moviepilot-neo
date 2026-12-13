// Package db 提供 MoviePilot-Neo-Go L1 数据持久层：
// - SQLite WAL 读写分离双连接池（WritePool=1 + _txlock=immediate, ReadPool=max(4,NumCPU) + query_only=1）
// - PostgreSQL pgx/v5 原生连接池（含引号安全的 ? -> $N 占位符重绑）
// - 存量 21 张表零改列接管 + 首次接管自动在线快照备份（滚动留 3 份）+ 5 张内聚扩展表增量建表
package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	_ "modernc.org/sqlite"
)

// Dialect 标识底层 SQL 方言。
type Dialect string

const (
	DialectSQLite   Dialect = "sqlite"
	DialectPostgres Dialect = "postgres"
)

// Config 定义数据库连接池的纯启动参数（不依赖 internal/config，严守 L1 仅导入 L0 门禁）。
type Config struct {
	Type           string // sqlite | postgresql
	SQLitePath     string // 如 /config/user.db 或 :memory:
	WALEnable      bool
	PGHost         string
	PGPort         int
	PGDatabase     string
	PGUsername     string
	PGPassword     string
	PGSSLMode      string
	PoolSize       int
	MaxOverflow    int
	PoolRecycleSec int
	AutoBackupKeep int // 存量 user.db 首次接管自动快照滚动保留份数，默认 3
}

// Queryer 统一 *sql.DB 与 *sql.Tx 的查询执行接口。
type Queryer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

type siteCacheSnapshot struct {
	list []SiteRow
	byID map[int64]int
}

type userCacheSnapshot struct {
	byID   map[int64]*User
	byName map[string]*User
	count  int64
}

type configCacheSnapshot struct {
	values map[string]any
}

// DB 封装 SQLite 读写分离双池或 PostgreSQL 连接池，并内置高频小表（site/user/systemconfig）写穿失效原子快照缓存。
type DB struct {
	Dialect        Dialect
	WritePool      *sql.DB
	ReadPool       *sql.DB
	SQLitePath     string
	LastBackupPath string

	siteCache   atomic.Pointer[siteCacheSnapshot]
	userCache   atomic.Pointer[userCacheSnapshot]
	configCache atomic.Pointer[configCacheSnapshot]
	schedWrites atomic.Int64
}

// invalidateSmallTableCaches 根据写 SQL 涉及的目标表自动失效对应小表内存快照，保证裸 SQL 与仓储接口 100% 写穿一致性。
func (d *DB) invalidateSmallTableCaches(query string) {
	if d == nil || query == "" {
		return
	}
	low := strings.ToLower(query)
	if strings.Contains(low, "site") {
		d.siteCache.Store(nil)
	}
	if strings.Contains(low, "systemconfig") {
		d.configCache.Store(nil)
	}
	if strings.Contains(low, `"user"`) || strings.Contains(low, "from user") || strings.Contains(low, "into user") || strings.Contains(low, "update user") {
		d.userCache.Store(nil)
	}
}

// Open 根据 Config 建立连接池、执行存量库首次接管自动在线备份及幂等 Schema 初始化。
func Open(ctx context.Context, cfg Config) (*DB, error) {
	dbType := strings.ToLower(strings.TrimSpace(cfg.Type))
	if dbType == "" {
		dbType = "sqlite"
	}
	if cfg.AutoBackupKeep <= 0 {
		cfg.AutoBackupKeep = 3
	}

	switch dbType {
	case "sqlite", "sqlite3":
		sqlitePath := strings.TrimSpace(cfg.SQLitePath)
		if sqlitePath == "" {
			sqlitePath = ":memory:"
		}
		existedBefore := false
		if sqlitePath != ":memory:" {
			if err := os.MkdirAll(filepath.Dir(sqlitePath), 0o755); err != nil {
				return nil, fmt.Errorf("创建 SQLite 数据目录失败: %w", err)
			}
			if st, err := os.Stat(sqlitePath); err == nil && st.Size() > 0 {
				existedBefore = true
			}
		}

		walEnable := cfg.WALEnable
		writeDSN := buildSQLiteDSN(sqlitePath, false, walEnable)
		writeDB, err := sql.Open("sqlite", writeDSN)
		if err != nil {
			return nil, fmt.Errorf("打开 SQLite 写连接池失败: %w", err)
		}
		writeDB.SetMaxOpenConns(1)
		writeDB.SetMaxIdleConns(1)
		writeDB.SetConnMaxLifetime(0)

		var readDB *sql.DB
		if sqlitePath == ":memory:" {
			readDB = writeDB
		} else {
			readDSN := buildSQLiteDSN(sqlitePath, true, walEnable)
			readDB, err = sql.Open("sqlite", readDSN)
			if err != nil {
				_ = writeDB.Close()
				return nil, fmt.Errorf("打开 SQLite 读连接池失败: %w", err)
			}
			readers := max(4, runtime.NumCPU())
			readDB.SetMaxOpenConns(readers)
			readDB.SetMaxIdleConns(readers)
			readDB.SetConnMaxLifetime(0)
		}

		d := &DB{
			Dialect:    DialectSQLite,
			WritePool:  writeDB,
			ReadPool:   readDB,
			SQLitePath: sqlitePath,
		}
		if err := d.Ping(ctx); err != nil {
			_ = d.Close()
			return nil, err
		}

		// 若检测到存量 user.db 尚不含 5 张新表，立即在建表前执行在线一致性快照备份并滚动保留 3 份
		if existedBefore && sqlitePath != ":memory:" {
			needBackup, err := d.needsLegacyMigrationBackup(ctx)
			if err != nil {
				_ = d.Close()
				return nil, err
			}
			if needBackup {
				bakPath, err := d.BackupSQLiteOnline(ctx, cfg.AutoBackupKeep)
				if err != nil {
					_ = d.Close()
					return nil, fmt.Errorf("首次接管存量 SQLite 自动备份失败: %w", err)
				}
				d.LastBackupPath = bakPath
			}
		}

		if err := d.Migrate(ctx); err != nil {
			_ = d.Close()
			return nil, err
		}
		return d, nil

	case "postgres", "postgresql", "pg":
		dsn := buildPostgresDSN(cfg)
		pool, err := sql.Open("pgx", dsn)
		if err != nil {
			return nil, fmt.Errorf("打开 PostgreSQL 连接池失败: %w", err)
		}
		poolSize := cfg.PoolSize
		if poolSize < 2 {
			poolSize = 10
		}
		maxOpen := poolSize + cfg.MaxOverflow
		if maxOpen < poolSize {
			maxOpen = poolSize
		}
		pool.SetMaxOpenConns(maxOpen)
		pool.SetMaxIdleConns(poolSize)
		if cfg.PoolRecycleSec > 0 {
			pool.SetConnMaxLifetime(time.Duration(cfg.PoolRecycleSec) * time.Second)
		} else {
			pool.SetConnMaxLifetime(30 * time.Minute)
		}

		d := &DB{
			Dialect:   DialectPostgres,
			WritePool: pool,
			ReadPool:  pool,
		}
		if err := d.Ping(ctx); err != nil {
			_ = d.Close()
			return nil, err
		}
		if err := d.Migrate(ctx); err != nil {
			_ = d.Close()
			return nil, err
		}
		return d, nil

	default:
		return nil, fmt.Errorf("不支持的数据库类型: %s", cfg.Type)
	}
}

func buildSQLiteDSN(path string, readOnly bool, walEnable bool) string {
	if path == ":memory:" {
		return "file::memory:?cache=shared&_pragma=foreign_keys(1)&_pragma=busy_timeout(30000)"
	}
	pragmas := []string{
		"_pragma=busy_timeout(30000)",
		"_pragma=synchronous(NORMAL)",
	}
	if walEnable {
		pragmas = append([]string{"_pragma=journal_mode(WAL)"}, pragmas...)
	}
	if readOnly {
		pragmas = append(pragmas, "_pragma=query_only(1)")
	} else {
		pragmas = append(pragmas, "_pragma=foreign_keys(1)", "_txlock=immediate")
	}
	return "file:" + filepath.ToSlash(path) + "?" + strings.Join(pragmas, "&")
}

func buildPostgresDSN(cfg Config) string {
	host := strings.TrimSpace(cfg.PGHost)
	if host == "" {
		host = "localhost"
	}
	port := cfg.PGPort
	if port <= 0 {
		port = 5432
	}
	database := strings.TrimSpace(cfg.PGDatabase)
	if database == "" {
		database = "moviepilot"
	}
	user := strings.TrimSpace(cfg.PGUsername)
	if user == "" {
		user = "moviepilot"
	}
	sslMode := strings.TrimSpace(cfg.PGSSLMode)
	if sslMode == "" {
		sslMode = "disable"
	}
	u := &url.URL{
		Scheme:   "postgresql",
		User:     url.UserPassword(user, cfg.PGPassword),
		Host:     fmt.Sprintf("%s:%d", host, port),
		Path:     "/" + database,
		RawQuery: "sslmode=" + url.QueryEscape(sslMode),
	}
	return u.String()
}

// Ping 测试读写连接池可用性。
func (d *DB) Ping(ctx context.Context) error {
	if d == nil || d.WritePool == nil {
		return errors.New("数据库未初始化")
	}
	if err := d.WritePool.PingContext(ctx); err != nil {
		return fmt.Errorf("数据库写连接不可用: %w", err)
	}
	if d.ReadPool != nil && d.ReadPool != d.WritePool {
		if err := d.ReadPool.PingContext(ctx); err != nil {
			return fmt.Errorf("数据库读连接不可用: %w", err)
		}
	}
	return nil
}

// WALTruncate 执行 SQLite WAL 截断落盘（供运行期调用；停机路径请使用 TruncateAndClose 先释放只读连接池）。
func (d *DB) WALTruncate(ctx context.Context) error {
	if d == nil || d.Dialect != DialectSQLite || d.WritePool == nil {
		return nil
	}
	_, err := d.WritePool.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)")
	return err
}

// TruncateAndClose 先关闭只读连接池释放 WAL 读快照，再执行 WAL 截断落盘，最后关闭写连接池，避免双连接池自锁超时。
func (d *DB) TruncateAndClose(ctx context.Context) error {
	if d == nil {
		return nil
	}
	var errs []error
	if d.ReadPool != nil && d.ReadPool != d.WritePool {
		if err := d.ReadPool.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if d.Dialect == DialectSQLite && d.WritePool != nil {
		if _, err := d.WritePool.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
			errs = append(errs, err)
		}
	}
	if d.WritePool != nil {
		if err := d.WritePool.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Close 执行安全关闭连接池（建议停机时先调用 WALTruncate）。
func (d *DB) Close() error {
	if d == nil {
		return nil
	}
	var errs []error
	if d.ReadPool != nil && d.ReadPool != d.WritePool {
		if err := d.ReadPool.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if d.WritePool != nil {
		if err := d.WritePool.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Rebind 将 SQL 中的 ? 占位符按方言转换（PostgreSQL 转为 $1, $2...；SQLite 原样返回），自动跳过单引号字面量。
func (d *DB) Rebind(query string) string {
	return RebindForDialect(d.Dialect, query)
}

// RebindForDialect 纯函数版方言占位符重绑（便于单测与无句柄场景调用）。
func RebindForDialect(dialect Dialect, query string) string {
	if dialect != DialectPostgres {
		return query
	}
	var b strings.Builder
	b.Grow(len(query) + 16)
	argIdx := 1
	inQuote := false
	for i := 0; i < len(query); i++ {
		ch := query[i]
		if ch == '\'' {
			b.WriteByte(ch)
			if inQuote && i+1 < len(query) && query[i+1] == '\'' {
				b.WriteByte('\'')
				i++
				continue
			}
			inQuote = !inQuote
			continue
		}
		if ch == '?' && !inQuote {
			b.WriteByte('$')
			b.WriteString(strconv.Itoa(argIdx))
			argIdx++
			continue
		}
		b.WriteByte(ch)
	}
	return b.String()
}

// Exec 在写连接池上执行写语句，并自动失效受影响的高频小表内存缓存。
func (d *DB) Exec(ctx context.Context, query string, args ...any) (sql.Result, error) {
	res, err := d.WritePool.ExecContext(ctx, d.Rebind(query), args...)
	if err == nil {
		d.invalidateSmallTableCaches(query)
	}
	return res, err
}

// Query 在只读连接池上执行并发读查询。
func (d *DB) Query(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	return d.ReadPool.QueryContext(ctx, d.Rebind(query), args...)
}

// QueryRow 在只读连接池上执行单行查询。
func (d *DB) QueryRow(ctx context.Context, query string, args ...any) *sql.Row {
	return d.ReadPool.QueryRowContext(ctx, d.Rebind(query), args...)
}

// QueryRowWrite 在写连接池上执行带 RETURNING 的写查询，并自动失效受影响的小表缓存。
func (d *DB) QueryRowWrite(ctx context.Context, query string, args ...any) *sql.Row {
	d.invalidateSmallTableCaches(query)
	return d.WritePool.QueryRowContext(ctx, d.Rebind(query), args...)
}

// Tx 封装带方言自动重绑的写事务句柄。
type Tx struct {
	dialect       Dialect
	raw           *sql.Tx
	db            *DB
	touchedTables []string
}

func (t *Tx) Exec(ctx context.Context, query string, args ...any) (sql.Result, error) {
	res, err := t.raw.ExecContext(ctx, t.db.Rebind(query), args...)
	if err == nil {
		t.touchedTables = append(t.touchedTables, query)
	}
	return res, err
}

func (t *Tx) Query(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	return t.raw.QueryContext(ctx, t.db.Rebind(query), args...)
}

func (t *Tx) QueryRow(ctx context.Context, query string, args ...any) *sql.Row {
	return t.raw.QueryRowContext(ctx, t.db.Rebind(query), args...)
}

// WithTx 在写连接池上执行原子事务（成功 Commit，报错或 panic 自动 Rollback）。
func (d *DB) WithTx(ctx context.Context, fn func(tx *Tx) error) error {
	rawTx, err := d.WritePool.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_ = rawTx.Rollback()
		}
	}()
	wrapped := &Tx{dialect: d.Dialect, raw: rawTx, db: d}
	if err := fn(wrapped); err != nil {
		return err
	}
	if err := rawTx.Commit(); err != nil {
		return err
	}
	committed = true
	for _, q := range wrapped.touchedTables {
		d.invalidateSmallTableCaches(q)
	}
	return nil
}
