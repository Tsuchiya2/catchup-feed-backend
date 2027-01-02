// Package dbtest is the single entry point for tests that need a real
// PostgreSQL. Only _test.go files import it.
//
// These tests create tables and rewrite rows, so the target must be a
// throwaway server: TEST_DATABASE_URL is accepted only when it points at a
// loopback host and a database named *_test. Anything else fails before a
// connection is attempted. Loopback alone is not enough, because a port
// forward can put the production database on localhost.
package dbtest

import (
	"crypto/rand"
	"database/sql"
	"errors"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

const envName = "TEST_DATABASE_URL"

// These three errors, returned when the target is rejected, never include any
// part of the connection string: the repository is public, and so are its CI
// logs. This does not cover a connection that fails after the check passed;
// that error comes from pgx and names the host, user and database.
var (
	errParse  = errors.New(envName + " を解釈できません(内容は表示しません)")
	errHost   = errors.New(envName + " の接続先がループバック(localhost / 127.0.0.1 / ::1)ではありません。統合テストは使い捨ての PostgreSQL でだけ実行できます")
	errDBName = errors.New(envName + " の DB 名が _test で終わっていません。統合テストは使い捨ての PostgreSQL でだけ実行できます")
)

// URL returns TEST_DATABASE_URL after checking that it is a test target.
// When it is unset the test is skipped, except under CI, where it fails: a
// silent skip is how these tests went unexecuted in CI before.
func URL(t testing.TB) string {
	t.Helper()
	dsn, _ := target(t)
	return dsn
}

// Open creates an empty database for this test alone and returns a pool
// connected to it. The database is dropped when the test ends. `go test`
// runs packages in parallel, and the tests drop columns, swap constraints
// and count whole tables, so they cannot share one.
func Open(t testing.TB) *sql.DB {
	t.Helper()
	_, cfg := target(t)

	admin := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { _ = admin.Close() })

	own := cfg.Copy()
	own.Database = "dbtest_" + strings.ToLower(rand.Text())
	name := pgx.Identifier{own.Database}.Sanitize()
	// template0 accepts no connections, so parallel CREATE DATABASEs cannot
	// fail on a busy template.
	if _, err := admin.Exec(`CREATE DATABASE ` + name + ` TEMPLATE template0`); err != nil {
		t.Fatalf("create the test's database: %v", err)
	}

	conn := stdlib.OpenDB(*own)
	t.Cleanup(func() {
		_ = conn.Close()
		if _, err := admin.Exec(`DROP DATABASE ` + name + ` WITH (FORCE)`); err != nil {
			t.Errorf("drop the test's database: %v", err)
		}
	})
	if err := conn.Ping(); err != nil {
		t.Fatalf("connect to the test's database: %v", err)
	}
	return conn
}

func target(t testing.TB) (string, *pgx.ConnConfig) {
	t.Helper()
	dsn := os.Getenv(envName)
	if dsn == "" {
		if ci, _ := strconv.ParseBool(os.Getenv("CI")); ci {
			t.Fatal(envName + " が未設定です。CI では統合テストの SKIP を許しません")
		}
		t.Skip(envName + " not set; skipping real-postgres test")
	}
	cfg, err := parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	return dsn, cfg
}

// parse checks the values pgx would actually connect with, so a host or
// database filled in from PGHOST, PGDATABASE or a service file, and every
// host of a multi-host string, is covered too.
func parse(dsn string) (*pgx.ConnConfig, error) {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, errParse
	}
	if !isLoopback(cfg.Host) {
		return nil, errHost
	}
	for _, fb := range cfg.Fallbacks {
		if !isLoopback(fb.Host) {
			return nil, errHost
		}
	}
	if !strings.HasSuffix(cfg.Database, "_test") {
		return nil, errDBName
	}
	return cfg, nil
}

func isLoopback(host string) bool {
	return host == "localhost" || net.ParseIP(host).IsLoopback()
}
