package config

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func lookup(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

var minimal = map[string]string{
	"ADMIN_TOKEN":       "secret-admin",
	"ANTHROPIC_API_KEY": "sk-ant",
	"OPENAI_API_KEY":    "sk-oai",
}

func TestLoadDefaults(t *testing.T) {
	t.Parallel()
	c, err := LoadFrom(lookup(minimal))
	require.NoError(t, err)
	require.Equal(t, ":8080", c.ListenAddr)
	require.Equal(t, 3, c.RetryMaxAttempts)
	require.Equal(t, 30*time.Second, c.BreakerOpenDuration)
	require.True(t, c.RateLimitFailOpen)
	require.Equal(t, 0.95, c.CacheSimilarityThreshold)
	require.Equal(t, []string{"anthropic"}, c.ModelRoutes["claude-sonnet-5-5"])
	require.Equal(t, "https://api.anthropic.com", c.Providers[ProviderAnthropic].BaseURL)
	require.False(t, c.CacheEnabled())
}

func TestLoadParsesAndValidates(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		env     map[string]string
		wantErr string
		check   func(t *testing.T, c *Config)
	}{
		{"missing admin token", map[string]string{"ANTHROPIC_API_KEY": "x", "OPENAI_API_KEY": "y"}, "ADMIN_TOKEN", nil},
		{"routed provider without key", map[string]string{"ADMIN_TOKEN": "a", "ANTHROPIC_API_KEY": "x"}, "openai is routed but has no API key", nil},
		{"unknown provider", merge(minimal, "MODEL_ROUTES", `{"m":["bedrock"]}`), "unknown provider", nil},
		{"bad routes json", merge(minimal, "MODEL_ROUTES", `{`), "MODEL_ROUTES", nil},
		{"bad duration", merge(minimal, "UPSTREAM_TIMEOUT", "soon"), "UPSTREAM_TIMEOUT", nil},
		{"bad bool", merge(minimal, "RATELIMIT_FAIL_OPEN", "maybe"), "RATELIMIT_FAIL_OPEN", nil},
		{"bad pii mode", merge(minimal, "GUARD_PII_MODE", "shout"), "GUARD_PII_MODE", nil},
		{"threshold out of range", merge(minimal, "CACHE_SIMILARITY_THRESHOLD", "1.5"), "CACHE_SIMILARITY_THRESHOLD", nil},
		{"bad prices", merge(minimal, "PRICES_JSON", `[1]`), "PRICES_JSON", nil},
		{"vllm needs base url", merge(minimal, "MODEL_ROUTES", `{"local":["vllm","openai"]}`), "vllm is routed but has no base URL", nil},
		{"vllm without key is fine", merge(merge(minimal, "MODEL_ROUTES", `{"local":["vllm","openai"]}`), "VLLM_BASE_URL", "http://vllm:8000"), "", func(t *testing.T, c *Config) {
			require.Equal(t, []string{"vllm", "openai"}, c.ModelRoutes["local"])
		}},
		{"custom values parse", merge(merge(merge(minimal, "RETRY_MAX_ATTEMPTS", "5"), "RATELIMIT_FAIL_OPEN", "false"), "EMBEDDING_URL", "http://emb/v1/embeddings"), "", func(t *testing.T, c *Config) {
			require.Equal(t, 5, c.RetryMaxAttempts)
			require.False(t, c.RateLimitFailOpen)
			require.True(t, c.CacheEnabled())
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c, err := LoadFrom(lookup(tc.env))
			if tc.wantErr != "" {
				require.Error(t, err)
				require.Contains(t, err.Error(), tc.wantErr)
				return
			}
			require.NoError(t, err)
			if tc.check != nil {
				tc.check(t, c)
			}
		})
	}
}

func TestStringRedactsSecrets(t *testing.T) {
	t.Parallel()
	env := merge(merge(minimal, "DATABASE_URL", "postgres://user:hunter2@db:5432/gw"), "EMBEDDING_API_KEY", "emb-secret")
	c, err := LoadFrom(lookup(env))
	require.NoError(t, err)
	s := c.String()
	for _, secret := range []string{"secret-admin", "sk-ant", "sk-oai", "hunter2", "emb-secret"} {
		require.False(t, strings.Contains(s, secret), "String() leaked %q", secret)
	}
	require.Contains(t, s, "api.anthropic.com")
}

func merge(m map[string]string, k, v string) map[string]string {
	out := make(map[string]string, len(m)+1)
	for kk, vv := range m {
		out[kk] = vv
	}
	out[k] = v
	return out
}
