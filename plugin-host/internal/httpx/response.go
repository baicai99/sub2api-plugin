package httpx

import (
	"encoding/json"
	"net/http"
)

// Envelope matches Sub2API's standard API response envelope.
type Envelope struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
	Reason  string `json:"reason,omitempty"`
}

// WriteJSON writes a success envelope with HTTP 200.
func WriteJSON(w http.ResponseWriter, data any) {
	WriteJSONStatus(w, http.StatusOK, data)
}

// WriteJSONStatus writes a success envelope with a custom HTTP status.
func WriteJSONStatus(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(Envelope{
		Code:    0,
		Message: "success",
		Data:    data,
	})
}

// WriteError writes a Sub2API-compatible error envelope.
func WriteError(w http.ResponseWriter, status int, reason, message string) {
	WriteErrorData(w, status, reason, message, nil)
}

// WriteErrorData writes a Sub2API-compatible error envelope with optional structured details in Data.
func WriteErrorData(w http.ResponseWriter, status int, reason, message string, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(Envelope{
		Code:    status,
		Message: message,
		Data:    data,
		Reason:  reason,
	})
}
