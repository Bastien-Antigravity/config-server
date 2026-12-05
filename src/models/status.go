package models

// =============================================================================
// ESSENTIAL PROCESS:
// Defines domain data structures and REST/status DTOs for config-server,
// including ConfigMap, StatusInfo, and HTTP request/response envelopes.
//
// DATA FLOW:
// 1. Store and Core operate on ConfigMap and StatusInfo.
// 2. REST and gRPC adapters serialize StatusInfo and HTTP DTOs to callers.
//
// KEY PARAMETERS:
// - ConfigMap: Two-level Section -> Key -> Value configuration dictionary.
// - StatusInfo: Health status, monotonic store version, and client telemetry.
// =============================================================================

// -----------------------------------------------------------------------------

// ConfigMap represents the configuration data structure (Section -> Key -> Value).
type ConfigMap map[string]map[string]string

// -----------------------------------------------------------------------------

// StatusInfo represents the server health and runtime statistics.
type StatusInfo struct {
	Healthy       bool     `json:"healthy"`
	Status        string   `json:"status"`
	Version       string   `json:"version"`
	StoreVersion  uint64   `json:"store_version"`
	Timestamp     int64    `json:"timestamp"`
	TimestampUTC  string   `json:"timestamp_utc"`
	ActiveClients int      `json:"active_clients"`
	ClientNames   []string `json:"client_names"`
}

// -----------------------------------------------------------------------------

// HTTPGetResponse models GET /api/v1/config/get JSON payloads.
type HTTPGetResponse struct {
	Success      bool   `json:"success"`
	Value        string `json:"value"`
	Version      uint64 `json:"version,omitempty"`
	Timestamp    int64  `json:"timestamp"`
	TimestampUTC string `json:"timestamp_utc"`
}

// HTTPSetConfigRequest models POST /api/v1/config/set request bodies.
type HTTPSetConfigRequest struct {
	Section         string `json:"section"`
	Key             string `json:"key"`
	Value           string `json:"value"`
	ExpectedVersion uint64 `json:"expected_version,omitempty"`
}

// HTTPDeleteConfigRequest models POST/DELETE /api/v1/config/delete request bodies.
type HTTPDeleteConfigRequest struct {
	Section string `json:"section"`
	Key     string `json:"key"`
}

// HTTPControlResponse models mutating REST control operation responses.
type HTTPControlResponse struct {
	Success      bool   `json:"success"`
	Message      string `json:"message"`
	Version      uint64 `json:"version,omitempty"`
	Timestamp    int64  `json:"timestamp"`
	TimestampUTC string `json:"timestamp_utc"`
	ErrorCode    string `json:"error_code,omitempty"`
}

// HTTPListResponse models GET /api/v1/config/list responses.
type HTTPListResponse struct {
	Success      bool   `json:"success"`
	JsonConfig   string `json:"json_config"`
	Version      uint64 `json:"version,omitempty"`
	Timestamp    int64  `json:"timestamp"`
	TimestampUTC string `json:"timestamp_utc"`
}

// HTTPStatusResponse models GET /api/v1/status and /api/v1/config/status responses.
type HTTPStatusResponse struct {
	Healthy       bool     `json:"healthy"`
	Status        string   `json:"status"`
	Version       string   `json:"version"`
	StoreVersion  uint64   `json:"store_version,omitempty"`
	Timestamp     int64    `json:"timestamp"`
	TimestampUTC  string   `json:"timestamp_utc"`
	ActiveClients int32    `json:"active_clients"`
	ClientNames   []string `json:"client_names"`
}
