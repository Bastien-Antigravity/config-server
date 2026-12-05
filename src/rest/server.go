package rest

// =============================================================================
// ESSENTIAL PROCESS:
// Manages the HTTP REST management server lifecycle, dynamic bearer token
// authentication, and trusted CORS origin allowlisting for config-server.
//
// DATA FLOW:
// 1. Input: Incoming HTTP requests and AppConfig live security updates.
// 2. Logic: Validates Origin headers, enforces bearer token auth on mutating
//    endpoints, and routes approved requests into the REST handler mux.
// 3. Output: HTTP server responses and graceful shutdown via Stop().
//
// KEY PARAMETERS:
// - control: Unified interfaces.ConfigController abstraction.
// - apiToken / allowedOrigins: Lock-free atomic security policies.
// =============================================================================

import (
	"context"
	"crypto/subtle"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Bastien-Antigravity/config-server/src/interfaces"

	toolbox_config "github.com/Bastien-Antigravity/microservice-toolbox/go/pkg/config"
	unilog_interfaces "github.com/Bastien-Antigravity/universal-logger/src/interfaces"
)

// -----------------------------------------------------------------------------

// RESTHandler handles HTTP management requests and security middleware.
type RESTHandler struct {
	logger         unilog_interfaces.Logger
	control        interfaces.ConfigController
	appConfig      *toolbox_config.AppConfig
	server         *http.Server
	mu             sync.Mutex
	apiToken       atomic.Pointer[string]
	allowedOrigins atomic.Pointer[map[string]bool]
}

// -----------------------------------------------------------------------------

// NewRESTHandler creates a new RESTHandler instance.
func NewRESTHandler(control interfaces.ConfigController, logger unilog_interfaces.Logger) *RESTHandler {
	return &RESTHandler{
		logger:  logger,
		control: control,
	}
}

// -----------------------------------------------------------------------------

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

// -----------------------------------------------------------------------------

// StartServer starts an HTTP server for the REST API on the specified address (e.g. "127.0.0.1:3308" or ":3308").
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
