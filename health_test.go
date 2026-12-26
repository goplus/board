package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func checkProbe(t *testing.T, h http.Handler, ctx context.Context, path string, status int, body string) {
	t.Helper()
	r := httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != status || (ctx.Err() == nil && w.Body.String() != body) || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%s: got %d %q, cache control %q", path, w.Code, w.Body, w.Header().Get("Cache-Control"))
	}
}

func TestHealthProbes(t *testing.T) {
	h := (&service{}).handler()
	checkProbe(t, h, t.Context(), "/healthz", 200, "ok\n")
	checkProbe(t, h, t.Context(), "/readyz", 503, "not ready\n")
	for _, path := range []string{"/healthz", "/readyz"} {
		if w := callAPI(h, "POST", path, "", ""); w.Code != http.StatusMethodNotAllowed {
			t.Errorf("POST %s: got %d", path, w.Code)
		}
	}
}

func TestDatabaseReadiness(t *testing.T) {
	db := testDB(t)
	h := (&service{db: db}).handler()
	checkProbe(t, h, t.Context(), "/readyz", 200, "ok\n")

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	checkProbe(t, h, ctx, "/readyz", 503, "not ready\n")
	checkProbe(t, h, t.Context(), "/readyz", 200, "ok\n")

	// Exhaust the pool so the readiness check must obey its own deadline.
	db.SetMaxOpenConns(1)
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	checkProbe(t, h, t.Context(), "/healthz", 200, "ok\n")
	deadline, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	checkProbe(t, h, deadline, "/readyz", 503, "not ready\n")
	if deadline.Err() != nil {
		t.Fatal("readiness did not enforce its own deadline")
	}
}
