package main

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type loginTest struct {
	*githubAuth
	mux  *http.ServeMux
	mode atomic.Value
}

func newLoginTest(t *testing.T) *loginTest {
	t.Helper()
	h := &loginTest{githubAuth: &githubAuth{
		clientID: "board", clientSecret: "private-secret", baseURL: "https://board.example",
		org: "myorg", team: "myteam",
	}, mux: http.NewServeMux()}
	h.mode.Store("active")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mode := h.mode.Load().(string)
		if r.URL.RawQuery != "" || r.Header.Get("Cookie") != "" {
			t.Error("unexpected query or cookie sent to GitHub")
		}
		if r.URL.Path == "/login/oauth/access_token" {
			verifier := r.PostFormValue("code_verifier")
			hash := sha256.Sum256([]byte(verifier))
			if r.Method != "POST" || r.Header.Get("Accept") != "application/json" ||
				r.PostFormValue("client_id") != "board" || r.PostFormValue("client_secret") != "private-secret" ||
				r.PostFormValue("redirect_uri") != "https://board.example/auth/github/callback" ||
				len(verifier) != 43 || r.PostFormValue("code") != base64.RawURLEncoding.EncodeToString(hash[:]) {
				t.Error("bad OAuth exchange or PKCE verifier")
			}
			if mode == "exchange-failed" {
				fmt.Fprint(w, `{"error":"bad_verification_code"}`)
				return
			}
			if mode == "sweep-during-login" {
				h.mu.Lock()
				h.sweeper.Stop()
				h.mu.Unlock()
				h.sweep()
			}
			fmt.Fprint(w, `{"access_token":"github-token","scope":"read:org","token_type":"bearer"}`)
			return
		}
		if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer github-token" ||
			r.Header.Get("X-GitHub-Api-Version") == "" {
			t.Error("missing GitHub authentication or API version")
		}

		login := "alice"
		if mode == "renamed" {
			login = "alicia"
		}
		switch r.URL.Path {
		case "/user":
			switch mode {
			case "invalid-token":
				http.Error(w, "github-token", 401)
			case "different-user":
				fmt.Fprint(w, `{"id":123,"login":"alice"}`)
			case "no-id":
				fmt.Fprint(w, `{"login":"alice"}`)
			default:
				fmt.Fprintf(w, `{"id":9007199254740993,"login":%q}`, login)
			}
		case "/orgs/myorg/teams/myteam/memberships/" + login:
			switch mode {
			case "pending":
				fmt.Fprint(w, `{"state":"pending"}`)
			case "left":
				http.NotFound(w, r)
			case "unavailable":
				http.Error(w, "github-token", 503)
			case "redirect":
				http.Redirect(w, r, "/unexpected", 307)
			default:
				fmt.Fprint(w, `{"state":"active"}`)
			}
		default:
			t.Errorf("unexpected GitHub request to %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(func() {
		upstream.Close()
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.sweeper != nil {
			h.sweeper.Stop()
		}
	})
	h.oauthBase, h.apiBase = upstream.URL, upstream.URL
	h.routes(h.mux)
	return h
}

func (h *loginTest) begin(t *testing.T) *http.Request {
	t.Helper()
	w := httptest.NewRecorder()
	h.mux.ServeHTTP(w, httptest.NewRequest("GET", "https://untrusted.example/auth/github", nil))
	target, err := w.Result().Location()
	if err != nil || w.Code != 302 || target.Scheme+"://"+target.Host+target.Path != h.oauthBase+"/login/oauth/authorize" {
		t.Fatalf("bad authorize redirect %v %v", target, err)
	}
	q := target.Query()
	if q.Get("client_id") != "board" || q.Get("scope") != "read:org" ||
		q.Get("redirect_uri") != "https://board.example/auth/github/callback" || len(q.Get("state")) != 43 ||
		q.Get("code_challenge_method") != "S256" || len(q.Get("code_challenge")) != 43 ||
		q.Has("code_verifier") || q.Has("client_secret") {
		t.Fatalf("unexpected OAuth parameters %v", q)
	}
	// The mock uses the challenge itself as the authorization code to
	// independently verify the PKCE exchange at the token endpoint.
	cb := httptest.NewRequest("GET", q.Get("redirect_uri")+"?code="+q.Get("code_challenge")+"&state="+q.Get("state"), nil)
	cb.AddCookie(authCookie(t, w, "__Host-board_oauth", loginTTL))
	return cb
}

func authCookie(t *testing.T, w *httptest.ResponseRecorder, name string, ttl time.Duration) *http.Cookie {
	t.Helper()
	for _, c := range w.Result().Cookies() {
		if c.Name == name && c.Path == "/" && c.Domain == "" && c.HttpOnly && c.Secure &&
			c.SameSite == http.SameSiteLaxMode && c.MaxAge == int(ttl/time.Second) {
			return c
		}
	}
	t.Fatalf("missing protected cookie %s", name)
	return nil
}

func (h *loginTest) login(t *testing.T) *http.Request {
	t.Helper()
	cb := h.begin(t)
	w := httptest.NewRecorder()
	h.mux.ServeHTTP(w, cb)
	if w.Code != 303 || w.Header().Get("Location") != "/admin" || strings.Contains(fmt.Sprint(w.Header()), "github-token") {
		t.Fatalf("bad callback %d %s", w.Code, w.Body)
	}
	authCookie(t, w, "__Host-board_oauth", -time.Second)
	req := httptest.NewRequest("GET", "/admin", nil)
	req.AddCookie(authCookie(t, w, "__Host-board_session", sessionTTL))
	w = httptest.NewRecorder()
	h.mux.ServeHTTP(w, cb)
	if w.Code != 400 {
		t.Error("replayed callback accepted")
	}
	return req
}

func TestGitHubLoginAndLogout(t *testing.T) {
	h := newLoginTest(t)
	h.mode.Store("sweep-during-login")
	r := h.login(t)
	w := httptest.NewRecorder()
	u, ok := h.current(w, r)
	if !ok || u.ID != 9007199254740993 || u.Login != "alice" || len(u.CSRF) != 43 || h.sweeper == nil {
		t.Fatal("missing identity, CSRF token or session cleanup")
	}
	h.mode.Store("renamed")
	if v, ok := h.current(w, r); !ok || v.ID != u.ID || v.Login != "alicia" || v.CSRF != u.CSRF {
		t.Error("rename should preserve ownership and CSRF token")
	}
	h.logout(w, r)
	authCookie(t, w, "__Host-board_session", -time.Second)
	if _, ok := h.current(httptest.NewRecorder(), r); ok {
		t.Error("replaying a logged-out session succeeded")
	}
}

func TestGitHubInvalidCallback(t *testing.T) {
	h := newLoginTest(t)
	for _, mode := range []string{"wrong-state", "missing-cookie", "duplicate-code", "denied", "expired"} {
		t.Run(mode, func(t *testing.T) {
			cb := h.begin(t)
			switch mode {
			case "wrong-state":
				cb.URL.RawQuery += "x"
			case "missing-cookie":
				cb.Header.Del("Cookie")
			case "duplicate-code":
				cb.URL.RawQuery += "&code=other"
			case "denied":
				cb.URL.RawQuery += "&error=access_denied"
			case "expired":
				h.mu.Lock()
				key := h.cookie(cb, "oauth")
				a := h.pending[key]
				a.expires = time.Now()
				h.pending[key] = a
				h.mu.Unlock()
			}
			w := httptest.NewRecorder()
			h.mux.ServeHTTP(w, cb)
			if w.Code != 400 {
				t.Fatalf("invalid callback got %d", w.Code)
			}
		})
	}
}

func TestGitHubFailureInvalidatesSession(t *testing.T) {
	for _, mode := range []string{"pending", "left", "unavailable", "redirect", "invalid-token", "no-id", "different-user", "expired", "exchange-failed"} {
		t.Run(mode, func(t *testing.T) {
			h := newLoginTest(t)
			r := h.login(t)
			h.mode.Store(mode)
			if mode != "different-user" && mode != "expired" {
				w := httptest.NewRecorder()
				h.mux.ServeHTTP(w, h.begin(t))
				if w.Code < 400 || strings.Contains(w.Body.String(), "github-token") {
					t.Fatalf("bad callback response %d %s", w.Code, w.Body)
				}
			}
			if mode == "exchange-failed" {
				return
			}
			if mode == "expired" {
				h.mu.Lock()
				key := h.cookie(r, "session")
				s := h.sessions[key]
				s.expires = time.Now()
				h.sessions[key] = s
				h.mu.Unlock()
			}
			w := httptest.NewRecorder()
			if _, ok := h.current(w, r); ok || len(w.Header()) != 0 || w.Body.Len() != 0 {
				t.Fatal("invalid session accepted or response written")
			}
			h.mode.Store("active")
			if _, ok := h.current(w, r); ok {
				t.Error("invalidated session reused without signing in")
			}
		})
	}
}

func TestGitHubPendingCapacity(t *testing.T) {
	h := newLoginTest(t)
	oldest := h.begin(t)
	second := h.begin(t)
	for i := 2; i < maxPendingLogins; i++ {
		h.begin(t)
	}
	// A full set of abandoned attempts must not prevent a new sign-in.
	newest := h.begin(t)
	h.mu.Lock()
	n := len(h.pending)
	h.mu.Unlock()
	if n != maxPendingLogins {
		t.Fatalf("got %d pending attempts, want %d", n, maxPendingLogins)
	}
	for _, tc := range []struct {
		callback *http.Request
		status   int
	}{
		{oldest, http.StatusBadRequest},
		{second, http.StatusSeeOther},
		{newest, http.StatusSeeOther},
		{newest, http.StatusBadRequest},
	} {
		w := httptest.NewRecorder()
		h.mux.ServeHTTP(w, tc.callback)
		if w.Code != tc.status {
			t.Fatalf("callback returned %d, want %d", w.Code, tc.status)
		}
	}
}

func TestGitHubPendingCleanup(t *testing.T) {
	h := newLoginTest(t)
	check := func(want int) {
		t.Helper()
		h.mu.Lock()
		defer h.mu.Unlock()
		if len(h.pending) != want || h.pendingOrder.Len() != want {
			t.Fatalf("got %d attempts and %d queue entries, want %d", len(h.pending), h.pendingOrder.Len(), want)
		}
	}
	first := h.begin(t)
	// Restarting sign-in from the same browser supersedes its first attempt.
	r := httptest.NewRequest("GET", "/auth/github", nil)
	r.AddCookie(first.Cookies()[0])
	w := httptest.NewRecorder()
	h.mux.ServeHTTP(w, r)
	check(1)
	restart := httptest.NewRequest("POST", "/admin/logout", nil)
	restart.AddCookie(authCookie(t, w, "__Host-board_oauth", loginTTL))
	h.logout(httptest.NewRecorder(), restart)
	check(0)

	expired := h.begin(t)
	key := h.cookie(expired, "oauth")
	h.mu.Lock()
	entry := h.pending[key]
	entry.expires = time.Now()
	h.pending[key] = entry
	h.sweeper.Stop()
	h.mu.Unlock()
	h.sweep()
	check(0)

	h.login(t)
	check(0)
}
