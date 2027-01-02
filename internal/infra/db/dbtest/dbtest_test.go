package dbtest

import (
	"fmt"
	"net"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParse(t *testing.T) {
	// 手元の環境変数に結果を左右させない。
	for _, name := range []string{"PGHOST", "PGDATABASE", "PGUSER", "PGSERVICE", "PGSSLMODE"} {
		t.Setenv(name, "")
	}
	tests := []struct {
		name   string
		dsn    string
		pgHost string
		want   error
	}{
		{name: "localhost", dsn: "postgres://u@localhost:55432/pulse_test?sslmode=disable"},
		{name: "IPv4 loopback", dsn: "postgres://u@127.0.0.1/pulse_test"},
		{name: "IPv6 loopback", dsn: "postgres://u@[::1]:5432/pulse_test"},
		{name: "keyword form", dsn: "host=localhost user=u dbname=pulse_test"},
		{name: "remote host", dsn: "postgres://u@db.invalid/pulse_test", want: errHost},
		{name: "private address", dsn: "postgres://u@192.0.2.1/pulse_test", want: errHost},
		{name: "localhost as a prefix only", dsn: "postgres://u@localhost.db.invalid/pulse_test", want: errHost},
		{name: "remote host among several", dsn: "postgres://u@localhost,db.invalid/pulse_test", want: errHost},
		{name: "host overridden by the query", dsn: "postgres://u@localhost/pulse_test?host=db.invalid", want: errHost},
		{name: "host from PGHOST", dsn: "postgres:///pulse_test?user=u", pgHost: "db.invalid", want: errHost},
		{name: "unix socket", dsn: "host=/var/run/postgresql user=u dbname=pulse_test", want: errHost},
		{name: "production name through a port forward", dsn: "postgres://u@localhost:5433/catchup-feed", want: errDBName},
		{name: "no database name", dsn: "postgres://u_test@localhost", want: errDBName},
		{name: "database overridden by the query", dsn: "postgres://u@localhost/pulse_test?dbname=catchup-feed", want: errDBName},
		{name: "unparsable", dsn: "postgres://u@db.invalid:port/pulse_test", want: errParse},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("PGHOST", tt.pgHost)
			cfg, err := parse(tt.dsn)
			if tt.want == nil {
				require.NoError(t, err)
				assert.Equal(t, "pulse_test", cfg.Database)
				return
			}
			require.ErrorIs(t, err, tt.want)
			assert.NotContains(t, err.Error(), tt.dsn)
			assert.NotContains(t, err.Error(), "db.invalid")
		})
	}
}

// haltTB records how the helper stopped the test instead of stopping this one.
type haltTB struct {
	testing.TB
	halted string
	reason any
}

func (h *haltTB) halt(how string, reason any) {
	h.halted, h.reason = how, reason
	panic(h)
}

func (h *haltTB) Helper()                   {}
func (h *haltTB) Skip(args ...any)          { h.halt("skip", args[0]) }
func (h *haltTB) Fatal(args ...any)         { h.halt("fatal", args[0]) }
func (h *haltTB) Fatalf(f string, a ...any) { h.halt("fatal", fmt.Errorf(f, a...)) }

func TestURL_Unset(t *testing.T) {
	for ci, want := range map[string]string{"": "skip", "false": "skip", "true": "fatal", "1": "fatal"} {
		t.Run("CI="+ci, func(t *testing.T) {
			t.Setenv(envName, "")
			t.Setenv("CI", ci)
			tb := &haltTB{TB: t}
			assert.Panics(t, func() { URL(tb) })
			assert.Equal(t, want, tb.halted)
		})
	}
}

// TestRejectedBeforeConnecting pins that URL and Open go through parse. The
// reason must be the check's own error: a connection failure would mean that
// the target had already been dialed.
func TestRejectedBeforeConnecting(t *testing.T) {
	// A port nothing listens on, so that even with the check broken this test
	// cannot reach a real database (a port forward to production, say).
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	port := l.Addr().(*net.TCPAddr).Port
	require.NoError(t, l.Close())

	targets := []struct {
		name, dsn string
		want      error
	}{
		{"remote host", "postgres://u@db.invalid/pulse_test", errHost},
		{"production database name", fmt.Sprintf("postgres://u@localhost:%d/catchup-feed", port), errDBName},
	}
	entries := map[string]func(testing.TB){
		"URL":  func(tb testing.TB) { URL(tb) },
		"Open": func(tb testing.TB) { Open(tb) },
	}
	for _, tt := range targets {
		for name, call := range entries {
			t.Run(name+"/"+tt.name, func(t *testing.T) {
				t.Setenv(envName, tt.dsn)
				tb := &haltTB{TB: t}
				assert.Panics(t, func() { call(tb) }, "must stop the test")
				assert.Equal(t, "fatal", tb.halted)
				assert.Equal(t, tt.want, tb.reason)
			})
		}
	}
}
