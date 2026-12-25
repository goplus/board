package main

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"strings"
)

type grant struct {
	Insert  bool
	Rewrite string
	Delete  bool
	Width   int
}

const (
	tokenPrefix = "bd_"
	idBytes     = 12
	secretBytes = 32
)

func tokenID(raw string) string {
	body, ok := strings.CutPrefix(raw, tokenPrefix)
	if !ok {
		return ""
	}
	id, secret, ok := strings.Cut(body, ".")
	if !ok || len(id) != hex.EncodedLen(idBytes) || len(secret) != base64.RawURLEncoding.EncodedLen(secretBytes) {
		return ""
	}
	if _, err := hex.DecodeString(id); err != nil {
		return ""
	}
	return id
}

func (s *service) digest(raw string) []byte {
	mac := hmac.New(sha256.New, s.key)
	mac.Write([]byte(raw))
	return mac.Sum(nil)
}

// issue returns the credential exactly once. Ownership is checked by the
// INSERT itself. Hold the ownership row through issuance so a concurrent
// owner handover either revokes this token or prevents its creation.
func (s *service) issue(ctx context.Context, owner int64, id, label string, g grant, days int) (string, error) {
	var tag [idBytes]byte
	var secret [secretBytes]byte
	rand.Read(tag[:])
	rand.Read(secret[:])
	publicID := hex.EncodeToString(tag[:])
	raw := tokenPrefix + publicID + "." + base64.RawURLEncoding.EncodeToString(secret[:])
	result, err := s.db.ExecContext(ctx, `
		INSERT INTO board_tokens (id, dataset_id, label, digest, can_insert, rewrite, can_delete, expires_at)
		SELECT $1, id, $2, $3, $4, $5, $6, clock_timestamp() + NULLIF($7::integer, 0) * interval '24 hours'
		FROM board_datasets WHERE id = $8 AND owner_id = $9 FOR SHARE`,
		publicID, label, s.digest(raw), g.Insert, g.Rewrite, g.Delete, days, id, owner)
	if err != nil {
		return "", err
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return "", sql.ErrNoRows
	}
	return raw, nil
}

// authorize serializes writers to a dataset, including simultaneous inserts of
// an unseen X. Revocation waits for authorized mutations to commit or roll back.
func (s *service) authorize(ctx context.Context, tx *sql.Tx, r *http.Request, id string) (grant, int) {
	scheme, raw, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	publicID := tokenID(raw)
	if publicID == "" || !strings.EqualFold(scheme, "Bearer") || len(r.Header.Values("Authorization")) != 1 {
		return grant{}, http.StatusUnauthorized
	}
	var g grant
	var datasetID string
	var valid bool
	err := tx.QueryRowContext(ctx, `
		WITH locked AS MATERIALIZED (
			SELECT t.dataset_id, t.can_insert, t.rewrite, t.can_delete, t.expires_at, cardinality(d.series) AS width
			FROM board_tokens t JOIN board_datasets d ON d.id = t.dataset_id
			WHERE t.id = $1 AND t.digest = $2 AND t.revoked_at IS NULL
			FOR UPDATE OF d FOR SHARE OF t
		)
		SELECT dataset_id, can_insert, rewrite, can_delete, width, expires_at IS NULL OR expires_at > clock_timestamp()
		FROM locked`, publicID, s.digest(raw)).Scan(&datasetID, &g.Insert, &g.Rewrite, &g.Delete, &g.Width, &valid)
	switch {
	case err == sql.ErrNoRows || (err == nil && !valid):
		return grant{}, http.StatusUnauthorized
	case err != nil:
		return grant{}, http.StatusInternalServerError
	case datasetID != id:
		return grant{}, http.StatusForbidden
	default:
		return g, 0
	}
}
