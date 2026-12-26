// Board hosts public datasets, an embeddable chart and a team-only admin portal.
package main

import (
	"bytes"
	"context"
	"database/sql"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/lib/pq"
)

//go:embed schema.sql
var schema string

//go:embed index.html
var indexHTML string

var preview = template.Must(template.New("preview").Parse(indexHTML))

//go:embed widget.js
var widget []byte

type service struct {
	db      *sql.DB
	key     []byte
	addr    string
	baseURL string
	auth    *githubAuth
}

func (s *service) handler() http.Handler {
	// Only the public embed origin depends on this installation.
	var index bytes.Buffer
	if err := preview.Execute(&index, s.baseURL); err != nil {
		panic(err)
	}
	mux := http.NewServeMux()
	s.healthRoutes(mux)
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(index.Bytes())
	})
	mux.HandleFunc("GET /widget.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Write(widget)
	})
	mux.HandleFunc("GET /v1/datasets/{id}", s.read)
	mux.HandleFunc("POST /v1/datasets/{id}/points", s.write)
	mux.HandleFunc("DELETE /v1/datasets/{id}/points", s.deletePoint)
	if s.auth != nil {
		s.auth.routes(mux)
		admin := http.NewCrossOriginProtection().Handler(http.HandlerFunc(s.admin))
		for _, pattern := range []string{"GET /admin", "POST /admin/datasets", "POST /admin/tokens", "POST /admin/revoke", "POST /admin/logout"} {
			mux.Handle(pattern, admin)
		}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		if strings.HasPrefix(r.URL.Path, "/admin") || strings.HasPrefix(r.URL.Path, "/auth/") {
			h.Set("Cache-Control", "no-store")
			h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		}
		mux.ServeHTTP(w, r)
	})
}

func env(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

func loopback(host string) bool {
	host = strings.TrimSuffix(host, ".")
	return strings.EqualFold(host, "localhost") || net.ParseIP(host).IsLoopback()
}

func validPort(port string) bool {
	n, err := strconv.ParseUint(port, 10, 16)
	return err == nil && n > 0
}

func validOrigin(raw string, public bool) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || raw != u.Scheme+"://"+u.Host {
		return false
	}
	if strings.HasSuffix(u.Host, ":") || (u.Port() != "" && !validPort(u.Port())) {
		return false
	}
	host := strings.TrimSuffix(u.Hostname(), ".")
	ip := net.ParseIP(host)
	if host == "" || ip.IsUnspecified() || (strings.HasPrefix(u.Host, "[") && ip == nil) ||
		(strings.Contains(host, ":") && !strings.HasPrefix(u.Host, "[")) {
		return false
	}
	if public {
		return u.Scheme == "https" && !loopback(host)
	}
	return u.Scheme == "https" || (u.Scheme == "http" && loopback(host))
}

func configure() (*service, error) {
	addr := env("BOARD_ADDR", "127.0.0.1:8080")
	host, port, err := net.SplitHostPort(addr)
	if err != nil || !validPort(port) {
		return nil, errors.New("BOARD_ADDR must be a host:port or :port with a port from 1 to 65535")
	}
	mode := env("BOARD_ENV", "auto")
	if mode != "auto" && mode != "production" {
		return nil, errors.New("BOARD_ENV must be auto or production")
	}
	// A TLS proxy may forward to loopback. Production must still have an
	// explicit external origin for redirects, secure cookies and embeds.
	public := mode == "production" || !loopback(host)
	base := os.Getenv("BOARD_BASE_URL")
	if base == "" && !public {
		base = "http://" + addr
	}
	base = strings.TrimSuffix(base, "/")
	if !validOrigin(base, public) {
		return nil, errors.New("set BOARD_BASE_URL to an HTTPS origin without a path (loopback only for local development)")
	}
	key, err := hex.DecodeString(os.Getenv("BOARD_TOKEN_KEY"))
	if err != nil || len(key) != 32 {
		return nil, errors.New("set BOARD_TOKEN_KEY to 32 random bytes encoded as hex")
	}
	a := &githubAuth{
		clientID:     os.Getenv("BOARD_GITHUB_CLIENT_ID"),
		clientSecret: os.Getenv("BOARD_GITHUB_CLIENT_SECRET"),
		baseURL:      base, org: env("BOARD_GITHUB_ORG", "goplus"), team: env("BOARD_GITHUB_TEAM", "board"),
	}
	if strings.TrimSpace(a.clientID) == "" || strings.TrimSpace(a.clientSecret) == "" {
		return nil, errors.New("set BOARD_GITHUB_CLIENT_ID and BOARD_GITHUB_CLIENT_SECRET")
	}
	return &service{key: key, addr: addr, baseURL: base, auth: a}, nil
}

func run() error {
	s, err := configure()
	if err != nil {
		return err
	}
	dsn := os.Getenv("BOARD_DATABASE_URL")
	if strings.TrimSpace(dsn) == "" {
		return errors.New("set BOARD_DATABASE_URL")
	}
	cfg, err := pq.NewConfig(dsn)
	if err != nil {
		return errors.New("invalid BOARD_DATABASE_URL")
	}
	// Bound the TCP and PostgreSQL handshakes even if the driver is waiting
	// for a server response when the request context is canceled.
	if cfg.ConnectTimeout == 0 {
		cfg.ConnectTimeout = 5 * time.Second
	}
	connector, err := pq.NewConnectorConfig(cfg)
	if err != nil {
		return errors.New("invalid BOARD_DATABASE_URL")
	}
	db := sql.OpenDB(connector)
	defer db.Close()
	db.SetMaxOpenConns(16)
	initCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if _, err = db.ExecContext(initCtx, schema); err != nil {
		var pg *pq.Error
		if errors.As(err, &pg) {
			return fmt.Errorf("cannot initialize Board database (SQLSTATE %s)", pg.Code)
		}
		return errors.New("cannot initialize Board database")
	}
	s.db = db
	srv := &http.Server{Addr: s.addr, Handler: s.handler(),
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: time.Minute,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	done := make(chan error, 1)
	go func() { done <- srv.ListenAndServe() }()
	log.Printf("Board listening on %s", srv.Addr)
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return srv.Shutdown(shutdown)
	}
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}
