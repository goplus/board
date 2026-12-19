package main

import (
	"net/http/httptest"
	"strings"
	"testing"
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
