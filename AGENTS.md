---
microservice: obsidian-brain
type: note
status: active
tags:
- '#service/obsidian-brain'
- '#type/note'
- '#state/active'
- '#zone/3-fleet'
---# AGENTS.md: config-server

## Service Mission & Architecture Role
`config-server` is the central configuration repository and real-time distributor for the Bastien-Antigravity ecosystem. It serves configuration profiles (e.g. `native.yaml`, `docker.yaml`), persists dynamic configuration state atomically, and pushes live config changes to connected client microservices over TCP, gRPC, and REST.

- **Exposed Capability**: `config_server`
  - **TCP Sync Protocol**: Port `3306` (`appConfig.GetListenAddr("config_server")`) — framed TCP distribution via `safe-socket`
  - **gRPC Shadow Port**: Port `3307` (`appConfig.GetGRPCListenAddr("config_server")`) — management and remote sync
  - **REST & OpenMFE**: Port `3308` (`appConfig.GetRESTAddr("config_server")`) — HTTP REST endpoints and OpenMFE micro-frontend host
- **Downstream Integrations**: `web-interface` (`127.0.0.1:5000` via dynamic MFE registration), `tele-remote` (Telegram control bot)
- **Shared Libraries**: `microservice-toolbox`, `universal-logger`, `distributed-config`, `safe-socket`
- **Configuration Link**: `standalone.yaml -> ../docker-deployment/modes/local/config/native.yaml`

## Key Build & Test Commands
```bash
# Build binary
go build -o bin/config-server ./cmd/config-server

# Run unit tests
go test -v ./...

# Run service locally
./bin/config-server

# Run with custom persistence store path
./bin/config-server --store /path/to/custom_store.json
```

## Internal Architecture & Subsystems
1. **Core & Store (`src/core`, `src/store`)**:
   - In-memory store using `atomic.Pointer[ConfigMap]` for 100% lock-free, zero-allocation reads (`Get()`), a brief `mu sync.Mutex` for zero-allocation paired snapshot+version reads (`GetWithVersion()`), path-copying `UpdateSection()` / `UpdateSectionWithVersion()`, and serialized `mu sync.Mutex` write transactions (`Replace()`, `ReplaceWithVersion()`, `UpdateAtomic()`, `UpdateAtomicWithOCC()`, `UpdateAtomicWithVersion()`).
   - Monotonic revision counter (`s.version atomic.Uint64`) incremented on every state mutation, enabling client sequence gap detection.
   - Debounced file persistence worker (1-second ticker) flushing dirty state to `config_store.json` asynchronously (`TriggerSave()`), with synchronous `SaveSync()` reserved for administrative `PersistConfig` and graceful shutdown.
2. **Network Layer (`src/server`)**:
   - Built on `safe-socket` dual-mode **`auto-hello`** (`auto-hello:config-server`) supporting same-machine `tcp-hello` and remote mTLS `tls-hello`, with handshake verification (`FromName`/`FromAddress`) and 10-minute idle timeouts.
   - Lock-free `atomic.Pointer[map[string]*clientMailbox]` listener map for zero-mutex listener lookup, paired with per-client non-blocking mailbox buffers (**buffer: 64 messages**) and dedicated writer goroutines.
   - **Broadcast & Direct-Response Ordering**: `ProcessRequestWithMeta` and non-blocking direct-response enqueue run together under `s.broadcastMu` for strict per-client FIFO ordering. Broadcast overflow flags `needsRefresh = true` to elevate the next broadcast to `FULL_REFRESH` without disconnecting; direct-response mailbox overflow calls `mailbox.Close()` so the client reconnects cleanly via `GET_SYNC`.
3. **Consistency, Endpoint Validation & Deletion Subsystems**:
   - **Protocol Correlation & Epochs**: Server generates a unique `server_epoch` per incarnation and attaches it to all responses and broadcasts; direct responses (`GET_SYNC`, `FULL_REFRESH`, `ACK`, `ERROR`) echo `request_id` (omitted on broadcasts). `ACK` confirms an **in-memory `Store` commit** (disk persistence is async/debounced).
   - **Opt-in OCC & Duplicate Endpoint Guard**: `PUT_SYNC` executes inside `UpdateAtomicWithVersion`, enforcing `validateUniqueStoreEndpoints` (rejecting colliding `IP:Port` payloads with `ConfigMsg_ERROR` without mutating state) and OCC when `version > 0` (`Cmd_ERROR` / HTTP 409 Conflict). `Controller.SetConfigWithOCC` (REST/gRPC/Telegram) uses `UpdateSectionWithVersion` when `expectedVersion == 0` and `UpdateAtomicWithVersion` when `expectedVersion > 0`.
   - **Clean Deletion Convergence**: Deletions via `DELETE_SYNC` or `"__DELETED__"` sentinel in `PUT_SYNC` automatically elevate broadcasts from delta `BROADCAST_SYNC` to a complete `FULL_REFRESH` snapshot, ensuring fleet-wide key purging.
4. **Control Interfaces (`src/grpc_control`, `src/rest`)**:
   - `grpc_control`: Exposes `ConfigControlService` for gRPC sync and update management.
   - `rest`: Serves REST routes (`/api/v1/config/{get,set,delete,list,reload,persist,status}`, `/api/v1/contracts`, `/api/v1/status`) with `expected_version` support, and hosts OpenMFE web assets (`/static/js/mfe-loader.js` with `#config-tabs-bar` Exchange Contract tabs).
5. **OpenMFE Dynamic Registration & Exchange Contracts**:
   - Auto-registers with `web-interface` via `toolbox_spec.PublishWithLifecycle(...)` (background infinite retry with exponential backoff), attaching authoritative `ExchangeContract` schemas (`config_server.proto` + `protoreflect` ConfigMsg IDL, SafeSocket TCP sync, REST API, TeleRemote client).
6. **Tele-Remote Integration (`src/telegram`)**:
   - Binds to `tele-remote` for live menu controls and configuration tweak callbacks.

## AI Development & Integration Guidelines
1. **Bootstrap Ritual**: Initialized using `toolbox_bootstrap.BootstrapService("config-server", "store")`. Never bypass the toolbox bootstrapper.
2. **Dynamic Port Resolution**: Always use the specific toolbox accessors:
   - `GetListenAddr("config_server")` for port `3306`
   - `GetGRPCListenAddr("config_server")` for port `3307`
   - `GetRESTAddr("config_server")` for port `3308`
   - NEVER hardcode host IP or port numbers.
3. **Encrypted Secrets**: Sensitive values stored in configurations must remain encrypted as `ENC(...)` tokens until runtime decryption via `appConfig.DecryptSecret()`.
4. **Header Ritual**: All Go source files MUST begin with the standard Triple-Block header (`ESSENTIAL PROCESS`, `DATA FLOW`, `KEY PARAMETERS`).
5. **Section Dividers**: Use `// -----------------------------------------------------------------------------` between exported methods and major sections.
6. **Graceful Shutdown**: All long-running workers (TCP server, gRPC service, persistence worker) must be registered with `toolbox_lifecycle.Manager` to flush state cleanly on `SIGINT`/`SIGTERM`.
7. **L1 Resilience & Infinite OpenMFE Registration Contract**: Publish OpenMFE `ServiceSpec` and `ExchangeContract` descriptors strictly via `toolbox_spec.PublishWithLifecycle(...)` (never hand-roll `/api/v1/register` HTTP retry loops); the toolbox publisher manages non-blocking infinite retries (`MaxRetries: -1`) and dynamic `web_interface` address resolution automatically.
8. **OCC, Endpoint Guard & Versioning Contract**: `PUT_SYNC` and `DELETE_SYNC` execute via `UpdateAtomicWithVersion` (enforcing `validateUniqueStoreEndpoints` on `PUT_SYNC` and OCC when `version > 0`); `Controller.SetConfigWithOCC` uses `UpdateSectionWithVersion` for `expectedVersion == 0` and `UpdateAtomicWithVersion` for `expectedVersion > 0`. Direct responses echo `request_id` and all protocol messages stamp `server_epoch` and monotonic `Version`. Remember `ACK` confirms an in-memory commit while disk flush is 1-second debounced async (`SaveSync()` for `PersistConfig`/shutdown).
9. **Deletion & Convergence Contract**: Deletions must trigger a `FULL_REFRESH` broadcast rather than delta merges, ensuring all client in-memory stores purge removed keys completely.
