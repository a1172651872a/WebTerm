package main

import (
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func fixtureDatabase(t *testing.T, directory string) *sql.DB {
	t.Helper()
	address := os.Getenv("WEBTERM_TEST_POSTGRES")
	if address == "" {
		db, err := sql.Open("sqlite", filepath.Join(directory, "test.db"))
		if err != nil {
			t.Fatal(err)
		}
		db.SetMaxOpenConns(1)
		return db
	}
	base, err := sql.Open("webterm-postgres", address)
	if err != nil {
		t.Fatal(err)
	}
	schema := "qa_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err = base.Exec("CREATE SCHEMA " + schema); err != nil {
		base.Close()
		t.Fatal(err)
	}
	u, err := url.Parse(address)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	db, err := sql.Open("webterm-postgres", u.String())
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(8)
	t.Cleanup(func() { db.Close(); _, _ = base.Exec("DROP SCHEMA " + schema + " CASCADE"); base.Close() })
	return db
}

func TestPostgresDialectKeepsValuesBound(t *testing.T) {
	q := postgresSQL("INSERT OR IGNORE INTO settings(key,value) VALUES(?, 'does ? not bind')")
	if q != "INSERT INTO settings(key,value) VALUES($1, 'does ? not bind') ON CONFLICT DO NOTHING" {
		t.Fatal(q)
	}
	q = postgresSQL("INSERT INTO ai_usage(user_id,period,used) VALUES(?,?,?) ON CONFLICT(user_id,period) DO UPDATE SET used=used+excluded.used")
	if !strings.Contains(q, "used=ai_usage.used+excluded.used") {
		t.Fatal(q)
	}
	q = postgresSQL("CREATE TABLE x(seq INTEGER PRIMARY KEY AUTOINCREMENT, data BLOB, at INTEGER)")
	if !strings.Contains(q, "BIGSERIAL PRIMARY KEY") || !strings.Contains(q, "data BYTEA") || !strings.Contains(q, "at BIGINT") {
		t.Fatal(q)
	}
}
