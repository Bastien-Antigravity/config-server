---
microservice: config-server
type: overview
status: active
tags:
- '#service/config-server'
- '#domain/configuration'
- '#domain/networking'
- '#zone/3-fleet'
- '#type/overview'
- '#state/active'
- '#ai/ignore'
---
# Features & Behavior: config-server

`config-server` is the authoritative configuration synchronization daemon and live discovery hub for the Bastien-Antigravity ecosystem.

## 🎯 Core Capabilities

### 1. Real-Time Dynamic Configuration Distribution
- **Protobuf Wire Protocol**: Communicates with fleet clients via SafeSocket (`auto-hello`) using the `ConfigMsg` schema from `distributed-config` (`GET_SYNC`, `PUT_SYNC`, `DELETE_SYNC`, `FULL_REFRESH`), echoing `request_id` on direct responses and stamping `server_epoch` + monotonic `Version` on all frames. `PUT_SYNC` rejects colliding `(IP, Port)` updates (`validateUniqueStoreEndpoints`) with `ConfigMsg_ERROR`.
- **Reliable FIFO Broadcasts & Direct Responses**: `ProcessRequestWithMeta` and non-blocking direct-response enqueue execute under `broadcastMu` so direct responses and broadcasts (`BROADCAST_SYNC` / `FULL_REFRESH`) stay strictly FIFO ordered. Broadcast bursts flag `needsRefresh = true` to elevate the next broadcast to `FULL_REFRESH` without disconnecting; full direct-response mailboxes call `mailbox.Close()` for clean `GET_SYNC` client recovery.
- **Client Synchronization & Gap Detection**: Clients fetch initial states via `GET_SYNC` and detect sequence gaps or server epoch changes from `(server_epoch, Version)`, triggering automatic `FULL_REFRESH` recovery.

### 2. Copy-On-Write In-Memory Store
- **Fast Read Architecture**: Uses `atomic.Pointer[ConfigMap]` with Copy-On-Write (COW): `Store.Get()` is 100% lock-free and zero-allocation (`BenchmarkStore_Get`), while `Store.GetWithVersion()` pairs snapshot and monotonic version with zero allocations under a brief `mu` lock (`BenchmarkStore_GetWithVersion`), alongside `atomic.Pointer[map[string]*clientMailbox]` for lock-free listener lookups.
- **Path-Copying Granular Mutations**: `store.UpdateSection()` (`BenchmarkStore_UpdateSection`) clones only the modified section map, structurally sharing all other sections across versions to minimize memory allocations. Monotonic revision counter tracks every state change.

### 3. Dynamic Service Registry & Auto-Discovery
- **Handshake Verification**: Authenticates connecting clients via SafeSocket dual-mode `auto-hello` (`tcp-hello` local / `tls-hello` mTLS) handshakes, extracting advertised service names (`FromName`) and listen addresses (`FromAddress`).
- **Dynamic Fleet Map**: Dispatches `BROADCAST_REGISTRY` containing all active service addresses (`name=address`) to allow microservices to discover peers without static DNS or proxy overhead.
- **Collision Resilience**: Automatically disambiguates duplicate service connections from the same host, ensuring multiple replica workers receive independent broadcast streams.

### 4. High-Performance Persistence
- **In-Memory `ACK` vs. Asynchronous Disk Flush**: `PUT_SYNC` / `DELETE_SYNC` return `ACK` after **in-memory** `Store` commit and schedule a debounced 1-second background flush (`TriggerSave()`), while `PersistConfig` (REST/gRPC/Telegram) and graceful shutdown commit synchronously via `SaveSync()`.
- **Write-to-Temp & Rename**: Uses `os.CreateTemp`, explicit `Sync()`, and atomic `os.Rename` to guarantee immunity from partial writes during sudden power loss or process crashes.

### 5. Multi-Channel Administration
- **REST & OpenMFE**: Hosts JSON REST API (`/api/v1/config/get`, `/set`, `/delete`, `/list`, `/reload`, `/persist`, `/status`, `/contracts`) on port `3308` and serves an encapsulated Shadow DOM micro-frontend (`/static/js/mfe-loader.js`).
- **gRPC Shadow Port**: Exposes `ConfigControlService` on port `3307` for typed RPC control and health checks.
- **Tele-Remote Integration**: Synchronizes dynamic interactive Telegram menus with `tele-remote` for mobile inspection and tweaking.
