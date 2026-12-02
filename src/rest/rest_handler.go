package rest

// =============================================================================
// ESSENTIAL PROCESS:
// Implements the HTTP REST management interface and OpenMFE micro-frontend host
// for config-server, exposing JSON API endpoints for querying, tweaking, and persisting configuration.
//
// DATA FLOW:
// 1. Input: HTTP GET/POST requests and CORS preflight options.
// 2. Logic: Delegates configuration actions to core.ConfigController, serves
//    embedded OpenMFE JavaScript web components, and formats JSON responses.
// 3. Output: JSON responses and application/javascript asset streams.
//
// KEY PARAMETERS:
// - control: Unified core.ConfigController abstraction.
// - mfeJS: Embedded OpenMFE custom element bundle (/static/js/mfe-loader.js).
// =============================================================================

import (
	"context"
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Bastien-Antigravity/config-server/src/core"
	"github.com/Bastien-Antigravity/config-server/src/store"

	toolbox_config "github.com/Bastien-Antigravity/microservice-toolbox/go/pkg/config"
	toolbox_wiretap "github.com/Bastien-Antigravity/microservice-toolbox/go/pkg/wiretap"
	unilog_interfaces "github.com/Bastien-Antigravity/universal-logger/src/interfaces"
)

//go:embed mfe.js
var mfeJS string

// -----------------------------------------------------------------------------
// RESTHandler handles HTTP management requests
// -----------------------------------------------------------------------------

type RESTHandler struct {
	logger         unilog_interfaces.Logger
	control        core.ConfigController
	appConfig      *toolbox_config.AppConfig
	server         *http.Server
	mu             sync.Mutex
	apiToken       atomic.Pointer[string]
	allowedOrigins atomic.Pointer[map[string]bool]
}

// -----------------------------------------------------------------------------

// NewRESTHandler creates a new RESTHandler instance
func NewRESTHandler(control core.ConfigController, logger unilog_interfaces.Logger) *RESTHandler {
	return &RESTHandler{
		logger:  logger,
		control: control,
	}
}

// SetAPIToken sets the expected bearer token for protected /api/v1/config/* routes.
// An empty string disables token enforcement.
func (h *RESTHandler) SetAPIToken(token string) {
	trimmed := strings.TrimSpace(token)
	h.apiToken.Store(&trimmed)
}

// SetAllowedOrigins sets the explicit allowlist of trusted browser Origin values.
// Passing an empty slice clears the explicit allowlist.
func (h *RESTHandler) SetAllowedOrigins(origins []string) {
	if len(origins) == 0 {
		h.allowedOrigins.Store(nil)
		return
	}
	allowed := make(map[string]bool, len(origins))
	for _, raw := range origins {
		norm := strings.TrimRight(strings.TrimSpace(raw), "/")
		if norm != "" {
			allowed[norm] = true
		}
	}
	h.allowedOrigins.Store(&allowed)
}

func (h *RESTHandler) refreshSecurityFromAppConfig(cfg *toolbox_config.AppConfig) {
	if cfg == nil {
		return
	}

	// 1. Resolve optional API token from local.config_server.api_token or capabilities.config_server.api_token
	var rawToken string
	if m, isMap := cfg.GetLocal("config_server").(map[string]interface{}); isMap {
		if tok, ok := m["api_token"].(string); ok {
			rawToken = strings.TrimSpace(tok)
		}
	}
	if rawToken == "" && cfg.Config != nil && cfg.Config.Capabilities != nil {
		if capMap, ok := cfg.Config.Capabilities["config_server"].(map[string]interface{}); ok {
			if tok, ok := capMap["api_token"].(string); ok {
				rawToken = strings.TrimSpace(tok)
			}
		}
	}
	if strings.HasPrefix(rawToken, "${") {
		rawToken = ""
	}
	if rawToken != "" {
		dec, err := cfg.DecryptSecret(rawToken)
		if err != nil {
			if h.logger != nil {
				h.logger.Error("RESTHandler: Failed to decrypt config_server api_token: %v", err)
			}
		} else {
			h.SetAPIToken(dec)
		}
	}

	// 2. Resolve trusted web_interface origins dynamically
	var origins []string
	if addr, err := cfg.GetListenAddr("web_interface"); err == nil && addr != "" {
		origins = append(origins, "http://"+addr, "https://"+addr)
		if strings.Contains(addr, ":") {
			parts := strings.SplitN(addr, ":", 2)
			port := parts[1]
			if port != "" {
				origins = append(origins, "http://localhost:"+port, "http://127.0.0.1:"+port)
			}
		}
	}
	if cfg.Config != nil && cfg.Config.Capabilities != nil {
		if wbMap, ok := cfg.Config.Capabilities["web_interface"].(map[string]interface{}); ok {
			if pubURL, ok := wbMap["public_url"].(string); ok && strings.TrimSpace(pubURL) != "" {
				origins = append(origins, strings.TrimSpace(pubURL))
			}
		}
	}
	h.SetAllowedOrigins(origins)
}

// SetAppConfig attaches the ecosystem AppConfig for live endpoint resolution in /api/v1/contracts
// and dynamic API token / trusted CORS origin enforcement.
func (h *RESTHandler) SetAppConfig(cfg *toolbox_config.AppConfig) {
	h.appConfig = cfg
	h.refreshSecurityFromAppConfig(cfg)
	if cfg != nil && cfg.Config != nil {
		cfg.OnLiveConfUpdate(func(_ map[string]interface{}) {
			h.refreshSecurityFromAppConfig(cfg)
		})
	}
}

// -----------------------------------------------------------------------------

// RegisterRoutes registers the REST routes to the provided mux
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

	// Serve embedded static files (OpenMFE Web Component bundles)
	mfeHandler := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		w.Write([]byte(mfeJS))
	}
	mux.HandleFunc("/static/js/mfe-loader.js", mfeHandler)
	mux.HandleFunc("/static/mfe.js", mfeHandler)
}

// -----------------------------------------------------------------------------

type httpGetResponse struct {
	Success      bool   `json:"success"`
	Value        string `json:"value"`
	Version      uint64 `json:"version,omitempty"`
	Timestamp    int64  `json:"timestamp"`
	TimestampUTC string `json:"timestamp_utc"`
}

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
		h.sendJSON(w, httpGetResponse{
			Success:      false,
			Value:        "",
			Version:      h.control.GetStoreVersion(r.Context()),
			Timestamp:    now.Unix(),
			TimestampUTC: now.Format(time.RFC3339),
		})
		return
	}

	h.sendJSON(w, httpGetResponse{
		Success:      ok,
		Value:        val,
		Version:      h.control.GetStoreVersion(r.Context()),
		Timestamp:    now.Unix(),
		TimestampUTC: now.Format(time.RFC3339),
	})
}

type httpSetConfigRequest struct {
	Section         string `json:"section"`
	Key             string `json:"key"`
	Value           string `json:"value"`
	ExpectedVersion uint64 `json:"expected_version,omitempty"`
}

type httpControlResponse struct {
	Success      bool   `json:"success"`
	Message      string `json:"message"`
	Version      uint64 `json:"version,omitempty"`
	Timestamp    int64  `json:"timestamp"`
	TimestampUTC string `json:"timestamp_utc"`
	ErrorCode    string `json:"error_code,omitempty"`
}

func newHTTPControlResponse(success bool, message string, version uint64, errCode string) httpControlResponse {
	now := time.Now().UTC()
	return httpControlResponse{
		Success:      success,
		Message:      message,
		Version:      version,
		Timestamp:    now.Unix(),
		TimestampUTC: now.Format(time.RFC3339),
		ErrorCode:    errCode,
	}
}

func (h *RESTHandler) handleSetConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	start := time.Now()
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)

	var req httpSetConfigRequest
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

type httpDeleteConfigRequest struct {
	Section string `json:"section"`
	Key     string `json:"key"`
}

func (h *RESTHandler) handleDeleteConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost && r.Method != http.MethodDelete {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	start := time.Now()
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)

	var req httpDeleteConfigRequest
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

type httpListResponse struct {
	Success      bool   `json:"success"`
	JsonConfig   string `json:"json_config"`
	Version      uint64 `json:"version,omitempty"`
	Timestamp    int64  `json:"timestamp"`
	TimestampUTC string `json:"timestamp_utc"`
}

func (h *RESTHandler) handleListConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	now := time.Now().UTC()
	config, err := h.control.ListConfig(r.Context())
	if err != nil {
		h.sendJSONStatus(w, http.StatusInternalServerError, httpListResponse{
			Success:      false,
			Version:      h.control.GetStoreVersion(r.Context()),
			Timestamp:    now.Unix(),
			TimestampUTC: now.Format(time.RFC3339),
		})
		return
	}

	data, err := json.Marshal(config)
	if err != nil {
		h.sendJSONStatus(w, http.StatusInternalServerError, httpListResponse{
			Success:      false,
			Version:      h.control.GetStoreVersion(r.Context()),
			Timestamp:    now.Unix(),
			TimestampUTC: now.Format(time.RFC3339),
		})
		return
	}

	h.sendJSON(w, httpListResponse{
		Success:      true,
		JsonConfig:   string(data),
		Version:      h.control.GetStoreVersion(r.Context()),
		Timestamp:    now.Unix(),
		TimestampUTC: now.Format(time.RFC3339),
	})
}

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

type httpStatusResponse struct {
	Healthy       bool     `json:"healthy"`
	Status        string   `json:"status"`
	Version       string   `json:"version"`
	StoreVersion  uint64   `json:"store_version,omitempty"`
	Timestamp     int64    `json:"timestamp"`
	TimestampUTC  string   `json:"timestamp_utc"`
	ActiveClients int32    `json:"active_clients"`
	ClientNames   []string `json:"client_names"`
}

func (h *RESTHandler) handleStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	statusInfo, err := h.control.GetStatus(r.Context())
	if err != nil {
		now := time.Now().UTC()
		h.sendJSONStatus(w, http.StatusServiceUnavailable, httpStatusResponse{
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

	h.sendJSONStatus(w, statusCode, httpStatusResponse{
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
	json.NewEncoder(w).Encode(data)
}

func (h *RESTHandler) sendJSONStatus(w http.ResponseWriter, statusCode int, data interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(statusCode)
	json.NewEncoder(w).Encode(data)
}

func isPublicRESTRoute(path string) bool {
	return strings.HasPrefix(path, "/static/") || path == "/api/v1/status" || path == "/api/v1/config/status" || path == "/api/v1/contracts"
}

func isSameHostOrigin(origin string, reqHost string) bool {
	if origin == "" || reqHost == "" {
		return false
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	return strings.EqualFold(u.Host, reqHost)
}

func (h *RESTHandler) isTrustedOrigin(origin string, reqHost string) bool {
	if origin == "" {
		return true
	}
	if isSameHostOrigin(origin, reqHost) {
		return true
	}
	if originsPtr := h.allowedOrigins.Load(); originsPtr != nil {
		norm := strings.TrimRight(origin, "/")
		if (*originsPtr)[norm] {
			return true
		}
	}
	return false
}

func extractBearerToken(r *http.Request) string {
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(auth) > 7 && strings.EqualFold(auth[:7], "Bearer ") {
		return strings.TrimSpace(auth[7:])
	}
	if apiKey := strings.TrimSpace(r.Header.Get("X-API-Key")); apiKey != "" {
		return apiKey
	}
	return ""
}

// -----------------------------------------------------------------------------

// Handler returns the REST API handler with route registration, CORS/Origin validation, and token authentication.
func (h *RESTHandler) Handler() http.Handler {
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := strings.TrimSpace(r.Header.Get("Origin"))
		originsPtr := h.allowedOrigins.Load()

		if origin != "" {
			if !h.isTrustedOrigin(origin, r.Host) {
				isMutation := r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodDelete
				if originsPtr != nil || isMutation {
					h.sendJSONStatus(w, http.StatusForbidden, newHTTPControlResponse(false, "Forbidden cross-origin request", 0, "FORBIDDEN_ORIGIN"))
					return
				}
			} else {
				w.Header().Set("Access-Control-Allow-Origin", origin)
				w.Header().Set("Vary", "Origin")
				w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS, PUT, DELETE")
				w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-API-Key")
			}
		} else if originsPtr == nil {
			w.Header().Set("Access-Control-Allow-Origin", "*")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS, PUT, DELETE")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-API-Key")
		}

		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusOK)
			return
		}

		if !isPublicRESTRoute(r.URL.Path) {
			if tokPtr := h.apiToken.Load(); tokPtr != nil && *tokPtr != "" {
				provided := extractBearerToken(r)
				if subtle.ConstantTimeCompare([]byte(provided), []byte(*tokPtr)) != 1 {
					w.Header().Set("WWW-Authenticate", "Bearer")
					h.sendJSONStatus(w, http.StatusUnauthorized, newHTTPControlResponse(false, "Unauthorized: valid bearer token required", 0, "UNAUTHORIZED"))
					return
				}
			}
		}

		mux.ServeHTTP(w, r)
	})
}

// StartServer starts a HTTP server for the REST API on the specified address (e.g. "127.0.0.1:3308" or ":3308").
func (h *RESTHandler) StartServer(addr string) error {
	if !strings.Contains(addr, ":") {
		addr = ":" + addr
	}
	h.logger.Info("Starting REST management server on %s", addr)

	h.mu.Lock()
	h.server = &http.Server{
		Addr:              addr,
		Handler:           h.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       5 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	server := h.server
	h.mu.Unlock()

	err := server.ListenAndServe()
	if err == http.ErrServerClosed {
		return nil
	}
	return err
}

// -----------------------------------------------------------------------------

// Stop gracefully shuts down the HTTP server.
func (h *RESTHandler) Stop(ctx context.Context) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.server != nil {
		h.logger.Info("Stopping REST management server...")
		return h.server.Shutdown(ctx)
	}
	return nil
}
