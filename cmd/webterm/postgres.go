package main

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

// The existing queries use SQLite placeholders. This adapter keeps their
// parameter values bound by database/sql while translating the small SQL
// dialect differences at the driver boundary.
type postgresDriver struct{}
type postgresConnector struct {
	inner driver.Connector
	owner *postgresDriver
}
type postgresConn struct{ driver.Conn }

func init() { sql.Register("webterm-postgres", &postgresDriver{}) }
func (d *postgresDriver) Open(name string) (driver.Conn, error) {
	c, err := d.OpenConnector(name)
	if err != nil {
		return nil, err
	}
	return c.Connect(context.Background())
}
func (d *postgresDriver) OpenConnector(name string) (driver.Connector, error) {
	config, err := pgx.ParseConfig(name)
	if err != nil {
		return nil, fmt.Errorf("PostgreSQL 连接配置无效")
	}
	config.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	return &postgresConnector{inner: stdlib.GetConnector(*config), owner: d}, nil
}
func (c *postgresConnector) Driver() driver.Driver { return c.owner }
func (c *postgresConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.inner.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &postgresConn{Conn: conn}, nil
}
func (c *postgresConn) CheckNamedValue(v *driver.NamedValue) error {
	if value, ok := v.Value.(bool); ok {
		if value {
			v.Value = int64(1)
		} else {
			v.Value = int64(0)
		}
	}
	if check, ok := c.Conn.(driver.NamedValueChecker); ok {
		return check.CheckNamedValue(v)
	}
	return driver.ErrSkip
}
func (c *postgresConn) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	// SQLite-only connection pragmas are configuration no-ops for PostgreSQL.
	// Keep this tolerant because tests and older integrations may issue more
	// than one pragma in a single Exec call.
	if strings.HasPrefix(strings.TrimSpace(strings.ToUpper(q)), "PRAGMA ") {
		return driver.RowsAffected(0), nil
	}
	return c.Conn.(driver.ExecerContext).ExecContext(ctx, postgresSQL(q), args)
}
func (c *postgresConn) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, postgresSQL(q), args)
}
func (c *postgresConn) Prepare(q string) (driver.Stmt, error) { return c.Conn.Prepare(postgresSQL(q)) }
func (c *postgresConn) PrepareContext(ctx context.Context, q string) (driver.Stmt, error) {
	return c.Conn.(driver.ConnPrepareContext).PrepareContext(ctx, postgresSQL(q))
}
func (c *postgresConn) Ping(ctx context.Context) error { return c.Conn.(driver.Pinger).Ping(ctx) }
func (c *postgresConn) ResetSession(ctx context.Context) error {
	return c.Conn.(driver.SessionResetter).ResetSession(ctx)
}
func (c *postgresConn) IsValid() bool {
	if valid, ok := c.Conn.(driver.Validator); ok {
		return valid.IsValid()
	}
	return true
}
func (c *postgresConn) Begin() (driver.Tx, error) {
	return c.BeginTx(context.Background(), driver.TxOptions{})
}
func (c *postgresConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	tx, err := c.Conn.(driver.ConnBeginTx).BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	// Serializes quota reservation and audit-chain appends across workers.
	if !opts.ReadOnly {
		if _, err = c.Conn.(driver.ExecerContext).ExecContext(ctx, "SELECT pg_advisory_xact_lock(86170401)", nil); err != nil {
			tx.Rollback()
			return nil, err
		}
	}
	return tx, nil
}

var pragmaInfoPattern = regexp.MustCompile(`(?i)pragma_table_info\(\s*('[a-z_]+'|\?)\s*\)`)
var settingsTextPattern = regexp.MustCompile(`(?i)CAST\(value AS TEXT\)`)
var insertTablePattern = regexp.MustCompile(`(?i)INSERT INTO\s+([a-z_]+)`)
var conflictSelfPattern = regexp.MustCompile(`\b([a-z_]+)\s*=\s*([a-z_]+)\s*\+`)
var conflictMinMaxPattern = regexp.MustCompile(`(?i)\b(MIN|MAX)\(([a-z_]+),excluded\.([a-z_]+)\)`)
var scalarMinMaxPattern = regexp.MustCompile(`(?i)\b(MAX|MIN)\(\s*([^,()]+)\s*,\s*([^()]+)\)`)

func postgresSQL(query string) string {
	query = pragmaInfoPattern.ReplaceAllString(query, "(SELECT column_name AS name FROM information_schema.columns WHERE table_schema=current_schema() AND table_name=$1) AS table_info")
	query = settingsTextPattern.ReplaceAllString(query, "convert_from(value,'UTF8')")
	if strings.HasPrefix(strings.TrimSpace(strings.ToUpper(query)), "CREATE ") || strings.HasPrefix(strings.TrimSpace(strings.ToUpper(query)), "ALTER ") {
		query = strings.ReplaceAll(query, "INTEGER PRIMARY KEY AUTOINCREMENT", "BIGSERIAL PRIMARY KEY")
		query = regexp.MustCompile(`\bINTEGER\b`).ReplaceAllString(query, "BIGINT")
		query = regexp.MustCompile(`\bBLOB\b`).ReplaceAllString(query, "BYTEA")
		query = regexp.MustCompile(`\bREAL\b`).ReplaceAllString(query, "DOUBLE PRECISION")
	}
	ignore := strings.Contains(query, "INSERT OR IGNORE")
	query = strings.ReplaceAll(query, "INSERT OR IGNORE", "INSERT")
	if ignore {
		query = strings.TrimSuffix(strings.TrimSpace(query), ";") + " ON CONFLICT DO NOTHING"
	}
	if pos := strings.Index(strings.ToUpper(query), "DO UPDATE SET"); pos >= 0 {
		if match := insertTablePattern.FindStringSubmatch(query); len(match) == 2 {
			prefix, update := query[:pos], query[pos:]
			update = conflictSelfPattern.ReplaceAllStringFunc(update, func(value string) string {
				m := conflictSelfPattern.FindStringSubmatch(value)
				if m[1] == m[2] {
					return m[1] + "=" + match[1] + "." + m[2] + "+"
				}
				return value
			})
			update = conflictMinMaxPattern.ReplaceAllStringFunc(update, func(value string) string {
				m := conflictMinMaxPattern.FindStringSubmatch(value)
				name := "LEAST"
				if strings.EqualFold(m[1], "MAX") {
					name = "GREATEST"
				}
				return name + "(" + match[1] + "." + m[2] + ",excluded." + m[3] + ")"
			})
			query = prefix + update
		}
	}
	query = scalarMinMaxPattern.ReplaceAllStringFunc(query, func(value string) string {
		m := scalarMinMaxPattern.FindStringSubmatch(value)
		fn := "GREATEST"
		if strings.EqualFold(m[1], "MIN") {
			fn = "LEAST"
		}
		return fn + "(" + strings.TrimSpace(m[2]) + "," + strings.TrimSpace(m[3]) + ")"
	})
	var out strings.Builder
	parameter := 0
	quoted := byte(0)
	for i := 0; i < len(query); i++ {
		b := query[i]
		if quoted != 0 {
			out.WriteByte(b)
			if b == quoted {
				if i+1 < len(query) && query[i+1] == quoted {
					i++
					out.WriteByte(query[i])
				} else {
					quoted = 0
				}
			}
			continue
		}
		if b == '\'' || b == '"' {
			quoted = b
			out.WriteByte(b)
		} else if b == '?' {
			parameter++
			fmt.Fprintf(&out, "$%d", parameter)
		} else {
			out.WriteByte(b)
		}
	}
	return out.String()
}

func openDatabase(directory string) (*sql.DB, error) {
	url := env("WEBTERM_DATABASE_URL", "")
	if url == "" {
		db, err := sql.Open("sqlite", filepath.Join(directory, "webterm.db"))
		if err != nil {
			return nil, err
		}
		db.SetMaxOpenConns(1)
		if _, err = db.Exec("PRAGMA journal_mode=WAL; PRAGMA busy_timeout=5000; PRAGMA foreign_keys=ON"); err != nil {
			db.Close()
			return nil, err
		}
		return db, nil
	}
	db, err := sql.Open("webterm-postgres", url)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(16)
	db.SetMaxIdleConns(4)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err = db.PingContext(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("无法连接 PostgreSQL，请检查数据库地址、认证与 TLS 配置")
	}
	return db, nil
}

func isPostgres(db *sql.DB) bool { _, ok := db.Driver().(*postgresDriver); return ok }

// Hold the startup lock on a dedicated connection while migrations use the
// normal pool. Both session brokers and web workers can start concurrently.
func databaseStartupLock(db *sql.DB) (func(), error) {
	if !isPostgres(db) {
		return func() {}, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	if _, err = conn.ExecContext(ctx, "SELECT pg_advisory_lock(86170402)"); err != nil {
		conn.Close()
		return nil, err
	}
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := conn.ExecContext(ctx, "SELECT pg_advisory_unlock(86170402)"); err != nil {
			// Never return a connection with a surviving session lock to the pool.
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		}
		_ = conn.Close()
	}, nil
}
