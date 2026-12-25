package main

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newTestServer builds the full handler exactly as main does, over a DB
// that fails every query (routing is what is under test). The environment
// deliberately still carries variables D-50 retired: 本番の .env に古い値が
// 残っていても起動できること。
func newTestServer(t *testing.T) (handler http.Handler, adminToken string) {
	t.Helper()
	const (
		secret = "server-route-test-secret-0123456789abcdef"
		admin  = "admin@example.com"
	)
	booksDir := filepath.Join(t.TempDir(), "books")
	for key, value := range map[string]string{
		"JWT_SECRET":           secret,
		"ADMIN_USER":           admin,
		"CORS_ALLOWED_ORIGINS": "http://localhost:3000",
		// 廃止済み(D-50)。読まれないこと。
		"PRIVATE_FEED_ADDR":     "0.0.0.0:0",
		"FEED_PRIVATE_BASE_URL": "http://private.example.com",
		"BOOKS_DIR":             booksDir,
		"QUIZ_LADDER_DAYS":      "not-a-ladder",
	} {
		t.Setenv(key, value)
	}

	database, _, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = database.Close() })

	components := setupServer(slog.New(slog.NewTextHandler(io.Discard, nil)), database, "test")

	_, err = os.Stat(booksDir)
	assert.ErrorIs(t, err, os.ErrNotExist, "BOOKS_DIR must no longer be created")

	signed, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"sub": admin, "role": "admin", "exp": time.Now().Add(time.Hour).Unix(),
	}).SignedString([]byte(secret))
	require.NoError(t, err)
	return components.Handler, signed
}

// TestRoutes_RemovedByD50 pins that the private feed, the book API and the
// learning API are gone. The requests carry a valid admin JWT: without one
// the catch-all answers 401 for any path, registered or not.
func TestRoutes_RemovedByD50(t *testing.T) {
	handler, token := newTestServer(t)
	do := func(method, path string) int {
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Code
	}

	removed := []struct{ method, path string }{
		{http.MethodGet, "/private/feed.xml"},
		{http.MethodGet, "/private/artwork.jpg"},
		{http.MethodGet, "/private/artwork/x.jpg"},
		{http.MethodGet, "/private/episodes/1.mp3"},
		{http.MethodGet, "/private/books/a.pdf"},
		{http.MethodGet, "/books"},
		{http.MethodPost, "/books"},
		{http.MethodDelete, "/books/a.pdf"},
		{http.MethodGet, "/learning/reviews/pending"},
		{http.MethodPost, "/learning/reviews/1/grade"},
		{http.MethodGet, "/learning/items"},
		{http.MethodPost, "/learning/items/1/retire"},
		{http.MethodGet, "/learning/books"},
		{http.MethodPost, "/learning/books/1/activate"},
		{http.MethodPost, "/learning/books/1/deactivate"},
	}
	for _, r := range removed {
		t.Run("removed "+r.method+" "+r.path, func(t *testing.T) {
			assert.Equal(t, http.StatusNotFound, do(r.method, r.path))
		})
	}

	// Positive control: the surviving admin routes still resolve (500 =
	// the handler ran and hit the failing DB).
	for _, path := range []string{"/sources", "/articles", "/subscribers", "/access-logs", "/viewers"} {
		t.Run("kept GET "+path, func(t *testing.T) {
			assert.Equal(t, http.StatusInternalServerError, do(http.MethodGet, path))
		})
	}
	assert.Equal(t, http.StatusOK, do(http.MethodGet, "/auth/me"))
}
