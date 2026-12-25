package main

import (
	"crypto/rand"
	"database/sql"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/lib/pq"
)

func testDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("BOARD_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set BOARD_TEST_DATABASE_URL for PostgreSQL tests")
	}
	name := "board_test_" + strings.ToLower(rand.Text())
	cfg, err := pq.NewConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Runtime == nil {
		cfg.Runtime = make(map[string]string)
	}
	cfg.Runtime["search_path"] = name
	connector, err := pq.NewConnectorConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	db := sql.OpenDB(connector)
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec("CREATE SCHEMA " + name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := db.Exec("DROP SCHEMA " + name + " CASCADE"); err != nil {
			t.Error(err)
		}
	})
	if _, err := db.Exec(schema); err != nil {
		t.Fatal(err)
	}
	return db
}

func testToken(t *testing.T, s *service, id string, g grant) string {
	t.Helper()
	if g.Rewrite == "" {
		g.Rewrite = "none"
	}
	if _, err := s.db.Exec(`INSERT INTO board_datasets(id,owner_id,title,unit,series) VALUES ($1,42,$1,'ms','{a,b}') ON CONFLICT DO NOTHING`, id); err != nil {
		t.Fatal(err)
	}
	tok, err := s.issue(t.Context(), 42, id, "tests", g, 1)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func TestOrigin(t *testing.T) {
	for _, s := range []string{"https://board.example.org", "http://127.0.0.1:8080", "http://[::1]:8080", "http://localhost:9000"} {
		if !validOrigin(s) {
			t.Errorf("rejected %s", s)
		}
	}
	for _, s := range []string{"", "http://board.example.org", "https://user@board.example.org", "https://board.example.org/path", "https://board.example.org?x=y", "http://localhost.example.com", "https://host#fragment"} {
		if validOrigin(s) {
			t.Errorf("accepted %s", s)
		}
	}
}

func TestPreviewEmbedOrigin(t *testing.T) {
	for _, base := range []string{"https://charts.example.org:8443", ""} {
		h := (&service{baseURL: base}).handler()
		r := httptest.NewRequest("GET", "http://internal.test/?dataset=shop.latency&limit=50", nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		body := w.Body.String()
		if w.Code != 200 || !strings.Contains(body, `<pre data-base="`+base+`">`) ||
			!strings.Contains(body, "code.dataset.base || location.origin") {
			t.Errorf("preview did not supply the public embed origin %q", base)
		}
		if !strings.Contains(body, `<script src="/widget.js">`) || !strings.Contains(body, `fetch("/v1/datasets/"`) {
			t.Error("preview should load its own widget and measurements from the current host")
		}
	}
}

func TestInvalidDatabaseURLRedacted(t *testing.T) {
	t.Setenv("BOARD_BASE_URL", "https://board.release.example")
	t.Setenv("BOARD_TOKEN_KEY", strings.Repeat("12", 32))
	t.Setenv("BOARD_GITHUB_CLIENT_ID", "temporary")
	t.Setenv("BOARD_GITHUB_CLIENT_SECRET", "temporary")
	for _, dsn := range []string{
		"postgres://qa:FAKE_SENTINEL@127.0.0.1:badport/board",
		"postgres://qa:FAKE_SENTINEL%xx@127.0.0.1:41999/board",
	} {
		t.Setenv("BOARD_DATABASE_URL", dsn)
		err := run()
		if err == nil || !strings.Contains(err.Error(), "BOARD_DATABASE_URL") || strings.Contains(err.Error(), "FAKE_SENTINEL") {
			t.Fatal("expected redacted config error")
		}
	}
}
