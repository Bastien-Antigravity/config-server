---
microservice: config-server
type: overview
status: active
tags:
- '#service/config-server'
- '#domain/configuration'
- '#domain/architecture'
- '#zone/3-fleet'
- '#type/overview'
- '#state/active'
- '#ai/ignore'
---
# Architecture Overview: config-server

`config-server` decouples configuration state storage and real-time distribution from physical transport protocols through a layered, decoupled design.

## 🏗️ System Architecture

```
                    ┌────────────────────────┐
                    │  Fleet Microservices   │
                    └───────────┬────────────┘
                                │ SafeSocket TCP (3306)
                                ▼
┌──────────────────────────────────────────────────────────────────┐
│  src/server (Connection & Network Daemon)                        │
│   ├── Socket Listener (safe-socket dual-mode auto-hello)       │
│   ├── Dual-Loop Handler (Reader + Writer goroutines)             │
│   └── Per-Client Non-Blocking Mailboxes (buffer: 64 messages)    │
└───────────────────────────────┬──────────────────────────────────┘
                                │
                                ▼
┌──────────────────────────────────────────────────────────────────┐
│  src/core (Unified Business Logic)                               │
│   ├── ProcessRequestWithMeta (Protobuf ConfigMsg dispatcher)     │
│   └── ConfigController Interface                                 │
└───────┬───────────────────────┬──────────────────────────┬───────┘
        │                       │                          │
        ▼                       ▼                          ▼
┌──────────────┐       ┌─────────────────┐        ┌─────────────────┐
│ src/store    │       │ src/grpc_control│        │ src/rest        │
│ ├── In-Memory│       │ └── Port 3307   │        │ ├── Port 3308   │
│ │   COW Store│       │     gRPC Shadow │        │ └── OpenMFE     │
│ └── Atomic   │       │     Management  │        │     Shadow DOM  │
│     JSON Save│       └─────────────────┘        └─────────────────┘
└──────────────┘
```

## 🧩 Subsystem Breakdown

### 1. SafeSocket Dual-Loop Connection Model
- **Dual-Mode Handshake Authentication**: Every TCP connection on port `3306` uses `safe-socket` `auto-hello` (same-machine `tcp-hello` or remote mTLS `tls-hello`) and exchanges identity metadata (`FromName`, `FromAddress`).
- **Dedicated Lifecycle-Safe Mailbox Pattern & FIFO Ordering**: Each client receives an isolated channel (`chan []byte, buffer: 64`) paired with a `done chan struct{}` closed via `sync.Once`. `ProcessRequestWithMeta` and non-blocking direct-response enqueue execute atomically under `broadcastMu` so broadcasts and direct responses stay strictly FIFO ordered per client (`request_id` echoed on direct responses; `server_epoch` stamped on all frames). On broadcast saturation, the server flags `needsRefresh = true` to elevate the next broadcast to `FULL_REFRESH` without disconnecting; if the mailbox is full when enqueueing a direct response, the server closes the mailbox (`mailbox.Close()`) so the client reconnects cleanly via `GET_SYNC`.
- **`sync.Once` Coordinated Teardown**: Either side of the connection (reader error or writer socket failure) triggers a single-execution teardown that cleanly closes the socket, stops goroutines, and unregisters the client from `s.listeners` without channel panics.

### 2. Management Interfaces (gRPC, REST, OpenMFE)
- **gRPC Shadow Port (`3307`)**: Follows the Shadow Port Protocol (`Base Port + 1`). Serves `ConfigControlService` for typed administrative automation and gRPC health checks.
- **REST & OpenMFE Host (`3308`)**: Serves JSON endpoints under `/api/v1/config/` and `/api/v1/status`. Hosts `/static/js/mfe-loader.js`, dynamically mounting an isolated Web Component on `web-interface`.
- **Tele-Remote Integration**: Binds `MenuManager` to the `tele-remote` daemon over gRPC, mapping configuration sections into an interactive Telegram button tree.

### 3. Store & Persistence Layer
- **Copy-On-Write (COW) with Path-Copying**: `Store.Get()` is lock-free and zero-allocation; `Store.GetWithVersion()` acquires `mu` briefly for zero-allocation paired snapshot+version reads; `PUT_SYNC` validates unique `(IP, Port)` endpoints (`validateUniqueStoreEndpoints`) via `UpdateAtomicWithVersion`; `store.UpdateSection()` clones only modified sections while incrementing an atomic `uint64` version.
- **In-Memory `ACK` & Debounced 1-Second Persistence**: `ACK` confirms an in-memory `Store` commit; the background worker flushes dirty state every 1 second asynchronously (`TriggerSave()`), while synchronous disk commits (`SaveSync()`) run on administrative `PersistConfig` and graceful shutdown.
