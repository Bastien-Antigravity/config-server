package rest

// =============================================================================
// ESSENTIAL PROCESS:
// Implements the HTTP REST route handlers and OpenMFE static bundle serving
// for config-server, translating HTTP requests into interfaces.ConfigController calls.
//
// DATA FLOW:
// 1. Input: HTTP GET/POST/DELETE requests for /api/v1/config/*, /api/v1/status, and MFE assets.
// 2. Logic: Validates request payloads, delegates to ConfigController, and records WireTap telemetry.
// 3. Output: Formatted JSON HTTP responses and application/javascript MFE bundle.
//
// KEY PARAMETERS:
// - control: Unified interfaces.ConfigController abstraction.
// - mfeJS: Embedded OpenMFE custom element bundle (/static/js/mfe-loader.js).
// =============================================================================

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/Bastien-Antigravity/config-server/src/models"
	"github.com/Bastien-Antigravity/config-server/src/store"

	toolbox_wiretap "github.com/Bastien-Antigravity/microservice-toolbox/go/pkg/wiretap"
)

//go:embed mfe.js
var mfeJS string

// -----------------------------------------------------------------------------

// RegisterRoutes registers the REST routes to the provided mux.
func (h *RESTHandler) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/v1/config/get", h.handleGetConfig)
	mux.HandleFunc("/api/v1/config/set", h.handleSetConfig)
	mux.HandleFunc("/api/v1/config/delete", h.handleDeleteConfig)
	mux.HandleFunc("/api/v1/config/list", h.handleListConfig)
	mux.HandleFunc("/api/v1/config/reload", h.handleReloadConfig)
	mux.HandleFunc("/api/v1/config/persist", h.handlePersistConfig)
	mux.HandleFunc("/api/v1/config/status", h.handleStatus)
	mux.HandleFunc("/api/v1/status", h.handleStatus)
	mux.HandleFunc("/api/v1/contracts", h.handleContracts)

	mfeHandler := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(mfeJS))
	}
	mux.HandleFunc("/static/js/mfe-loader.js", mfeHandler)
	mux.HandleFunc("/static/mfe.js", mfeHandler)
}

// -----------------------------------------------------------------------------

func newHTTPControlResponse(success bool, message string, version uint64, errCode string) models.HTTPControlResponse {
	now := time.Now().UTC()
	return models.HTTPControlResponse{
		Success:      success,
		Message:      message,
		Version:      version,
		Timestamp:    now.Unix(),
		TimestampUTC: now.Format(time.RFC3339),
		ErrorCode:    errCode,
	}
}

// -----------------------------------------------------------------------------

func (h *RESTHandler) handleGetConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	section := r.URL.Query().Get("section")
	key := r.URL.Query().Get("key")

	if section == "" || key == "" {
		http.Error(w, "Missing section or key parameter", http.StatusBadRequest)
		return
	}

	val, ok, err := h.control.GetConfig(r.Context(), section, key)
	now := time.Now().UTC()
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		h.sendJSON(w, models.HTTPGetResponse{
			Success:      false,
			Value:        "",
			Version:      h.control.GetStoreVersion(r.Context()),
			Timestamp:    now.Unix(),
			TimestampUTC: now.Format(time.RFC3339),
		})
		return
	}

	h.sendJSON(w, models.HTTPGetResponse{
		Success:      ok,
		Value:        val,
		Version:      h.control.GetStoreVersion(r.Context()),
		Timestamp:    now.Unix(),
		TimestampUTC: now.Format(time.RFC3339),
	})
}

// -----------------------------------------------------------------------------

func (h *RESTHandler) handleSetConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	start := time.Now()
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)

	var req models.HTTPSetConfigRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid request body", http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(req.Section) == "" || strings.TrimSpace(req.Key) == "" {
		w.WriteHeader(http.StatusBadRequest)
		h.sendJSON(w, newHTTPControlResponse(false, "section and key are required", h.control.GetStoreVersion(r.Context()), "INVALID_ARGUMENT"))
		return
	}

	err := h.control.SetConfigWithOCC(r.Context(), req.Section, req.Key, req.Value, req.ExpectedVersion)
	if err != nil {
		if errors.Is(err, store.ErrVersionMismatch) {
			w.WriteHeader(http.StatusConflict)
			h.sendJSON(w, newHTTPControlResponse(false, "Optimistic concurrency conflict: version mismatch", h.control.GetStoreVersion(r.Context()), "VERSION_MISMATCH"))
		} else {
			w.WriteHeader(http.StatusInternalServerError)
			h.sendJSON(w, newHTTPControlResponse(false, fmt.Sprintf("Failed to update config: %v", err), h.control.GetStoreVersion(r.Context()), "UPDATE_FAILED"))
		}
		toolbox_wiretap.RecordEvent(r.RemoteAddr, "config_server", "REST", "HTTP/1.1 JSON", "/api/v1/config/set", "control", "inbound", req.Section+"."+req.Key, 0, float64(time.Since(start).Microseconds())/1000.0, true, false)
		return
	}

	toolbox_wiretap.RecordEvent(r.RemoteAddr, "config_server", "REST", "HTTP/1.1 JSON", "/api/v1/config/set", "control", "inbound", req.Section+"."+req.Key, 0, float64(time.Since(start).Microseconds())/1000.0, false, false)
	h.sendJSON(w, newHTTPControlResponse(true, "Configuration updated and broadcasted successfully", h.control.GetStoreVersion(r.Context()), ""))
}

// -----------------------------------------------------------------------------

func (h *RESTHandler) handleDeleteConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost && r.Method != http.MethodDelete {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	start := time.Now()
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)

	var req models.HTTPDeleteConfigRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid request body", http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(req.Section) == "" || strings.TrimSpace(req.Key) == "" {
		w.WriteHeader(http.StatusBadRequest)
		h.sendJSON(w, newHTTPControlResponse(false, "section and key are required", h.control.GetStoreVersion(r.Context()), "INVALID_ARGUMENT"))
		return
	}

	if err := h.control.DeleteConfig(r.Context(), req.Section, req.Key); err != nil {
		toolbox_wiretap.RecordEvent(r.RemoteAddr, "config_server", "REST", "HTTP/1.1 JSON", "/api/v1/config/delete", "control", "inbound", req.Section+"."+req.Key, 0, float64(time.Since(start).Microseconds())/1000.0, true, false)
		h.sendJSONStatus(w, http.StatusInternalServerError, newHTTPControlResponse(false, fmt.Sprintf("Failed to delete config: %v", err), h.control.GetStoreVersion(r.Context()), "DELETE_FAILED"))
		return
	}

	toolbox_wiretap.RecordEvent(r.RemoteAddr, "config_server", "REST", "HTTP/1.1 JSON", "/api/v1/config/delete", "control", "inbound", req.Section+"."+req.Key, 0, float64(time.Since(start).Microseconds())/1000.0, false, false)
	h.sendJSON(w, newHTTPControlResponse(true, "Configuration key deleted and FULL_REFRESH broadcasted", h.control.GetStoreVersion(r.Context()), ""))
}

// -----------------------------------------------------------------------------

func (h *RESTHandler) handleListConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	now := time.Now().UTC()
	config, err := h.control.ListConfig(r.Context())
	if err != nil {
		h.sendJSONStatus(w, http.StatusInternalServerError, models.HTTPListResponse{
			Success:      false,
			Version:      h.control.GetStoreVersion(r.Context()),
			Timestamp:    now.Unix(),
			TimestampUTC: now.Format(time.RFC3339),
		})
		return
	}

	data, err := json.Marshal(config)
	if err != nil {
		h.sendJSONStatus(w, http.StatusInternalServerError, models.HTTPListResponse{
			Success:      false,
			Version:      h.control.GetStoreVersion(r.Context()),
			Timestamp:    now.Unix(),
			TimestampUTC: now.Format(time.RFC3339),
		})
		return
	}

	h.sendJSON(w, models.HTTPListResponse{
		Success:      true,
		JsonConfig:   string(data),
		Version:      h.control.GetStoreVersion(r.Context()),
		Timestamp:    now.Unix(),
		TimestampUTC: now.Format(time.RFC3339),
	})
}

// -----------------------------------------------------------------------------

func (h *RESTHandler) handleReloadConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	start := time.Now()

	err := h.control.ReloadConfig(r.Context())
	if err != nil {
		toolbox_wiretap.RecordEvent(r.RemoteAddr, "config_server", "REST", "HTTP/1.1 JSON", "/api/v1/config/reload", "control", "inbound", "reload", 0, float64(time.Since(start).Microseconds())/1000.0, true, false)
		h.sendJSONStatus(w, http.StatusInternalServerError, newHTTPControlResponse(false, fmt.Sprintf("Failed to reload config: %v", err), 0, "RELOAD_FAILED"))
		return
	}

	toolbox_wiretap.RecordEvent(r.RemoteAddr, "config_server", "REST", "HTTP/1.1 JSON", "/api/v1/config/reload", "control", "inbound", "reload", 0, float64(time.Since(start).Microseconds())/1000.0, false, false)
	h.sendJSON(w, newHTTPControlResponse(true, "Configuration reloaded from disk", h.control.GetStoreVersion(r.Context()), ""))
}

// -----------------------------------------------------------------------------

func (h *RESTHandler) handlePersistConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	start := time.Now()

	err := h.control.PersistConfig(r.Context())
	if err != nil {
		toolbox_wiretap.RecordEvent(r.RemoteAddr, "config_server", "REST", "HTTP/1.1 JSON", "/api/v1/config/persist", "control", "inbound", "persist", 0, float64(time.Since(start).Microseconds())/1000.0, true, false)
		h.sendJSONStatus(w, http.StatusInternalServerError, newHTTPControlResponse(false, fmt.Sprintf("Failed to persist config: %v", err), 0, "PERSIST_FAILED"))
		return
	}

	toolbox_wiretap.RecordEvent(r.RemoteAddr, "config_server", "REST", "HTTP/1.1 JSON", "/api/v1/config/persist", "control", "inbound", "persist", 0, float64(time.Since(start).Microseconds())/1000.0, false, false)
	h.sendJSON(w, newHTTPControlResponse(true, "Configuration persisted synchronously to disk", 0, ""))
}

// -----------------------------------------------------------------------------

func (h *RESTHandler) handleStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	statusInfo, err := h.control.GetStatus(r.Context())
	if err != nil {
		now := time.Now().UTC()
		h.sendJSONStatus(w, http.StatusServiceUnavailable, models.HTTPStatusResponse{
			Healthy:      false,
			Status:       "Error",
			Timestamp:    now.Unix(),
			TimestampUTC: now.Format(time.RFC3339),
		})
		return
	}

	statusCode := http.StatusOK
	if !statusInfo.Healthy {
		statusCode = http.StatusServiceUnavailable
	}
	tsUTC := statusInfo.TimestampUTC
	if tsUTC == "" && statusInfo.Timestamp > 0 {
		tsUTC = time.Unix(statusInfo.Timestamp, 0).UTC().Format(time.RFC3339)
	}

	h.sendJSONStatus(w, statusCode, models.HTTPStatusResponse{
		Healthy:       statusInfo.Healthy,
		Status:        statusInfo.Status,
		Version:       statusInfo.Version,
		StoreVersion:  statusInfo.StoreVersion,
		Timestamp:     statusInfo.Timestamp,
		TimestampUTC:  tsUTC,
		ActiveClients: int32(statusInfo.ActiveClients),
		ClientNames:   statusInfo.ClientNames,
	})
}

// -----------------------------------------------------------------------------

func (h *RESTHandler) sendJSON(w http.ResponseWriter, data interface{}) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(data)
}

func (h *RESTHandler) sendJSONStatus(w http.ResponseWriter, statusCode int, data interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(statusCode)
	_ = json.NewEncoder(w).Encode(data)
}
