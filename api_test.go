package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const demo = "/v1/datasets/demo"
const endpoint = demo + "/points"

func callAPI(h http.Handler, method, path, token, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func checkAPI(t *testing.T, h http.Handler, method, path, token, body string, status int) string {
	t.Helper()
	w := callAPI(h, method, path, token, body)
	if w.Code != status {
		t.Fatalf("%s %s: got %d, want %d: %.200s", method, path, w.Code, status, w.Body.String())
	}
	if status >= 400 && !strings.Contains(w.Body.String(), `"error":`) {
		t.Fatalf("missing JSON error for %s", path)
	}
	if method == "GET" && w.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("missing CORS for %s", path)
	}
	return w.Body.String()
}

func batch(points string) string { return `{"points":[` + points + `]}` }

func getPoints(t *testing.T, h http.Handler, query string) []point {
	t.Helper()
	output := checkAPI(t, h, "GET", demo+query, "", "", 200)
	var d struct {
		dataset
		Points []point
	}
	if err := json.Unmarshal([]byte(output), &d); err != nil {
		t.Fatal(err)
	}
	if d.Points == nil || d.Title != "demo" || d.Unit != "ms" || strings.Join(d.Series, ",") != "a,b" {
		t.Fatal("invalid public response")
	}
	return d.Points
}

func TestAPIValidation(t *testing.T) {
	h := (&service{}).handler()
	checkAPI(t, h, "POST", endpoint, "", "{}", 401)
	checkAPI(t, h, "GET", "/v1/datasets/bad%00id", "", "", 400)
	for _, query := range []string{
		"limit=-1", "limit=a", "limit=2&limit=1", "x=", "x=%zz", "x=a;b", "x=%00", "x=%ff",
		"x=0" + strings.Repeat("&x=1", 50),
	} {
		checkAPI(t, h, "GET", demo+"?"+query, "", "", 400)
	}
	for _, query := range []string{"", "?", "?x=", "?x=a&x=b", "?x=a&limit=1", "?x=%zz"} {
		checkAPI(t, h, "DELETE", endpoint+query, "token", "", 400)
	}
	for _, invalid := range []string{
		`{"x":"x","y":[1,2],"order":9007199254740992}`,
		`{"x":"x","y":[1,2],"meta":"bad"}`, `{"x":"x","y":["0",1]}`,
		`{"x":"x","y":[1e9999,2]}`, `{"x":"x","y":[true,2]}`, `{"x":"\u0000","y":[1,2]}`,
		`{"x":"a","y":[1,2]}`, `{"x":"x","y":[1,2],"created_at":"invalid"}`,
	} {
		result := checkAPI(t, h, "POST", endpoint, "token", batch(`{"x":"a","y":[0,1]},`+invalid), 400)
		if !strings.Contains(result, `"index":1`) {
			t.Fatalf("invalid point index for %s: %s", invalid, result)
		}
	}
	for _, body := range []string{`{"points":[]}`, `{"points":[]} {}`, `{"bogus":[]}`} {
		checkAPI(t, h, "POST", endpoint, "token", body, 400)
	}
	checkAPI(t, h, "POST", endpoint, "token", strings.Repeat(" ", 8<<20)+"{}", 413)
}

func TestAPIHistory(t *testing.T) {
	s := &service{db: testDB(t), key: []byte("test key")}
	h := s.handler()
	checkAPI(t, h, "GET", demo, "", "", 404)
	insert := testToken(t, s, "demo", grant{Insert: true})
	other := testToken(t, s, "other", grant{Insert: true})
	recent := testToken(t, s, "demo", grant{Rewrite: "recent"})
	full := testToken(t, s, "demo", grant{Rewrite: "all"})
	del := testToken(t, s, "demo", grant{Delete: true})
	write := func(token, data string, code int) string {
		t.Helper()
		return checkAPI(t, h, "POST", endpoint, token, batch(data), code)
	}
	const a = `{"x":"a","order":1,"y":[null,0],"meta":{"a":1,"b":2}}`
	const b = `{"x":"b","order":2,"y":[1.25,2]}`
	const c = `{"x":"c","order":2,"y":[null,null]}`
	write("invalid", a, 401)
	write(other, a, 403)
	write(full, a, 403)
	if response := write(insert, a+`,{"x":"z","y":[1]}`, 400); !strings.Contains(response, `"index":1`) {
		t.Fatal("wrong width did not identify failed point")
	}
	if len(getPoints(t, h, "")) != 0 {
		t.Fatal("failed batch inserted a point")
	}
	write(insert, c+","+b, 204)
	write(insert, a, 204)
	if p := getPoints(t, h, ""); len(p) != 3 || p[0].X != "a" || p[1].X != "b" || p[2].X != "c" {
		t.Fatal("incorrect order for late arrival and tie")
	}
	if p := getPoints(t, h, "?limit=2"); len(p) != 2 || p[0].X != "b" || p[1].X != "c" {
		t.Fatal("incorrect latest selection")
	}
	if p := getPoints(t, h, "?x=c&x=a&x=missing"); len(p) != 2 || p[0].X != "a" || p[1].X != "c" {
		t.Fatal("incorrect filter")
	}

	// xmin detects an UPDATE even when the new values equal the old ones.
	state := func() (string, time.Time) {
		t.Helper()
		var version string
		var created time.Time
		if err := s.db.QueryRow("SELECT xmin::text, created_at FROM board_points WHERE x='a'").Scan(&version, &created); err != nil {
			t.Fatal(err)
		}
		return version, created
	}
	version, _ := state()
	write(insert, `{"x":"a","y":[null,0.0],"meta":{"b":2,"a":1.0}}`, 204)
	write(del, a, 403)
	write(insert, `{"x":"a","order":3,"y":[null,0],"meta":{"a":1,"b":2}}`, 403)
	write(insert, `{"x":"a","y":[null,0]}`, 403)
	if after, _ := state(); version != after {
		t.Fatal("retry or rejected write modified the row")
	}

	age := func(hours int) {
		t.Helper()
		if _, err := s.db.Exec("UPDATE board_points SET created_at=clock_timestamp() - $1 * interval '1 hour' WHERE x='a'", hours); err != nil {
			t.Fatal(err)
		}
	}
	age(167)
	_, first := state()
	const fixed = `{"x":"a","y":[3,4]}`
	write(recent, fixed, 204)
	if _, created := state(); !first.Equal(created) {
		t.Fatal("rewrite extended the window")
	}
	if p := getPoints(t, h, "?x=a")[0]; *p.Order != 1 || string(p.Meta) != "{}" || string(p.Y[1]) != "4" {
		t.Fatal("rewrite should preserve order, replace y, and clear omitted metadata")
	}
	age(168)
	write(recent, fixed, 204)
	write(insert, fixed, 204)
	write(recent, a, 403)
	write(recent, `{"x":"a","order":4,"y":[3,4]}`, 403)
	const newX = `{"x":"late","order":-5,"y":[3,4]}`
	out := write(insert, newX+","+a, 403)
	if !strings.Contains(out, `"index":1`) || len(getPoints(t, h, "?x=late")) != 0 {
		t.Fatal("mixed batch was not atomic or returned wrong index")
	}
	write(insert, newX, 204)
	write(full, `{"x":"a","order":4,"y":[3,4]}`, 204)
	if p := getPoints(t, h, "?limit=1"); len(p) != 1 || p[0].X != "a" || *p[0].Order != 4 {
		t.Fatal("full-history grant did not reorder the point")
	}
	write(insert, `{"x":"a","y":[3,4],"meta":{}}`, 204)
	checkAPI(t, h, "DELETE", endpoint+"?x=a", full, "", 403)
	checkAPI(t, h, "DELETE", endpoint+"?x=a", del, "", 204)
	checkAPI(t, h, "DELETE", endpoint+"?x=a", del, "", 204)
	if len(getPoints(t, h, "?x=a")) != 0 || len(getPoints(t, h, "")) != 3 {
		t.Fatal("delete did not remove exactly one x")
	}
}

func TestDeletedPointKeepsHistory(t *testing.T) {
	s := &service{db: testDB(t), key: []byte("test key")}
	h := s.handler()
	insert := testToken(t, s, "demo", grant{Insert: true})
	del := testToken(t, s, "demo", grant{Delete: true})
	recent := testToken(t, s, "demo", grant{Rewrite: "recent"})
	full := testToken(t, s, "demo", grant{Rewrite: "all"})
	const first = `{"x":"a","y":[1,2],"meta":{"note":"old"}}`
	const second = `{"x":"b","y":[null,null],"order":42}`
	checkAPI(t, h, "POST", endpoint, insert, batch(first+","+second), 204)
	order := *getPoints(t, h, "?x=a")[0].Order
	var created time.Time
	if err := s.db.QueryRow("UPDATE board_points SET created_at=clock_timestamp()-interval '30 days' WHERE x='a' RETURNING created_at").Scan(&created); err != nil {
		t.Fatal(err)
	}
	for _, x := range []string{"a", "a", "b", "missing"} {
		checkAPI(t, h, "DELETE", endpoint+"?x="+x, del, "", 204)
	}
	for _, query := range []string{"", "?x=a&x=b", "?limit=0"} {
		if len(getPoints(t, h, query)) != 0 {
			t.Fatalf("deleted point visible in %s", query)
		}
	}
	// A stale retry must not resurrect a deleted X, even via another token.
	checkAPI(t, h, "POST", endpoint, insert, batch(first), 403)
	checkAPI(t, h, "POST", endpoint, recent, batch(first), 403)
	const newPoint = `{"x":"missing","y":[4,5]}`
	checkAPI(t, h, "POST", endpoint, insert, batch(newPoint+","+second), 403)
	if len(getPoints(t, h, "")) != 0 {
		t.Fatal("mixed batch was partially written")
	}
	checkAPI(t, h, "POST", endpoint, insert, batch(newPoint), 204)
	checkAPI(t, h, "POST", endpoint, recent, batch(`{"x":"b","y":[null,null]}`), 204)
	checkAPI(t, h, "POST", endpoint, full, batch(`{"x":"a","y":[5,6]}`), 204)
	points := getPoints(t, h, "?x=a&x=b")
	if len(points) != 2 || *points[0].Order != order || *points[1].Order != 42 || string(points[0].Meta) != "{}" {
		t.Fatal("restoration changed order, retained metadata or lost an all-null tuple")
	}
	var restored time.Time
	if err := s.db.QueryRow("SELECT created_at FROM board_points WHERE x='a'").Scan(&restored); err != nil || !created.Equal(restored) {
		t.Fatalf("restoration reset first insertion time: %v", err)
	}
	checkAPI(t, h, "POST", endpoint, recent, batch(first), 403)
}

func TestAPIPagination(t *testing.T) {
	s := &service{db: testDB(t), key: []byte("test key")}
	h := s.handler()
	token := testToken(t, s, "demo", grant{Insert: true})
	many := make([]string, 201)
	for i := range many {
		many[i] = fmt.Sprintf(`{"x":"s%d","y":[1,2]}`, i)
	}
	checkAPI(t, h, "POST", endpoint, token, batch(strings.Join(many, ",")), 204)
	if p := getPoints(t, h, ""); len(p) != 200 || p[0].X != "s1" || p[199].X != "s200" {
		t.Fatal("incorrect default limit or insertion order")
	}
	p := getPoints(t, h, "?limit=0")
	if len(p) != 201 || p[0].X != "s0" {
		t.Fatal("incorrect full history")
	}
	// Explicitly re-sending a generated order is an idempotent retry.
	checkAPI(t, h, "POST", endpoint, token, batch(fmt.Sprintf(`{"x":"s0","order":%d,"y":[1,2]}`, *p[0].Order)), 204)
	// These values compare equal if decoded into float64 before authorization.
	checkAPI(t, h, "POST", endpoint, token, batch(`{"x":"s201","y":[9007199254740992,2]}`), 204)
	checkAPI(t, h, "POST", endpoint, token, batch(`{"x":"s201","y":[9007199254740993,2]}`), 403)
}

func TestAPIConcurrentInsert(t *testing.T) {
	s := &service{db: testDB(t), key: []byte("test key")}
	h := s.handler()
	token := testToken(t, s, "demo", grant{Insert: true})
	start, results := make(chan struct{}), make(chan int, 8)
	for i := range cap(results) {
		go func() {
			body := batch(fmt.Sprintf(`{"x":"p%d","y":[0,0]},{"x":"same","y":[%d,0]}`, i, i))
			<-start
			results <- callAPI(h, "POST", endpoint, token, body).Code
		}()
	}
	close(start)
	counts := make(map[int]int)
	for range cap(results) {
		counts[<-results]++
	}
	if counts[204] != 1 || counts[403] != 7 || len(getPoints(t, h, "")) != 2 {
		t.Fatalf("concurrent insert-only batches: %v", counts)
	}
}
