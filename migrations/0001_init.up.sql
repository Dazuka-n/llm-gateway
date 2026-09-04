CREATE TABLE api_keys (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name       text NOT NULL,
    key_hash   text NOT NULL UNIQUE,
    rpm_limit  int  NOT NULL DEFAULT 60,
    tpm_limit  int  NOT NULL DEFAULT 100000,
    created_at timestamptz DEFAULT now(),
    disabled   bool DEFAULT false
);

CREATE TABLE usage_events (
    id            bigserial PRIMARY KEY,
    ts            timestamptz NOT NULL DEFAULT now(),
    key_id        uuid REFERENCES api_keys(id),
    provider      text,
    model         text,
    input_tokens  int,
    output_tokens int,
    estimated     bool,
    cost_usd      numeric(12,6),
    latency_ms    int,
    status        int,
    request_id    text
);

CREATE INDEX usage_events_key_ts_idx ON usage_events (key_id, ts DESC);
CREATE INDEX usage_events_ts_idx     ON usage_events (ts);

CREATE VIEW usage_daily AS
SELECT
    key_id,
    provider,
    model,
    date_trunc('day', ts)::date AS day,
    count(*)                    AS requests,
    sum(input_tokens)           AS input_tokens,
    sum(output_tokens)          AS output_tokens,
    sum(cost_usd)               AS cost_usd
FROM usage_events
GROUP BY key_id, provider, model, date_trunc('day', ts);
