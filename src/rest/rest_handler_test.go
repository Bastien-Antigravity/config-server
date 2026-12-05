package rest

// =============================================================================
// ESSENTIAL PROCESS:
// Unit tests for the REST API handler, verifying routing, CORS headers,
// OpenMFE web asset serving, configuration mutations, and method rejection.
//
// DATA FLOW:
// 1. Input: Simulated HTTP requests generated via httptest.NewRequest.
// 2. Logic: Executes RESTHandler methods against mockControl and mockLogger.
// 3. Output: Validates HTTP status codes, headers, and JSON body payloads.
//
// KEY PARAMETERS:
// - mockControl: Mock implementation of core.ConfigController.
// - httptest.ResponseRecorder: Records output status and payload.
// =============================================================================

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Bastien-Antigravity/config-server/src/core"
	"github.com/Bastien-Antigravity/config-server/src/models"
	"github.com/Bastien-Antigravity/config-server/src/store"
	"github.com/Bastien-Antigravity/universal-logger/src/interfaces"
)

// -----------------------------------------------------------------------------

type mockLogger struct{}

func (m *mockLogger) Debug(format string, args ...any)                           {}
func (m *mockLogger) Info(format string, args ...any)                            {}
func (m *mockLogger) Warning(format string, args ...any)                         {}
func (m *mockLogger) Error(format string, args ...any)                           {}
func (m *mockLogger) Critical(format string, args ...any)                        {}
func (m *mockLogger) Stream(format string, args ...any)                          {}
func (m *mockLogger) Logon(format string, args ...any)                           {}
func (m *mockLogger) Logout(format string, args ...any)                          {}
func (m *mockLogger) Trade(format string, args ...any)                           {}
func (m *mockLogger) Schedule(format string, args ...any)                        {}
func (m *mockLogger) Report(format string, args ...any)                          {}
func (m *mockLogger) GetNotifQueue() <-chan *interfaces.NotifMessage             { return nil }
func (m *mockLogger) SetLocalNotifQueue(notifChan chan *interfaces.NotifMessage) {}
func (m *mockLogger) Log(level interfaces.Level, format string, args ...any)     {}
func (m *mockLogger) LogWithCaller(level interfaces.Level, msg, file, line, function, module string) {
}
func (m *mockLogger) SetLevel(level interfaces.Level)        {}
func (m *mockLogger) GetLevel() interfaces.Level             { return interfaces.LevelInfo }
func (m *mockLogger) SetCallerSkip(skip int)                 {}
func (m *mockLogger) SetMetadata(metadata map[string]string) {}
func (m *mockLogger) GetMetadata() map[string]string         { return nil }
func (m *mockLogger) AddMetadata(key, value string)          {}
func (m *mockLogger) Close()                                 {}

type mockControl struct {
	config         store.ConfigMap
	status         core.StatusInfo
	setRequests    []struct{ section, key, value string }
	reloadCalls    int
	persistCalls   int
	deleteRequests []struct{ section, key string }
	failSet        bool
	failDelete     bool
	failList       bool
	failReload     bool
	failPersist    bool
	failStatus     bool
}

func (m *mockControl) GetConfig(ctx context.Context, section, key string) (string, bool, error) {
	if sectionMap, ok := m.config[section]; ok {
		value, exists := sectionMap[key]
		return value, exists, nil
	}
	return "", false, nil
}

func (m *mockControl) SetConfig(ctx context.Context, section, key, value string) error {
	if m.failSet {
		return fmt.Errorf("simulated set failure")
	}
	m.setRequests = append(m.setRequests, struct{ section, key, value string }{section, key, value})
	return nil
}

func (m *mockControl) SetConfigWithOCC(ctx context.Context, section, key, value string, expectedVersion uint64) error {
	if expectedVersion == 999 {
		return store.ErrVersionMismatch
	}
	return m.SetConfig(ctx, section, key, value)
}

func (m *mockControl) GetStoreVersion(ctx context.Context) uint64 {
	return m.status.StoreVersion
}

func (m *mockControl) DeleteConfig(ctx context.Context, section, key string) error {
	if m.failDelete {
		return fmt.Errorf("simulated delete failure")
	}
	m.deleteRequests = append(m.deleteRequests, struct{ section, key string }{section, key})
	return nil
}

func (m *mockControl) ListConfig(ctx context.Context) (store.ConfigMap, error) {
	if m.failList {
		return nil, fmt.Errorf("simulated list failure")
	}
	return m.config, nil
}

func (m *mockControl) ReloadConfig(ctx context.Context) error {
	if m.failReload {
		return fmt.Errorf("simulated reload failure")
	}
	m.reloadCalls++
	return nil
}

func (m *mockControl) PersistConfig(ctx context.Context) error {
	if m.failPersist {
		return fmt.Errorf("simulated persist failure")
	}
	m.persistCalls++
	return nil
}

func (m *mockControl) GetStatus(ctx context.Context) (core.StatusInfo, error) {
	if m.failStatus {
		return core.StatusInfo{}, fmt.Errorf("simulated status failure")
	}
	return m.status, nil
}

func newTestHandler(t *testing.T, control *mockControl) http.Handler {
	t.Helper()
	return NewRESTHandler(control, &mockLogger{}).Handler()
}

func TestHandlerServesStaticMFEAndCORSPreflight(t *testing.T) {
	handler := newTestHandler(t, &mockControl{})

	req := httptest.NewRequest(http.MethodOptions, "/api/v1/config/list", nil)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected OPTIONS status 200, got %d", rr.Code)
	}
	if got := rr.Header().Get("Access-Control-Allow-Origin"); got != "*" {
		t.Fatalf("expected wildcard CORS origin, got %q", got)
	}

	// Test new MFE loader path
	req = httptest.NewRequest(http.MethodGet, "/static/js/mfe-loader.js", nil)
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected static MFE loader status 200, got %d", rr.Code)
	}
	if !bytes.Contains(rr.Body.Bytes(), []byte("config-server-mfe")) {
		t.Fatalf("expected static MFE loader body to contain custom element registration")
	}

	// Test legacy MFE path
	req = httptest.NewRequest(http.MethodGet, "/static/mfe.js", nil)
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected legacy MFE status 200, got %d", rr.Code)
	}
	if !bytes.Contains(rr.Body.Bytes(), []byte("config-server-mfe")) {
		t.Fatalf("expected legacy MFE body to contain custom element registration")
	}
}

func TestHandlerConfigEndpoints(t *testing.T) {
	control := &mockControl{
		config: store.ConfigMap{
			"timescale_db": map[string]string{"user": "dbuser"},
		},
		status: core.StatusInfo{
			Healthy:       true,
			Status:        "Running",
			Version:       "test",
			Timestamp:     123,
			ActiveClients: 2,
			ClientNames:   []string{"web-interface", "market-observer"},
		},
	}
	handler := newTestHandler(t, control)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/config/list", nil)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected list status 200, got %d", rr.Code)
	}
	var listResp models.HTTPListResponse
	if err := json.NewDecoder(rr.Body).Decode(&listResp); err != nil {
		t.Fatalf("failed to decode list response: %v", err)
	}
	if !listResp.Success || listResp.JsonConfig == "" {
		t.Fatalf("expected successful list response with json_config, got %+v", listResp)
	}

	body := bytes.NewBufferString(`{"section":"timescale_db","key":"password","value":"secret"}`)
	req = httptest.NewRequest(http.MethodPost, "/api/v1/config/set", body)
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected set status 200, got %d", rr.Code)
	}
	var setResp models.HTTPControlResponse
	if err := json.NewDecoder(rr.Body).Decode(&setResp); err != nil || !setResp.Success {
		t.Fatalf("failed to decode set response: %+v (err: %v)", setResp, err)
	}
	if _, err := time.Parse(time.RFC3339, setResp.TimestampUTC); err != nil {
		t.Fatalf("expected valid RFC3339 timestamp_utc on /set, got %q (%v)", setResp.TimestampUTC, err)
	}
	if len(control.setRequests) != 1 || control.setRequests[0].key != "password" {
		t.Fatalf("expected set request to be recorded, got %+v", control.setRequests)
	}

	req = httptest.NewRequest(http.MethodPost, "/api/v1/config/reload", nil)
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK || control.reloadCalls != 1 {
		t.Fatalf("expected reload status 200 and one call, got status=%d calls=%d", rr.Code, control.reloadCalls)
	}

	req = httptest.NewRequest(http.MethodPost, "/api/v1/config/persist", nil)
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK || control.persistCalls != 1 {
		t.Fatalf("expected persist status 200 and one call, got status=%d calls=%d", rr.Code, control.persistCalls)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/v1/status", nil)
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected status endpoint status 200, got %d", rr.Code)
	}
	var statusResp models.HTTPStatusResponse
	if err := json.NewDecoder(rr.Body).Decode(&statusResp); err != nil {
		t.Fatalf("failed to decode status response: %v", err)
	}
	if !statusResp.Healthy || statusResp.ActiveClients != 2 {
		t.Fatalf("unexpected status response: %+v", statusResp)
	}
	if _, err := time.Parse(time.RFC3339, statusResp.TimestampUTC); err != nil {
		t.Fatalf("expected valid RFC3339 timestamp_utc on /status, got %q (%v)", statusResp.TimestampUTC, err)
	}
}

func TestHandlerRejectsWrongMethods(t *testing.T) {
	handler := newTestHandler(t, &mockControl{})

	cases := []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/v1/config/list"},
		{http.MethodGet, "/api/v1/config/reload"},
		{http.MethodGet, "/api/v1/config/persist"},
		{http.MethodPost, "/api/v1/status"},
	}

	for _, tc := range cases {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		if rr.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s %s: expected 405, got %d", tc.method, tc.path, rr.Code)
		}
	}
}

func TestHandlerContractsEndpoint(t *testing.T) {
	handler := newTestHandler(t, &mockControl{
		status: core.StatusInfo{Healthy: true, Status: "Running", Version: "1.2.3", ClientNames: []string{"watchdog-127.0.0.1"}},
	})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/contracts", nil)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200 OK from /api/v1/contracts, got %d", rr.Code)
	}

	var env map[string]interface{}
	if err := json.NewDecoder(rr.Body).Decode(&env); err != nil {
		t.Fatalf("failed to decode contracts JSON: %v", err)
	}
	if env["service"] != "config_server" || env["reliable"] != true || env["exhaustive"] != true {
		t.Fatalf("unexpected contracts metadata: %+v", env)
	}
	contracts, _ := env["contracts"].([]interface{})
	if len(contracts) < 4 {
		t.Fatalf("expected >=4 contract types (rest, grpc, safesocket-protobuf, teleremote), got %d", len(contracts))
	}
}

// -----------------------------------------------------------------------------

func TestHandler_SetConfig_OCCConflict(t *testing.T) {
	control := &mockControl{}
	handler := newTestHandler(t, control)

	body := bytes.NewBufferString(`{"section":"app","key":"mode","value":"prod","expected_version":999}`)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/config/set", body)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	if rr.Code != http.StatusConflict {
		t.Fatalf("expected status 409 Conflict for OCC mismatch, got %d", rr.Code)
	}

	var resp models.HTTPControlResponse
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}
	if resp.ErrorCode != "VERSION_MISMATCH" {
		t.Fatalf("expected error code VERSION_MISMATCH, got %s", resp.ErrorCode)
	}
}

// -----------------------------------------------------------------------------

func TestHandler_DeleteConfigAndValidation(t *testing.T) {
	control := &mockControl{}
	handler := newTestHandler(t, control)

	// Missing section/key on set returns 400 Bad Request
	req := httptest.NewRequest(http.MethodPost, "/api/v1/config/set", bytes.NewBufferString(`{"section":"","key":"k","value":"v"}`))
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 Bad Request for empty section on set, got %d", rr.Code)
	}

	// Missing section/key on delete returns 400 Bad Request
	req = httptest.NewRequest(http.MethodPost, "/api/v1/config/delete", bytes.NewBufferString(`{"section":"app","key":""}`))
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 Bad Request for empty key on delete, got %d", rr.Code)
	}

	// Valid delete invokes Controller.DeleteConfig
	req = httptest.NewRequest(http.MethodPost, "/api/v1/config/delete", bytes.NewBufferString(`{"section":"app","key":"mode"}`))
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200 OK for delete, got %d", rr.Code)
	}
	if len(control.deleteRequests) != 1 || control.deleteRequests[0].section != "app" || control.deleteRequests[0].key != "mode" {
		t.Fatalf("expected delete request recorded, got %+v", control.deleteRequests)
	}

	// Oversized request body (>1 MB) is rejected with 400 Bad Request
	hugeVal := bytes.Repeat([]byte("a"), (1<<20)+1024)
	hugeBody := bytes.NewBufferString(`{"section":"app","key":"huge","value":"` + string(hugeVal) + `"}`)
	req = httptest.NewRequest(http.MethodPost, "/api/v1/config/set", hugeBody)
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 Bad Request for >1MB body, got %d", rr.Code)
	}
}

// -----------------------------------------------------------------------------

func TestHandler_BearerTokenAuthEnforcement(t *testing.T) {
	control := &mockControl{
		config: store.ConfigMap{"app": {"mode": "prod"}},
		status: core.StatusInfo{Healthy: true, Status: "Operational", Version: "1.0.0"},
	}
	rh := NewRESTHandler(control, &mockLogger{})
	rh.SetAPIToken("super-secret-fleet-token")
	handler := rh.Handler()

	// 1. Unauthenticated request to protected routes must fail with 401
	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/v1/config/list", ""},
		{http.MethodGet, "/api/v1/config/get?section=app&key=mode", ""},
		{http.MethodPost, "/api/v1/config/set", `{"section":"app","key":"k","value":"v"}`},
		{http.MethodPost, "/api/v1/config/delete", `{"section":"app","key":"k"}`},
		{http.MethodPost, "/api/v1/config/reload", ""},
		{http.MethodPost, "/api/v1/config/persist", ""},
	} {
		req := httptest.NewRequest(tc.method, tc.path, bytes.NewBufferString(tc.body))
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s without token: expected 401, got %d", tc.method, tc.path, rr.Code)
		}
	}

	// 2. Wrong bearer token must fail with 401
	req := httptest.NewRequest(http.MethodPost, "/api/v1/config/set", bytes.NewBufferString(`{"section":"app","key":"k","value":"v"}`))
	req.Header.Set("Authorization", "Bearer wrong-token")
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for wrong bearer token, got %d", rr.Code)
	}

	// 3. Valid Bearer token succeeds with 200
	req = httptest.NewRequest(http.MethodPost, "/api/v1/config/set", bytes.NewBufferString(`{"section":"app","key":"k","value":"v"}`))
	req.Header.Set("Authorization", "Bearer super-secret-fleet-token")
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200 with valid bearer token, got %d", rr.Code)
	}

	// 4. Public health/discovery/static routes remain accessible without token
	for _, pubPath := range []string{"/api/v1/status", "/api/v1/contracts", "/static/js/mfe-loader.js"} {
		pubReq := httptest.NewRequest(http.MethodGet, pubPath, nil)
		pubRR := httptest.NewRecorder()
		handler.ServeHTTP(pubRR, pubReq)
		if pubRR.Code != http.StatusOK {
			t.Fatalf("public route %s: expected 200 without token, got %d", pubPath, pubRR.Code)
		}
	}
}

// -----------------------------------------------------------------------------

func TestHandler_CrossOriginMutationRejected(t *testing.T) {
	control := &mockControl{
		status: core.StatusInfo{Healthy: true, Status: "Operational"},
	}
	rh := NewRESTHandler(control, &mockLogger{})
	rh.SetAllowedOrigins([]string{"http://127.0.0.1:5000"})
	handler := rh.Handler()

	// 1. Untrusted Origin on mutation must be rejected with 403 Forbidden
	req := httptest.NewRequest(http.MethodPost, "/api/v1/config/set", bytes.NewBufferString(`{"section":"app","key":"k","value":"v"}`))
	req.Host = "127.0.0.1:3308"
	req.Header.Set("Origin", "https://evil.example")
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("expected 403 Forbidden for untrusted Origin on POST /set, got %d", rr.Code)
	}

	req = httptest.NewRequest(http.MethodPost, "/api/v1/config/delete", bytes.NewBufferString(`{"section":"app","key":"k"}`))
	req.Host = "127.0.0.1:3308"
	req.Header.Set("Origin", "https://evil.example")
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("expected 403 Forbidden for untrusted Origin on POST /delete, got %d", rr.Code)
	}

	// 2. Trusted Origin succeeds with 200 OK and echoes exact Origin header
	req = httptest.NewRequest(http.MethodPost, "/api/v1/config/set", bytes.NewBufferString(`{"section":"app","key":"k","value":"v"}`))
	req.Host = "127.0.0.1:3308"
	req.Header.Set("Origin", "http://127.0.0.1:5000")
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200 OK for trusted Origin, got %d", rr.Code)
	}
	if got := rr.Header().Get("Access-Control-Allow-Origin"); got != "http://127.0.0.1:5000" {
		t.Fatalf("expected exact Access-Control-Allow-Origin header, got %q", got)
	}
}

// -----------------------------------------------------------------------------

func TestHandler_ControllerErrorsReturn5xx(t *testing.T) {
	control := &mockControl{
		failSet:     true,
		failDelete:  true,
		failList:    true,
		failReload:  true,
		failPersist: true,
		status:      core.StatusInfo{Healthy: false, Status: "Degraded"},
	}
	handler := newTestHandler(t, control)

	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/v1/config/list", ""},
		{http.MethodPost, "/api/v1/config/set", `{"section":"app","key":"k","value":"v"}`},
		{http.MethodPost, "/api/v1/config/delete", `{"section":"app","key":"k"}`},
		{http.MethodPost, "/api/v1/config/reload", ""},
		{http.MethodPost, "/api/v1/config/persist", ""},
	} {
		req := httptest.NewRequest(tc.method, tc.path, bytes.NewBufferString(tc.body))
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		if rr.Code != http.StatusInternalServerError {
			t.Fatalf("%s %s error: expected 500, got %d", tc.method, tc.path, rr.Code)
		}
	}

	// Unhealthy status must return 503 Service Unavailable
	req := httptest.NewRequest(http.MethodGet, "/api/v1/status", nil)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 for unhealthy status, got %d", rr.Code)
	}

	// GetStatus error must also return 503 Service Unavailable
	control.failStatus = true
	req = httptest.NewRequest(http.MethodGet, "/api/v1/status", nil)
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 for GetStatus error, got %d", rr.Code)
	}
}
