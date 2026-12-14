---
microservice: config-server
type: architecture
status: active
tags:
- '#service/config-server'
- '#domain/configuration'
- '#domain/networking'
- '#zone/3-fleet'
- '#type/architecture'
- '#state/active'
---

# Config Server Architecture

This document provides a technical deep-dive into the architecture of the `config-server` project.

## High-Level Overview

The Config Server is designed as a centralized, high-performance configuration management system. Its primary goals are:
- **Atomicity**: Configuration updates are atomic (Copy-On-Write) to prevent partial reads or half-migrated states.
- **Real-Time Distribution**: Updates are pushed to connected clients immediately via non-blocking mailboxes.
- **Reliability**: Uses a robust framed TCP protocol with handshake verification and instance-aware identity management.

## Component Architecture

```mermaid
graph TD
    Client[Client Application] <-->|TCP/Safe-Socket| ServerSocket(Server Listener)
    ServerSocket -->|Accept| ConnectionHandler(Connection Handler)
    ConnectionHandler -->|ReadMessage| RequestHandler(Core / ProcessRequest)
    
    subgraph "Server Core"
        RequestHandler <-->|atomic.Pointer + COW| Store(In-Memory Store)
        RequestHandler -->|Trigger| Persistence(Persistence Worker)
        RequestHandler -->|Trigger| Broadcaster(Broadcast Manager)
    end
    
    Broadcaster -->|Buffered Push| ConnectionHandler
    Persistence <-->|Debounced 1s Write| Disk[config_store.json]
```
### 1. Network Layer (`safe-socket`)
The server delegates low-level networking to the **[safe-socket](https://github.com/Bastien-Antigravity/safe-socket)** library.
- **Profile**: Dual-mode `auto-hello` (`auto-hello:config-server`) supporting same-machine `tcp-hello` and remote mTLS `tls-hello` on port `3306`.
- **Shadow Port Protocol**: In accordance with platform standards, gRPC services are exposed on the **Shadow Port** (Base Port + 1).
  - TCP Management Port: `3306`
  - gRPC Sync Port: `3307`
- **Features**:
  - **Handshake**: Enforces an identity exchange (`FromName`/`FromAddress`) immediately after connection.
  - **Framing**: Handled via `ReadMessage()`, ensuring complete protocol frames are processed.
  - **Resource Management**: Implements a 10-minute `IdleTimeout` to prune zombie connections.
  - **Reconnection**: Handled by the client-side of the library.

### 2. Server Logic (`src/server`)
- **Lifecycle**: `Server.Start()` initializes the listener (`atomic.Pointer[factory.Socket]`) and starts the 1-second background `persistenceWorker` (which re-marks state dirty on save failure for automatic retry on the next tick).
- **Broadcast & Mailbox Ordering System**: Uses a lock-free `atomic.Pointer[map[string]*clientMailbox]` listener table paired with `broadcastMu`-serialized delivery and a **Lifecycle-Safe Per-Client Mailbox Pattern** (buffer: 64 messages, paired with a `done chan struct{}` closed via `sync.Once`). `BroadcastConfig`, `BroadcastFullRefresh`, and `broadcastRegistry()` dereference the immutable listener map, sorting `active_services` and `service_addresses` deterministically via `sort.Strings` and selecting on `<-mailbox.done` so disconnected clients are skipped without ever closing `mailbox.send`. Outgoing writes run in dedicated goroutines to prevent slow clients from stalling the server:
  - **Broadcast Overflow (`server.go`)**: If a client's 64-slot mailbox is transiently full during a broadcast, the server sets `needsRefresh = true` and elevates the next broadcast for that client to `FULL_REFRESH` without dropping the socket.
  - **Direct-Response FIFO Ordering & Overflow (`connection.go`)**: `core.ProcessRequestWithMeta` and non-blocking direct-response mailbox insertion execute together under `s.broadcastMu` so broadcasts and direct responses (`GET_SYNC`, `FULL_REFRESH`, `ACK`, `ERROR`) stay strictly FIFO ordered per client without blocking `broadcastMu`. If a client's mailbox is full when enqueueing a direct response, the server closes that mailbox (`mailbox.Close()`) so the client reconnects cleanly with a fresh `GET_SYNC` snapshot.
- **Identity Management**: Uses stable `Service-Endpoint` (`FromName-FromAddress`) identification. `addListener` and `removeListener` serialize map Copy-On-Write updates via `listenersLock` and use pointer comparison to protect against "ghost disconnections" during rapid service restarts.

### 3. Core Logic (`src/core`)
- **Request Processing**: `ProcessRequestWithMeta` (with backward-compatible wrappers `ProcessRequestWithVersion` and `ProcessRequest`) deserializes `ConfigMsg` (Protobuf) and interacts with the Store, supporting `GET_SYNC`, `PUT_SYNC`, `DELETE_SYNC`, and `FULL_REFRESH`. Every direct response echoes `request_id` and stamps the server incarnation `server_epoch` and monotonic `Version`; `PUT_SYNC` enforces server-side duplicate `(IP, Port)` validation (`validateUniqueStoreEndpoints`) before committing.
- **Lean Deletions**: Deletions can be executed either via dedicated `DELETE_SYNC` or by passing a `"__DELETED__"` sentinel in standard `PUT_SYNC` delta payloads. Detecting a deletion automatically triggers a `FULL_REFRESH` broadcast so clients purge removed keys.
- **In-Memory `ACK` vs. Asynchronous Disk Persistence**: `PUT_SYNC` and `DELETE_SYNC` return `ACK` upon **in-memory** `Store` commit and mark state `dirty` (`TriggerSave()`), which the 1-second background worker persists atomically to `config_store.json`. Synchronous disk durability (`SaveSync()`) is executed by administrative `PersistConfig` calls and graceful shutdown.

### 4. Storage Layer (`src/store`)
- **Data Structure**: `ConfigMap` (`map[string]map[string]string`) held in an `atomic.Pointer[ConfigMap]`, paired with an atomic `version atomic.Uint64` revision counter.
- **Concurrency & Path-Copying COW**:
  - Uses `atomic.Pointer[ConfigMap]` for 100% lock-free, zero-allocation reads (`Store.Get()`), a brief `mu sync.Mutex` for zero-allocation paired snapshot+version reads (`Store.GetWithVersion()`), and `mu sync.Mutex` to serialize Copy-On-Write mutations (`Replace`, `ReplaceWithVersion`, `UpdateAtomic`, `UpdateAtomicWithOCC`, `UpdateAtomicWithVersion`, `UpdateSection`, `UpdateSectionWithVersion`).
  - **Path-Copying Granular Mutations**: `store.UpdateSection()` clones only the specific section map being modified, structurally sharing all other untouched sections across versions to minimize memory allocations.
  - **Granular ApplyUpdates**: Delta merges clone only sections present in the delta payload, retaining shared pointers for all untouched sections.
- **Persistence**: Debounced 1-second atomic worker flushes dirty state and monotonic revision (`__store_version__`) via `pm.SaveWithVersion()`, while synchronous atomic commit (`SaveSync()`) is used by administrative `PersistConfig` RPCs/REST calls and graceful shutdown via `toolbox_lifecycle.Manager`.

### 5. Unified Controller Interface (`src/core/controller.go`)
To prevent package cycles and maintain protocol-agnostic business logic, all management actions are defined inside `interfaces.ConfigController` (re-exported as `core.ConfigController`):
- **`GetConfig` / `SetConfig` / `SetConfigWithOCC` / `DeleteConfig`**: Interface methods for atomic value updates and deletions.
- **`ListConfig`**: Returns a merged configuration map of active overrides and static base YAML settings (e.g., `common`, `capabilities`).
- **`ReloadConfig` / `PersistConfig` / `GetStatus`**: Unified hooks for reloading, saving, and auditing runtime health.
This interface is implemented by `core.Controller` (`src/core/controller.go`), which coordinates `store.Store`, `store.PersistenceManager`, and `interfaces.PeerBroadcaster` (implemented by `server.Server`).

### 6. Decoupled Delivery Adapters
The management interfaces are designed as pluggable, decoupled adapters depending strictly on the `core.ConfigController` interface:
- **gRPC Adapter (`src/grpc_control`)**: Implements `ConfigControlServiceServer`, translating protobuf requests to controller method calls.
- **REST Adapter (`src/rest`)**: Exposes JSON endpoints under `/api/v1/config/` for external dashboards (e.g., the Web Interface).
- **Telegram / Tele-Remote (`src/telegram`)**: Encapsulates dynamic menu orchestration (`MenuManager`) and connection handshakes, keeping `main.go` completely free of presentation logic.

## Data Flow

### Configuration Update Flow
1. **Client** sends `PUT_SYNC` message with new section/key/value pairs.
2. **Server** receives payload via `ReadMessage()` and passes it to `core.ProcessRequest`.
3. **Core** applies updates to a **sandbox copy** of the current configuration.
4. **Store** commits the new version if the update function succeeds (`BenchmarkStore_Get`, `BenchmarkStore_UpdateSection`).
5. **Persistence** marks the state as `dirty`. The background worker performs an atomic write to `config_store.json` on the next ticker cycle (1s), while explicit `PersistConfig` calls commit synchronously via `SaveSync()`.
6. **Broadcaster** constructs a version-stamped `BROADCAST_SYNC` delta message (or `FULL_REFRESH` on key deletions) under `broadcastMu` and pushes it into each client's 64-slot mailbox.

### Client Handshake & Auto-Discovery Flow
1. **Client** connects using SafeSocket (with `auto-hello`, `tcp-hello`, or `tls-hello`).
2. **Safe-Socket** executes the handshake exchange (`HelloMsg`).
3. **Server** validates identity (`FromName`) and captures the advertised inbound service address (`FromAddress`).
4. **Server** registers a new `clientMailbox` containing `name` and `serviceAddress`.
5. **Server** dispatches `BROADCAST_REGISTRY` containing both active services and dynamic service addresses (`service_addresses: ["name=address"]`).
6. **Server** enters the `ReadMessage()` loop.

## Dependencies

- **distributed-config**: Provides the `ConfigMsg` Protobuf definitions and configuration schemas.
- **safe-socket**: Handles TCP transport, framing, and strict connection validity.
- **universal-logger**: Provides centralized, structured logging for all layers.
