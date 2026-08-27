package server

import (
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

// defaultUsageWindow is the report window when ?from/?to are absent.
const defaultUsageWindow = 24 * time.Hour

// adminAuth requires `Authorization: Bearer <ADMIN_TOKEN>`.
func (s *Server) adminAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || s.o.AdminToken == "" || subtle.ConstantTimeCompare([]byte(strings.TrimSpace(tok)), []byte(s.o.AdminToken)) != 1 {
			writeError(w, http.StatusUnauthorized, "authentication_error", "invalid admin token")
			return
		}
		next.ServeHTTP(w, r)
	})
}

type createKeyRequest struct {
	Name     string `json:"name"`
	RPMLimit int    `json:"rpm_limit"`
	TPMLimit int    `json:"tpm_limit"`
}

type createKeyResponse struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Key      string `json:"key"`
	RPMLimit int    `json:"rpm_limit"`
	TPMLimit int    `json:"tpm_limit"`
}

// createKey mints a key; the plaintext is returned once and only its hash is stored.
func (s *Server) createKey(w http.ResponseWriter, r *http.Request) {
	var req createKeyRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, s.o.MaxBodyBytes)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request_error", "invalid JSON body")
		return
	}
	if req.Name == "" {
		writeError(w, http.StatusBadRequest, "invalid_request_error", "name is required")
		return
	}
	if req.RPMLimit <= 0 {
		req.RPMLimit = s.o.DefaultLimits.RPM
	}
	if req.TPMLimit <= 0 {
		req.TPMLimit = s.o.DefaultLimits.TPM
	}
	key, plaintext, err := s.d.Keys.Create(r.Context(), req.Name, req.RPMLimit, req.TPMLimit)
	if err != nil {
		s.d.Log.Error("creating api key", "err", err)
		writeError(w, http.StatusInternalServerError, "api_error", "could not create key")
		return
	}
	writeJSON(w, http.StatusCreated, createKeyResponse{ID: key.ID, Name: key.Name, Key: plaintext, RPMLimit: key.RPMLimit, TPMLimit: key.TPMLimit})
}

// keyUsage reports cost per model for a key in [from, to) (RFC 3339 query params).
func (s *Server) keyUsage(w http.ResponseWriter, r *http.Request) {
	keyID := chi.URLParam(r, "id")
	to := time.Now()
	from := to.Add(-defaultUsageWindow)
	var err error
	if v := r.URL.Query().Get("from"); v != "" {
		if from, err = time.Parse(time.RFC3339, v); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_request_error", "from must be RFC 3339")
			return
		}
	}
	if v := r.URL.Query().Get("to"); v != "" {
		if to, err = time.Parse(time.RFC3339, v); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_request_error", "to must be RFC 3339")
			return
		}
	}
	rows, err := s.d.Usage.UsageByModel(r.Context(), keyID, from, to)
	if err != nil {
		s.d.Log.Error("usage query failed", "err", err, "key_id", keyID)
		writeError(w, http.StatusInternalServerError, "api_error", "could not read usage")
		return
	}
	var total float64
	for _, u := range rows {
		total += u.CostUSD
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"key_id":         keyID,
		"from":           from.UTC().Format(time.RFC3339),
		"to":             to.UTC().Format(time.RFC3339),
		"models":         nonNil(rows),
		"total_cost_usd": total,
	})
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
