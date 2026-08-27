package server

import (
	"encoding/json"
	"net/http"
)

// errorBody is a superset of the OpenAI and Anthropic error envelopes so
// either client SDK can parse it.
type errorBody struct {
	Type  string      `json:"type"`
	Error errorDetail `json:"error"`
}

type errorDetail struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, typ, msg string) {
	writeJSON(w, status, errorBody{Type: "error", Error: errorDetail{Type: typ, Message: msg}})
}
