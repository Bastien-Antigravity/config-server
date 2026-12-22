---
microservice: config-server
type: session-state
status: active
tags:
- '#service/config-server'
- '#type/session-state'
- '#state/active'
- '#zone/3-fleet'
---

# AI Session State: config-server

Mission-ID: MISSION-AUTONOMOUS-001
Trace-ID: TRACE-AUTONOMOUS-001
Status: Active / Ready

## 2026-12-03 — Wave 1 SoC Architecture Restructuring
- Introduced `src/models/status.go` (`ConfigMap`, `StatusMetrics`) and `src/interfaces/controller.go` (`ConfigController`, `PeerBroadcaster`).
- Consolidated business orchestration into `src/core/` (`controller.go`, `controller_test.go`, `redactor.go`, `redactor_test.go`, `request_handler.go`), removing `src/helpers/` and `src/server/controller.go`.
- Decoupled `src/grpc_control/` from `src/server/`, and split `src/rest/rest_handler.go` (601L) into `src/rest/server.go` and `src/rest/handlers.go`.
- Verified: `go vet ./...`, `go test -race ./...`, `make build`, `GOWORK=off go build ./...`, `validate-compliance config-server --strict-imports --strict-lean` (`ALL CLEAR`).

---

## 2026-12-06 — Hybrid Distributed Security Phase 3 (`auto-hello` & gRPC Dynamic mTLS)
- Switched `src/server/server.go` (`:3306`) from `"tcp-hello"` to dual-mode `"auto-hello:config-server"` populated from `AppConfig.GetLocalTLSConfig("config_server")`.
- Wired `toolbox_network.NewDynamicTransportCredentials` onto `src/grpc_control/grpc_service.go` (`:3307`).
- Verified `go test -race ./...` and `validate-compliance config-server --strict-imports --strict-lean` (`ALL CLEAR`, 0 removed tests).

## 2026-12-07 — Native `auto` Mode Pre-Populated TLS Keypair Existence Check
- Updated `src/grpc_control/grpc_service.go` (`hasProvisionedTLSKeypair`) so `DynamicTransportCredentials` sets `Enabled: true` only when pre-populated `local.config_server.tls` files actually exist on disk in `auto` mode (while `strict`/`remote_only` still fail fast), and rebuilt `bin/config-server`.

## 2026-12-07 — Dead-Code Pruning (`staticcheck U1000`)
- Removed 4 unused unexported broadcast helpers (`broadcastConfigWithVersion`, `broadcastFullRefreshWithVersion`, `broadcastUpdate`, `broadcastUpdateWithVersion`) in `src/server/server.go` (superseded by `*Locked` methods).

## 2026-12-09 — Reproducible Lockfile-Exact Docker Build
- Refactored `Dockerfile` to drop floating `git clone -b develop` sibling clones, `ARG FLEET_SYNC_SHA`, and `go work init`, building directly from committed `go.mod`/`go.sum` with `ENV GOPRIVATE="github.com/Bastien-Antigravity/*" GOWORK=off`, `go mod download && go mod verify`, optional BuildKit `fleet_token` secret mount, and `CGO_ENABLED=0 GOOS=linux go build -trimpath`.

## 2026-12-14 — Protocol Correlation, FIFO Ordering & Server-Side Endpoint Collision Guard
- Added `request_id` echoing and process-lifetime `server_epoch` stamping across all direct responses and broadcasts (`src/core/request_handler.go`, `src/server/server.go`).
- Kept `broadcastMu` held across `ProcessRequestWithMeta` through non-blocking per-client mailbox insertion in `src/server/connection.go` for strict FIFO broadcast/response ordering.
- Seeded ecosystem `CommonConfig` keys (`brain_id`, `request_timeout_ms`, `tls_mode`, `log_level`, `wiretap_enabled`, `subject_prefix`) in `BuildBaselineConfig` (`src/core/controller.go`) and added server-side `validateUniqueStoreEndpoints` on `PUT_SYNC` rejecting colliding `IP:Port` updates without mutating memory or disk.
- Added `src/server/protocol_contract_test.go` and `TestProcessRequest_RejectsDuplicateEndpointPutSync`; verified `go test -race ./...` PASS and `validate-compliance --strict-imports --strict-lean` (`ALL CLEAR`).


---

## 2026-12-14 (UTC) — Code-vs-Documentation Parity & Zero-Overclaim Alignment (Mission: `CODE-DOC-PARITY-2026-12-14`)
- **Role**: `DocMaintainer` / `Sentinel` / `FleetCommander`
- **Summary**: Audited all repository docs (`README.md`, `ARCHITECTURE.md`, `AGENTS.md`, `quick-overview/{Architecture-Overview,Features-Behavior,Testing-Playbook}.md`) against source code truth:
  - Separated lock-free zero-alloc `Store.Get()` (`BenchmarkStore_Get`) from brief-mutex zero-alloc `Store.GetWithVersion()` (`BenchmarkStore_GetWithVersion`) and path-copying COW `Store.UpdateSection()` (`BenchmarkStore_UpdateSection`).
  - Updated transport from `tcp-hello` to dual-mode `auto-hello` (`auto-hello:config-server`), fixed `GetGRPCListenAddr`, `Store` method names (`Replace`, `UpdateAtomicWithVersion`, etc.), `mu` / `listenersLock` field names, 64-slot mailbox sizing, `core.Controller` (`interfaces.ConfigController`) vs `server.Server` (`interfaces.PeerBroadcaster`), and `toolbox_spec.PublishWithLifecycle`.
  - Explicitly documented `request_id` echo, `server_epoch`, `broadcastMu` FIFO ordering (broadcast `needsRefresh` vs direct-response full-buffer `mailbox.Close()`), `validateUniqueStoreEndpoints` on `PUT_SYNC`, and in-memory `ACK` vs 1-second debounced async persistence (`SaveSync` on `PersistConfig`/shutdown).


---

## 2026-12-22 (UTC) — Shared gRPC TLS Credentials Adoption (Mission: `ECOSYSTEM-STABILIZATION-2026-12-22`)
- **Summary**: Adopted `toolbox_network.NewAppConfigServerCredentialsOption` in `src/grpc_control/grpc_service.go`, removing duplicate local TLS keypair/policy setup (`go test -race ./src/grpc_control/...` green, `0` audit errors/advisories).
