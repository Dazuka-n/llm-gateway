package meter

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PgSink writes usage_events rows (migrations/0001_init.up.sql).
type PgSink struct{ pool *pgxpool.Pool }

// NewPgSink wraps a pool.
func NewPgSink(pool *pgxpool.Pool) *PgSink { return &PgSink{pool: pool} }

const insertEvent = `INSERT INTO usage_events
	(ts, key_id, provider, model, input_tokens, output_tokens, estimated, cost_usd, latency_ms, status, request_id)
	VALUES ($1, $2::uuid, $3, $4, $5, $6, $7, $8::numeric, $9, $10, $11)`

// WriteBatch implements Sink with one pipelined batch per call.
func (s *PgSink) WriteBatch(ctx context.Context, events []Event) error {
	b := &pgx.Batch{}
	for _, e := range events {
		b.Queue(insertEvent, e.TS, e.KeyID, e.Provider, e.Model, e.InputTokens, e.OutputTokens, e.Estimated,
			strconv.FormatFloat(e.CostUSD, 'f', 6, 64), e.LatencyMS, e.Status, e.RequestID)
	}
	if err := s.pool.SendBatch(ctx, b).Close(); err != nil {
		return fmt.Errorf("inserting %d usage events: %w", len(events), err)
	}
	return nil
}

// ModelUsage is one row of the per-key usage report.
type ModelUsage struct {
	Provider     string  `json:"provider"`
	Model        string  `json:"model"`
	Requests     int64   `json:"requests"`
	InputTokens  int64   `json:"input_tokens"`
	OutputTokens int64   `json:"output_tokens"`
	CostUSD      float64 `json:"cost_usd"`
}

// UsageByModel aggregates a key's usage in [from, to).
func (s *PgSink) UsageByModel(ctx context.Context, keyID string, from, to time.Time) ([]ModelUsage, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT provider, model, count(*), coalesce(sum(input_tokens),0), coalesce(sum(output_tokens),0), coalesce(sum(cost_usd),0)::float8
		FROM usage_events
		WHERE key_id = $1::uuid AND ts >= $2 AND ts < $3
		GROUP BY provider, model
		ORDER BY sum(cost_usd) DESC NULLS LAST, provider, model`, keyID, from, to)
	if err != nil {
		return nil, fmt.Errorf("querying usage: %w", err)
	}
	defer rows.Close()
	var out []ModelUsage
	for rows.Next() {
		var u ModelUsage
		var provider, model *string
		if err := rows.Scan(&provider, &model, &u.Requests, &u.InputTokens, &u.OutputTokens, &u.CostUSD); err != nil {
			return nil, fmt.Errorf("scanning usage: %w", err)
		}
		if provider != nil {
			u.Provider = *provider
		}
		if model != nil {
			u.Model = *model
		}
		out = append(out, u)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading usage: %w", err)
	}
	return out, nil
}
