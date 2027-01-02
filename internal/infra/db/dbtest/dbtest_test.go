package dbtest

import (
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
		{name: "localhost", dsn: "postgres://u:s3cret@localhost:55432/pulse_test?sslmode=disable"},
		{name: "IPv4 loopback", dsn: "postgres://u:s3cret@127.0.0.1/pulse_test"},
		{name: "IPv6 loopback", dsn: "postgres://u:s3cret@[::1]:5432/pulse_test"},
		{name: "keyword form", dsn: "host=localhost user=u password=s3cret dbname=pulse_test"},
		{name: "remote host", dsn: "postgres://u:s3cret@db.invalid/pulse_test", want: errHost},
		{name: "private address", dsn: "postgres://u:s3cret@192.0.2.1/pulse_test", want: errHost},
		{name: "localhost as a prefix only", dsn: "postgres://u:s3cret@localhost.db.invalid/pulse_test", want: errHost},
		{name: "remote host among several", dsn: "postgres://u:s3cret@localhost,db.invalid/pulse_test", want: errHost},
		{name: "host overridden by the query", dsn: "postgres://u:s3cret@localhost/pulse_test?host=db.invalid", want: errHost},
		{name: "host from PGHOST", dsn: "postgres:///pulse_test?user=u", pgHost: "db.invalid", want: errHost},
		{name: "unix socket", dsn: "host=/var/run/postgresql user=u dbname=pulse_test", want: errHost},
		{name: "production name through a port forward", dsn: "postgres://u:s3cret@localhost:5433/catchup-feed", want: errDBName},
		{name: "no database name", dsn: "postgres://u_test:s3cret@localhost", want: errDBName},
		{name: "database overridden by the query", dsn: "postgres://u:s3cret@localhost/pulse_test?dbname=catchup-feed", want: errDBName},
		{name: "unparsable", dsn: "postgres://u:s3cret@db.invalid:port/pulse_test", want: errParse},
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
			assert.NotContains(t, err.Error(), "s3cret")
			assert.NotContains(t, err.Error(), "db.invalid")
		})
	}
}

// haltTB records how target stopped the test instead of stopping this one.
type haltTB struct {
	testing.TB
	halted string
}

func (h *haltTB) Helper()      {}
func (h *haltTB) Skip(...any)  { h.halted = "skip"; panic(h) }
func (h *haltTB) Fatal(...any) { h.halted = "fatal"; panic(h) }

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
