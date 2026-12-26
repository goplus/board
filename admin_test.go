package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

func TestPortal(t *testing.T) {
	// Only the GitHub origin is mocked. Use the actual OAuth redirects, session
	// cookie, HTML forms, PostgreSQL store and data API.
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login/oauth/authorize":
			q := r.URL.Query()
			http.Redirect(w, r, q.Get("redirect_uri")+"?code=ok&state="+url.QueryEscape(q.Get("state")), 302)
		case "/login/oauth/access_token":
			io.WriteString(w, `{"access_token":"fake-oauth-token"}`)
		case "/user":
			io.WriteString(w, `{"login":"alice","id":13}`)
		case "/orgs/goplus/teams/board/memberships/alice":
			io.WriteString(w, `{"state":"active"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer github.Close()
	srv := httptest.NewUnstartedServer(nil)
	defer srv.Close()
	base := "http://" + srv.Listener.Addr().String()
	a := &githubAuth{baseURL: base, clientID: "example", clientSecret: "secret", org: "goplus", team: "board", oauthBase: github.URL, apiBase: github.URL}
	s := &service{db: testDB(t), baseURL: base, auth: a, key: []byte("server key")}
	h := s.handler()
	srv.Config.Handler = h
	srv.Start()
	client := srv.Client()
	client.Jar, _ = cookiejar.New(nil)
	visit := func(path string, form url.Values, status int) string {
		t.Helper()
		var resp *http.Response
		var err error
		if form == nil {
			resp, err = client.Get(base + path)
		} else {
			resp, err = client.PostForm(base+path, form)
		}
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != status {
			t.Fatalf("%s: expected %d, got %d (read: %v)", path, status, resp.StatusCode, err)
		}
		if resp.Header.Get("Cache-Control") != "no-store" || bytes.Contains(body, []byte("fake-oauth-token")) {
			t.Fatal("unsafe admin response")
		}
		return string(body)
	}
	match := func(body, pattern string) string {
		t.Helper()
		m := regexp.MustCompile(pattern).FindStringSubmatch(body)
		if m == nil {
			t.Fatalf("missing HTML for %s", pattern)
		}
		return m[1]
	}
	if !strings.Contains(visit("/admin", nil, 200), "/auth/github") {
		t.Fatal("missing sign-in")
	}
	visit("/admin/datasets", url.Values{}, 401)
	page := visit("/auth/github", nil, 200)
	csrf := match(page, `name="csrf" value="([^"]+)"`)
	visit("/admin/datasets?csrf="+csrf, url.Values{"id": {"demo"}}, 403)
	create := url.Values{"id": {"demo"}, "series": {"a, b"}, "csrf": {csrf}, "unit": {"ms"}, "title": {"<b>demo</b>"}}
	created := visit("/admin/datasets", create, 200)
	if !strings.Contains(created, "&lt;b&gt;demo&lt;/b&gt;") || !strings.Contains(created, base+"/widget.js") {
		t.Fatal("missing escaped title or embed code")
	}
	visit("/admin/datasets", create, 409)
	create.Set("series", "a,a")
	visit("/admin/datasets", create, 400)
	other := testToken(t, s, "private-owner", grant{Insert: true})
	if strings.Contains(visit("/admin", nil, 200), "private-owner") {
		t.Fatal("another owner's dataset listed")
	}
	visit("/admin?dataset=private-owner", nil, 404)
	form := url.Values{"csrf": {csrf}, "label": {"CI"}, "insert": {"1"}, "dataset": {"private-owner"}}
	visit("/admin/tokens", form, 404)
	visit("/admin/revoke", url.Values{"csrf": {csrf}, "dataset": {"private-owner"}, "token": {tokenID(other)}}, 404)
	checkAPI(t, h, "POST", "/v1/datasets/private-owner/points", other, batch(`{"x":"x","y":[1,2]}`), 204)
	form.Set("dataset", "demo")
	form.Set("days", "-1")
	visit("/admin/tokens", form, 400)
	form.Set("days", "2")
	form.Set("rewrite", "unknown")
	visit("/admin/tokens", form, 400)
	form.Set("delete", "1")
	for _, mode := range []string{"none", "recent"} {
		form.Set("rewrite", mode)
		if !strings.Contains(visit("/admin/tokens", form, 400), "separate delete-only token") {
			t.Fatal("missing advice for incompatible permissions")
		}
	}
	form.Set("rewrite", "all")
	if !strings.Contains(visit("/admin/tokens", form, 201), "<span>Expires ") {
		t.Fatal("missing token expiration")
	}
	form.Del("insert")
	form.Set("rewrite", "none")
	form.Del("days")
	if !strings.Contains(visit("/admin/tokens", form, 201), "<span>No expiration</span>") {
		t.Fatal("missing label for a token without expiration")
	}
	form.Set("days", "2")
	form.Del("delete")
	form.Set("insert", "1")
	getToken := func() string { return match(visit("/admin/tokens", form, 201), `id="secret">([^<]+)<`) }
	token := getToken()
	id := tokenID(token)
	details := visit("/admin?dataset=demo", nil, 200)
	if strings.Contains(details, token) || !strings.Contains(details, id) {
		t.Fatal("must only show token ID after issue")
	}
	var digest []byte
	if err := s.db.QueryRow("SELECT digest FROM board_tokens WHERE id=$1", id).Scan(&digest); err != nil || !bytes.Equal(digest, s.digest(token)) {
		t.Fatal("failed to persist keyed digest")
	}
	const sample = `{"points":[{"x":"build-41","y":[29,null]}]}`
	checkAPI(t, h, "POST", endpoint, token, sample, 204)
	checkAPI(t, h, "POST", endpoint, token, batch(`{"x":"build-41","y":[29,34]}`), 403)
	if w := callAPI(h, "POST", "/v1/datasets", token, `{}`); w.Code != 404 {
		t.Errorf("unexpected create API: %d", w.Code)
	}
	body := checkAPI(t, h, "GET", demo, "", "", 200)
	if strings.Contains(body, id) || strings.Contains(body, "owner") || !strings.Contains(body, "build-41") {
		t.Fatal("incorrect public representation")
	}
	form.Set("rewrite", "recent")
	next := getToken()
	visit("/admin/revoke", url.Values{"csrf": {csrf}, "dataset": {"demo"}, "token": {id}}, 200)
	checkAPI(t, h, "POST", endpoint, token, sample, 401)
	checkAPI(t, h, "POST", endpoint, next, batch(`{"x":"build-41","y":[29,34]}`), 204)
	if _, err := s.db.Exec("UPDATE board_tokens SET expires_at=now() WHERE id=$1", tokenID(next)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(visit("/admin?dataset=demo", nil, 200), "<span>Expired ") {
		t.Fatal("missing expired token date")
	}
	checkAPI(t, h, "POST", endpoint, next, sample, 401)
	visit("/admin/logout", url.Values{"csrf": {csrf}}, 200)
	visit("/admin/tokens", form, 401)
}
