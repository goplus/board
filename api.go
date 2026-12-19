package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/lib/pq"
)

type dataset struct {
	ID     string   `json:"id"`
	Title  string   `json:"title"`
	Unit   string   `json:"unit"`
	Series []string `json:"series"`
}

type point struct {
	X     string            `json:"x"`
	Order *int64            `json:"order,omitempty"`
	Y     []json.RawMessage `json:"y"`
	Meta  json.RawMessage   `json:"meta,omitempty"`
}

var validID = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,127}$`)

func validText(s string, max int) bool {
	return len(s) <= max && utf8.ValidString(s) && !strings.ContainsRune(s, 0) && strings.TrimSpace(s) != ""
}

func (d dataset) validate() string {
	if !validID.MatchString(d.ID) {
		return "invalid dataset id"
	}
	if !validText(d.Title, 512) || (d.Unit != "" && !validText(d.Unit, 128)) {
		return "invalid title or unit"
	}
	if len(d.Series) < 1 || len(d.Series) > 64 {
		return "expected 1 to 64 series"
	}
	for i, s := range d.Series {
		if !validText(s, 128) || slices.Contains(d.Series[:i], s) {
			return "series names must be nonempty and unique"
		}
	}
	return ""
}

func apiJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(body)
}

func apiError(w http.ResponseWriter, status int, message string) {
	apiJSON(w, status, map[string]string{"error": message})
}

func pointError(w http.ResponseWriter, status, index int, message string) {
	apiJSON(w, status, map[string]any{"error": message, "index": index})
}

func (s *service) read(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		apiError(w, 400, "invalid query")
		return
	}
	for k := range query {
		if k != "x" && k != "limit" {
			apiError(w, 400, "unknown query parameter")
			return
		}
	}
	limit := 200
	if query.Has("limit") {
		n, err := strconv.Atoi(query.Get("limit"))
		if err != nil || n < 0 || len(query["limit"]) != 1 {
			apiError(w, 400, "limit must be a nonnegative integer")
			return
		}
		limit = n
	}
	xs := query["x"]
	if len(xs) > 50 {
		apiError(w, 400, "too many x filters")
		return
	}
	for _, x := range xs {
		if !validText(x, 512) {
			apiError(w, 400, "invalid x filter")
			return
		}
	}
	var d dataset
	d.ID = r.PathValue("id")
	if !validID.MatchString(d.ID) {
		apiError(w, 400, "invalid dataset id")
		return
	}
	err = s.db.QueryRowContext(r.Context(), `
		SELECT title, unit, series FROM board_datasets WHERE id = $1`, d.ID).
		Scan(&d.Title, &d.Unit, pq.Array(&d.Series))
	if err == sql.ErrNoRows {
		apiError(w, 404, "dataset not found")
		return
	}
	if err != nil {
		apiError(w, 500, "cannot load dataset")
		return
	}
	rows, err := s.db.QueryContext(r.Context(), `
		SELECT row_to_json(p) FROM (
			SELECT x, COALESCE(sort_order, seq) AS "order", y, meta
			FROM board_points WHERE dataset_id = $1 AND y <> '[]'::jsonb
				AND ($2::text[] IS NULL OR x = ANY($2))
			ORDER BY COALESCE(sort_order, seq) DESC, x DESC LIMIT NULLIF($3::bigint, 0)
		) p`, d.ID, pq.Array(xs), limit)
	if err != nil {
		apiError(w, 500, "cannot query points")
		return
	}
	defer rows.Close()
	points := []json.RawMessage{}
	for rows.Next() {
		var p json.RawMessage
		if err := rows.Scan(&p); err != nil {
			apiError(w, 500, "cannot read point")
			return
		}
		points = append(points, p)
	}
	if rows.Err() != nil {
		apiError(w, 500, "cannot read points")
		return
	}
	slices.Reverse(points)
	apiJSON(w, 200, struct {
		dataset
		Points []json.RawMessage `json:"points"`
	}{d, points})
}

func (p point) validate() string {
	if !validText(p.X, 512) {
		return "expected a nonempty x label of at most 512 bytes"
	}
	if p.Order != nil && (*p.Order <= -(1<<53) || *p.Order >= 1<<53) {
		return "order must be a safe integer"
	}
	if len(p.Meta) > 0 && (p.Meta[0] != '{' || len(p.Meta) > 64<<10) {
		return "meta must be an object of at most 64 KiB"
	}
	// Check the browser can display the value, but preserve each JSON
	// number for exact comparison in PostgreSQL, including on retries.
	for _, v := range p.Y {
		if string(v) == "null" {
			continue
		}
		if _, err := strconv.ParseFloat(string(v), 64); err != nil {
			return "y must contain only numbers or nulls"
		}
	}
	return ""
}

func decodePoints(w http.ResponseWriter, r *http.Request) []point {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 8<<20))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		apiError(w, 413, "request exceeds 8 MiB")
		return nil
	}
	var batch struct {
		Points []json.RawMessage `json:"points"`
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err != nil || !utf8.Valid(body) || decoder.Decode(&batch) != nil || decoder.Decode(new(any)) != io.EOF {
		apiError(w, 400, "invalid JSON request")
		return nil
	}
	if len(batch.Points) < 1 || len(batch.Points) > 1000 {
		apiError(w, 400, "expected 1 to 1000 points")
		return nil
	}
	points := make([]point, len(batch.Points))
	seen := make(map[string]bool, len(points))
	for i, raw := range batch.Points {
		d := json.NewDecoder(bytes.NewReader(raw))
		d.DisallowUnknownFields()
		if d.Decode(&points[i]) != nil {
			pointError(w, 400, i, "invalid point")
			return nil
		}
		p := points[i]
		if msg := p.validate(); msg != "" {
			pointError(w, 400, i, msg)
			return nil
		}
		if seen[p.X] {
			pointError(w, 400, i, "duplicate x in batch")
			return nil
		}
		seen[p.X] = true
	}
	return points
}

// authorize holds the dataset and token locks until commit. Read the
// request body before starting the transaction to keep slow clients out
// of the critical section.
func (s *service) mutate(w http.ResponseWriter, r *http.Request, apply func(*sql.Tx, grant) bool) {
	id := r.PathValue("id")
	if !validID.MatchString(id) {
		apiError(w, 400, "invalid dataset id")
		return
	}
	// The write statement must see commits that happened while authorize
	// waited for its lock, even if the server defaults to repeatable read.
	tx, err := s.db.BeginTx(r.Context(), &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		apiError(w, 500, "cannot begin transaction")
		return
	}
	defer tx.Rollback()
	g, code := s.authorize(r.Context(), tx, r, id)
	if code != 0 {
		apiError(w, code, http.StatusText(code))
		return
	}
	if !apply(tx, g) {
		return
	}
	if err := tx.Commit(); err != nil {
		apiError(w, 500, "cannot commit changes")
		return
	}
	w.WriteHeader(204)
}

// Classify the whole batch against one snapshot taken after authorization.
// A retry never runs an UPDATE. Use the statement's timestamp (after any
// lock wait) and elapsed hours so DST cannot change the rewrite window.
const writePointsSQL = `
WITH input AS (
	SELECT n - 1 AS idx, p->>'x' AS x, (p->>'order')::bigint AS ord,
	       p->'y' AS y, COALESCE(p->'meta', '{}'::jsonb) AS meta
	FROM jsonb_array_elements($2::jsonb) WITH ORDINALITY AS items(p, n)
), changes AS (
	SELECT i.*, b.created_at, CASE
		WHEN b.x IS NULL THEN 'insert'
		WHEN i.y = b.y AND i.meta = b.meta
		     AND (i.ord IS NULL OR i.ord = COALESCE(b.sort_order, b.seq)) THEN 'retry'
		ELSE 'rewrite' END AS action
	FROM input i LEFT JOIN board_points b ON b.dataset_id = $1 AND b.x = i.x
), denied AS (
	SELECT idx FROM changes WHERE NOT CASE action
		WHEN 'insert' THEN $3::boolean
		WHEN 'retry' THEN $3 OR $4 IN ('recent', 'all')
		ELSE $4 = 'all' OR ($4 = 'recent' AND created_at > statement_timestamp() - interval '168 hours')
	END
), saved AS (
	INSERT INTO board_points (dataset_id, x, sort_order, y, meta)
	SELECT $1, x, ord, y, meta FROM changes
	WHERE action <> 'retry' AND NOT EXISTS (SELECT 1 FROM denied)
	ORDER BY idx
	ON CONFLICT (dataset_id, x) DO UPDATE SET
		sort_order = COALESCE(excluded.sort_order, board_points.sort_order),
		y = excluded.y, meta = excluded.meta
)
SELECT COALESCE(min(idx), -1) FROM denied`

func (s *service) write(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") == "" {
		apiError(w, 401, "dataset token required")
		return
	}
	points := decodePoints(w, r)
	if points == nil {
		return
	}
	data, err := json.Marshal(points)
	if err != nil {
		apiError(w, 400, "invalid points")
		return
	}
	s.mutate(w, r, func(tx *sql.Tx, g grant) bool {
		for i, p := range points {
			if len(p.Y) != g.Width {
				pointError(w, 400, i, "expected one y value per series")
				return false
			}
		}
		var denied int
		err := tx.QueryRowContext(r.Context(), writePointsSQL, r.PathValue("id"), string(data), g.Insert, g.Rewrite).Scan(&denied)
		var e *pq.Error
		switch {
		case errors.As(err, &e) && e.Code.Class() == "22":
			apiError(w, 400, "invalid point data")
		case err != nil:
			apiError(w, 500, "cannot write points")
		case denied >= 0:
			pointError(w, 403, denied, "point not permitted by token")
		default:
			return true
		}
		return false
	})
}

func (s *service) deletePoint(w http.ResponseWriter, r *http.Request) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(q) != 1 || len(q["x"]) != 1 || !validText(q.Get("x"), 512) {
		apiError(w, 400, "expected exactly one x label")
		return
	}
	s.mutate(w, r, func(tx *sql.Tx, g grant) bool {
		if !g.Delete {
			apiError(w, 403, "delete permission required")
			return false
		}
		// Valid tuples have at least one entry, even when all values are null.
		// Keep the identity, order and first-write time. A nonempty tuple for
		// this X will be classified as a rewrite, even with a different token.
		_, err := tx.ExecContext(r.Context(), `
			UPDATE board_points SET y = '[]', meta = '{}'
			WHERE dataset_id = $1 AND x = $2 AND y <> '[]'::jsonb`, r.PathValue("id"), q.Get("x"))
		if err != nil {
			apiError(w, 500, "cannot delete point")
			return false
		}
		return true
	})
}
