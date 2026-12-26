package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"database/sql"
	_ "embed"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"
)

//go:embed admin.html
var adminHTML string

var portal = template.Must(template.New("admin").Parse(adminHTML))

type adminPage struct {
	identity
	BaseURL, Error, Secret string
	Datasets               []dataset
	Selected               *dataset
	Tokens                 []tokenView
}

type tokenView struct {
	ID, Label, Rewrite, Created, Expires, Status string
	Insert, Delete                               bool
}

func (p *adminPage) show(w http.ResponseWriter, code int) {
	var out bytes.Buffer
	if err := portal.Execute(&out, p); err != nil {
		http.Error(w, "Cannot render the admin page.", 500)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	w.Write(out.Bytes())
}

func (p *adminPage) load(ctx context.Context, db *sql.DB, selected string) error {
	rows, err := db.QueryContext(ctx, `
		SELECT id, title, unit, series FROM board_datasets WHERE owner_id = $1 ORDER BY id`, p.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var d dataset
		if err := rows.Scan(&d.ID, &d.Title, &d.Unit, pq.Array(&d.Series)); err != nil {
			return err
		}
		p.Datasets = append(p.Datasets, d)
		if selected == d.ID {
			p.Selected = &d
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if selected == "" {
		return nil
	}
	if p.Selected == nil {
		return sql.ErrNoRows
	}
	tokens, err := db.QueryContext(ctx, `
		SELECT t.id, t.label, t.can_insert, t.rewrite, t.can_delete, t.created_at, t.expires_at,
		       CASE WHEN t.revoked_at IS NOT NULL THEN 'revoked'
		            WHEN t.expires_at <= clock_timestamp() THEN 'expired' ELSE 'active' END
		FROM board_tokens t JOIN board_datasets d ON d.id = t.dataset_id
		WHERE d.owner_id = $1 AND d.id = $2 ORDER BY t.created_at DESC`, p.ID, selected)
	if err != nil {
		return err
	}
	defer tokens.Close()
	const layout = "2006-01-02 15:04 UTC"
	for tokens.Next() {
		var v tokenView
		var created time.Time
		var expires sql.NullTime
		if err := tokens.Scan(&v.ID, &v.Label, &v.Insert, &v.Rewrite, &v.Delete, &created, &expires, &v.Status); err != nil {
			return err
		}
		v.Created = created.UTC().Format(layout)
		if expires.Valid {
			v.Expires = expires.Time.UTC().Format(layout)
		}
		p.Tokens = append(p.Tokens, v)
	}
	return tokens.Err()
}

func parseDataset(form url.Values) dataset {
	d := dataset{
		ID:     strings.TrimSpace(form.Get("id")),
		Title:  strings.TrimSpace(form.Get("title")),
		Unit:   strings.TrimSpace(form.Get("unit")),
		Series: strings.Split(form.Get("series"), ","),
	}
	if d.Title == "" {
		d.Title = d.ID
	}
	for i, s := range d.Series {
		d.Series[i] = strings.TrimSpace(s)
	}
	return d
}

func parseGrant(form url.Values) (grant, int, string) {
	g := grant{Insert: form.Get("insert") == "1", Rewrite: form.Get("rewrite"), Delete: form.Get("delete") == "1"}
	if g.Rewrite == "" {
		g.Rewrite = "none"
	}
	if g.Rewrite != "none" && g.Rewrite != "recent" && g.Rewrite != "all" {
		return grant{}, 0, "Invalid rewrite policy."
	}
	if !g.Insert && !g.Delete && g.Rewrite == "none" {
		return grant{}, 0, "Grant at least one permission."
	}
	if g.Insert && g.Delete && g.Rewrite != "all" {
		return grant{}, 0, "Use a separate delete-only token. Combining insert and delete requires permission to rewrite all history."
	}
	if !validText(strings.TrimSpace(form.Get("label")), 128) {
		return grant{}, 0, "Enter a token name of up to 128 bytes."
	}
	var days int
	if raw := form.Get("days"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 3650 {
			return grant{}, 0, "Use 1 to 3650 days, or leave the expiry blank."
		}
		days = n
	}
	return g, days, ""
}

func (s *service) admin(w http.ResponseWriter, r *http.Request) {
	user, ok := s.auth.current(w, r)
	p := adminPage{BaseURL: s.baseURL}
	if !ok {
		if r.Method == http.MethodPost {
			http.Error(w, "Sign in to manage datasets.", 401)
			return
		}
		p.show(w, 200)
		return
	}
	p.identity = user
	selected := r.URL.Query().Get("dataset")
	code := http.StatusOK
	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
		if r.ParseForm() != nil {
			http.Error(w, "Invalid form.", 400)
			return
		}
		form := r.PostForm
		if user.CSRF == "" || subtle.ConstantTimeCompare([]byte(form.Get("csrf")), []byte(user.CSRF)) != 1 {
			http.Error(w, "Invalid form token.", 403)
			return
		}
		selected = form.Get("dataset")
		switch r.URL.Path {
		case "/admin/logout":
			s.auth.logout(w, r)
			http.Redirect(w, r, "/admin", 303)
			return
		case "/admin/datasets":
			selected = ""
			d := parseDataset(form)
			if p.Error = d.validate(); p.Error != "" {
				code = 400
				break
			}
			_, err := s.db.ExecContext(r.Context(), `
				INSERT INTO board_datasets(id, owner_id, title, unit, series)
				VALUES ($1, $2, $3, $4, $5)`, d.ID, p.ID, d.Title, d.Unit, pq.Array(d.Series))
			var pg *pq.Error
			if errors.As(err, &pg) && pg.Code == "23505" {
				code, p.Error = 409, "This dataset ID is already in use."
				break
			}
			if err != nil {
				http.Error(w, "Cannot create dataset.", 500)
				return
			}
			http.Redirect(w, r, "/admin?dataset="+url.QueryEscape(d.ID), 303)
			return
		case "/admin/tokens":
			g, days, msg := parseGrant(form)
			if msg != "" {
				code, p.Error = 400, msg
				break
			}
			secret, err := s.issue(r.Context(), p.ID, selected, strings.TrimSpace(form.Get("label")), g, days)
			if err == sql.ErrNoRows {
				http.NotFound(w, r)
				return
			}
			if err != nil {
				http.Error(w, "Cannot issue token.", 500)
				return
			}
			code, p.Secret = 201, secret
		case "/admin/revoke":
			result, err := s.db.ExecContext(r.Context(), `
				UPDATE board_tokens t SET revoked_at = clock_timestamp()
				FROM board_datasets d
				WHERE t.id = $1 AND t.dataset_id = $2 AND t.revoked_at IS NULL
				  AND d.id = t.dataset_id AND d.owner_id = $3`, form.Get("token"), selected, p.ID)
			if err != nil {
				http.Error(w, "Cannot revoke token.", 500)
				return
			}
			if n, _ := result.RowsAffected(); n == 0 {
				http.NotFound(w, r)
				return
			}
			http.Redirect(w, r, "/admin?dataset="+url.QueryEscape(selected), 303)
			return
		}
	}
	if err := p.load(r.Context(), s.db, selected); err != nil {
		if err == sql.ErrNoRows {
			http.NotFound(w, r)
		} else {
			http.Error(w, "Cannot load datasets.", 500)
		}
		return
	}
	p.show(w, code)
}
