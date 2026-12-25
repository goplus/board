package main

import (
	"context"
	"database/sql"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestDatasetCredentials(t *testing.T) {
	s := &service{db: testDB(t), key: []byte("original signing key")}
	tok := testToken(t, s, "demo", grant{Insert: true})
	h := s.handler()
	const body = `{"points":[{"x":"build-1","y":[1,2]}]}`
	checkAPI(t, h, "POST", endpoint, tok, body, 204)
	for _, raw := range []string{"bd_", tokenID(tok), tok[:len(tok)-1], tok + "x", strings.Replace(tok, "bd_", "xx_", 1)} {
		checkAPI(t, h, "POST", endpoint, raw, body, 401)
	}
	modified := []byte(tok)
	modified[len(modified)-2] ^= 1
	checkAPI(t, h, "POST", endpoint, string(modified), body, 401)
	duplicate := httptest.NewRequest("POST", endpoint, strings.NewReader(body))
	duplicate.Header.Add("Authorization", "Bearer "+tok)
	duplicate.Header.Add("Authorization", "Bearer "+tok)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, duplicate)
	if w.Code != 401 {
		t.Fatalf("ambiguous Authorization header returned %d", w.Code)
	}
	changed := &service{db: s.db, key: []byte("different signing key")}
	checkAPI(t, changed.handler(), "POST", endpoint, tok, body, 401)
	restarted := &service{db: s.db, key: s.key}
	checkAPI(t, restarted.handler(), "POST", endpoint, tok, body, 204)
	if len(getPoints(t, restarted.handler(), "")) != 1 {
		t.Fatal("unexpected point count after retry")
	}
}

func TestAdminOrigin(t *testing.T) {
	s := &service{auth: &githubAuth{baseURL: "https://board.example.org"}}
	h := s.handler()
	r := httptest.NewRequest("POST", "https://board.example.org/admin/datasets", nil)
	r.Header.Set("Origin", "https://other.example.org")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatalf("cross-origin admin form returned %d", w.Code)
	}
}

func TestIssueDuringOwnerHandover(t *testing.T) {
	db := testDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	s := &service{db: db, key: []byte("unit-test")}
	testToken(t, s, "handover", grant{Insert: true})
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var owner int
	if err = tx.QueryRowContext(ctx, "SELECT owner_id FROM board_datasets WHERE id='handover' FOR UPDATE").Scan(&owner); err != nil || owner != 42 {
		t.Fatalf("owner = %d, want 42, error = %v", owner, err)
	}
	_, err = tx.ExecContext(ctx, "UPDATE board_tokens SET revoked_at=clock_timestamp() WHERE dataset_id='handover' AND revoked_at IS NULL")
	if err != nil {
		t.Fatal(err)
	}
	_, err = tx.ExecContext(ctx, "UPDATE board_datasets SET owner_id=101 WHERE id='handover' AND owner_id=42")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := s.issue(ctx, 42, "handover", "second", grant{Insert: true, Rewrite: "none"}, 1)
		done <- err
	}()
	// Wait for the issuer to reach the locked row before committing the transfer.
	const blocked = `
		SELECT EXISTS (
			SELECT 1 FROM pg_locks
			WHERE NOT granted AND pg_backend_pid() = ANY(pg_blocking_pids(pid))
		)`
	var waiting bool
	for !waiting {
		if err = tx.QueryRowContext(ctx, blocked).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if !waiting {
			select {
			case err := <-done:
				t.Fatalf("issuance finished before handover committed: %v", err)
			case <-time.After(5 * time.Millisecond):
			}
		}
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	issuedErr := <-done
	var total int
	if err = db.QueryRowContext(ctx, "SELECT count(*) FROM board_tokens WHERE dataset_id='handover' AND revoked_at IS NULL").Scan(&total); err != nil {
		t.Fatal(err)
	}
	reloadErr := (&adminPage{identity: identity{ID: 42}}).load(ctx, db, "handover")
	if issuedErr != sql.ErrNoRows || reloadErr != sql.ErrNoRows || total != 0 {
		t.Fatalf("handover: issue error = %v, previous owner reload error = %v, active tokens = %d", issuedErr, reloadErr, total)
	}
}
