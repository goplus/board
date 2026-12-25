package main

import (
	"container/list"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	callbackPath     = "/auth/github/callback"
	loginTTL         = 10 * time.Minute
	maxPendingLogins = 4096
	sessionTTL       = time.Hour
)

type identity struct {
	ID    int64
	Login string
	CSRF  string
}

type loginAttempt struct {
	state, verifier string
	expires         time.Time
	entry           *list.Element
}

type adminSession struct {
	id          int64
	token, csrf string
	expires     time.Time
}

// Only opaque, random handles leave the server. In particular GitHub tokens
// are only used in process memory and are never sent to the DB.
type githubAuth struct {
	clientID, clientSecret, baseURL, org, team string
	oauthBase, apiBase                         string

	mu           sync.Mutex
	pending      map[string]loginAttempt
	pendingOrder list.List // Cookie handles, oldest first.
	sessions     map[string]adminSession
	sweeper      *time.Timer
}

func (a *githubAuth) routes(mux *http.ServeMux) {
	if a.oauthBase == "" {
		a.oauthBase = "https://github.com"
	}
	if a.apiBase == "" {
		a.apiBase = "https://api.github.com"
	}
	a.mu.Lock()
	if a.pending == nil {
		a.pending = make(map[string]loginAttempt)
		a.sessions = make(map[string]adminSession)
	}
	a.mu.Unlock()
	mux.HandleFunc("GET /auth/github", a.start)
	mux.HandleFunc("GET "+callbackPath, a.callback)
}

// scheduleSweep runs under mu after creating either a login attempt or a
// session. A cleanup may have stopped while the callback contacted GitHub.
func (a *githubAuth) scheduleSweep() {
	if a.sweeper == nil {
		a.sweeper = time.AfterFunc(time.Minute, a.sweep)
	}
}

// takePending consumes a single-use attempt and removes it from the eviction
// queue. Callers hold mu, including when abandoning or expiring an attempt.
func (a *githubAuth) takePending(key string) (loginAttempt, bool) {
	attempt, ok := a.pending[key]
	if ok {
		delete(a.pending, key)
		a.pendingOrder.Remove(attempt.entry)
	}
	return attempt, ok
}

// Request handlers check deadlines independently of this memory cleanup.
func (a *githubAuth) sweep() {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	for key, attempt := range a.pending {
		if !now.Before(attempt.expires) {
			a.takePending(key)
		}
	}
	for key, session := range a.sessions {
		if !now.Before(session.expires) {
			delete(a.sessions, key)
		}
	}
	if len(a.pending)+len(a.sessions) > 0 {
		a.sweeper.Reset(time.Minute)
	} else {
		a.sweeper = nil
	}
}

func authNonce() string {
	var b [32]byte
	rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}

func (a *githubAuth) cookieName(name string) string {
	if strings.HasPrefix(a.baseURL, "https://") {
		return "__Host-board_" + name
	}
	return "board_" + name // Local HTTP loopback development.
}

func (a *githubAuth) cookie(r *http.Request, name string) string {
	if c, err := r.Cookie(a.cookieName(name)); err == nil {
		return c.Value
	}
	return ""
}

func (a *githubAuth) setCookie(w http.ResponseWriter, name, value string, ttl time.Duration) {
	// Lax permits the top-level GET back from GitHub after authorization.
	http.SetCookie(w, &http.Cookie{
		Name: a.cookieName(name), Value: value, Path: "/", MaxAge: int(ttl / time.Second),
		Secure: strings.HasPrefix(a.baseURL, "https://"), HttpOnly: true, SameSite: http.SameSiteLaxMode,
	})
}

func (a *githubAuth) start(w http.ResponseWriter, r *http.Request) {
	key := authNonce()
	attempt := loginAttempt{state: authNonce(), verifier: authNonce(), expires: time.Now().Add(loginTTL)}
	a.mu.Lock()
	a.takePending(a.cookie(r, "oauth"))
	// Abandoned attempts must not prevent everyone else from signing in.
	// Retain the newest attempts without trusting client-supplied IP headers.
	if len(a.pending) >= maxPendingLogins {
		a.takePending(a.pendingOrder.Front().Value.(string))
	}
	attempt.entry = a.pendingOrder.PushBack(key)
	a.pending[key] = attempt
	a.scheduleSweep()
	a.mu.Unlock()

	a.setCookie(w, "oauth", key, loginTTL)
	hash := sha256.Sum256([]byte(attempt.verifier))
	params := url.Values{
		"client_id": {a.clientID}, "redirect_uri": {a.baseURL + callbackPath},
		"state": {attempt.state}, "scope": {"read:org"},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(hash[:])},
		"code_challenge_method": {"S256"},
	}
	http.Redirect(w, r, a.oauthBase+"/login/oauth/authorize?"+params.Encode(), http.StatusFound)
}

func (a *githubAuth) callback(w http.ResponseWriter, r *http.Request) {
	key := a.cookie(r, "oauth")
	a.mu.Lock()
	attempt, ok := a.takePending(key)
	a.mu.Unlock()
	a.setCookie(w, "oauth", "", -time.Second)
	q, err := url.ParseQuery(r.URL.RawQuery)
	if !ok || !time.Now().Before(attempt.expires) || err != nil || q.Has("error") ||
		len(q["code"]) != 1 || q.Get("code") == "" || len(q["state"]) != 1 ||
		subtle.ConstantTimeCompare([]byte(attempt.state), []byte(q.Get("state"))) != 1 {
		http.Error(w, "Invalid or expired sign-in. Please sign in again.", http.StatusBadRequest)
		return
	}
	form := url.Values{
		"client_id": {a.clientID}, "client_secret": {a.clientSecret},
		"redirect_uri": {a.baseURL + callbackPath}, "code": {q.Get("code")},
		"code_verifier": {attempt.verifier},
	}
	var reply struct {
		Token string `json:"access_token"`
	}
	if !githubJSON(r.Context(), a.oauthBase+"/login/oauth/access_token", "", form, &reply) || reply.Token == "" {
		http.Error(w, "GitHub authorization failed.", http.StatusBadGateway)
		return
	}
	user, ok := a.member(r.Context(), reply.Token)
	if !ok {
		http.Error(w, "Could not verify active GitHub team membership.", http.StatusForbidden)
		return
	}

	id := authNonce()
	a.mu.Lock()
	delete(a.sessions, a.cookie(r, "session"))
	a.sessions[id] = adminSession{user.ID, reply.Token, authNonce(), time.Now().Add(sessionTTL)}
	a.scheduleSweep()
	a.mu.Unlock()
	a.setCookie(w, "session", id, sessionTTL)
	http.Redirect(w, r, "/admin", http.StatusSeeOther)
}

// Don't forward the OAuth secret, PKCE verifier or bearer token on redirects.
var githubClient = &http.Client{
	Timeout:       8 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func githubJSON(ctx context.Context, endpoint, token string, form url.Values, dst any) bool {
	method := http.MethodGet
	if form != nil {
		method = http.MethodPost
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return false
	}
	if form != nil {
		req.Header.Set("Accept", "application/json")
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("X-GitHub-Api-Version", "2026-03-10")
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := githubClient.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return err == nil && json.Unmarshal(body, dst) == nil
}

func (a *githubAuth) member(ctx context.Context, token string) (identity, bool) {
	var user identity
	if !githubJSON(ctx, a.apiBase+"/user", token, nil, &user) || user.ID <= 0 || user.Login == "" {
		return identity{}, false
	}
	endpoint := a.apiBase + "/orgs/" + url.PathEscape(a.org) + "/teams/" + url.PathEscape(a.team) + "/memberships/" + url.PathEscape(user.Login)
	var membership struct{ State string }
	if !githubJSON(ctx, endpoint, token, nil, &membership) || membership.State != "active" {
		return identity{}, false
	}
	return user, true
}

func (a *githubAuth) current(w http.ResponseWriter, r *http.Request) (identity, bool) {
	key := a.cookie(r, "session")
	a.mu.Lock()
	s, ok := a.sessions[key]
	a.mu.Unlock()
	if !ok {
		return identity{}, false
	}

	// Recheck on each operation, using the current login for the team API
	// and the stable numeric ID for ownership. Never cache a positive result.
	var user identity
	if time.Now().Before(s.expires) {
		user, ok = a.member(r.Context(), s.token)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if !ok || user.ID != s.id || !time.Now().Before(s.expires) {
		delete(a.sessions, key)
		return identity{}, false
	}
	if _, stillActive := a.sessions[key]; !stillActive { // Logout during GitHub lookup.
		return identity{}, false
	}
	user.CSRF = s.csrf
	return user, true
}

func (a *githubAuth) logout(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	delete(a.sessions, a.cookie(r, "session"))
	a.takePending(a.cookie(r, "oauth"))
	a.mu.Unlock()
	a.setCookie(w, "session", "", -time.Second)
	a.setCookie(w, "oauth", "", -time.Second)
}
