package auth

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PgStore reads and writes the api_keys table (migrations/0001_init.up.sql).
type PgStore struct{ pool *pgxpool.Pool }

// NewPgStore wraps a pool.
func NewPgStore(pool *pgxpool.Pool) *PgStore { return &PgStore{pool: pool} }

// KeyByHash implements Store.
func (s *PgStore) KeyByHash(ctx context.Context, hash string) (Key, error) {
	var k Key
	err := s.pool.QueryRow(ctx,
		`SELECT id::text, name, rpm_limit, tpm_limit, disabled FROM api_keys WHERE key_hash = $1`, hash,
	).Scan(&k.ID, &k.Name, &k.RPMLimit, &k.TPMLimit, &k.Disabled)
	if errors.Is(err, pgx.ErrNoRows) {
		return Key{}, ErrNotFound
	}
	if err != nil {
		return Key{}, fmt.Errorf("querying api_keys: %w", err)
	}
	return k, nil
}

// Create inserts a new key and returns the record plus the plaintext, which is
// shown to the caller exactly once and never stored.
func (s *PgStore) Create(ctx context.Context, name string, rpm, tpm int) (Key, string, error) {
	plaintext := Generate()
	k := Key{Name: name, RPMLimit: rpm, TPMLimit: tpm}
	err := s.pool.QueryRow(ctx,
		`INSERT INTO api_keys (name, key_hash, rpm_limit, tpm_limit) VALUES ($1, $2, $3, $4) RETURNING id::text`,
		name, Hash(plaintext), rpm, tpm,
	).Scan(&k.ID)
	if err != nil {
		return Key{}, "", fmt.Errorf("inserting api key: %w", err)
	}
	return k, plaintext, nil
}
