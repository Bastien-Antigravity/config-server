---
microservice: config-server
type: repository
status: active
language: go
tags:
- '#service/config-server'
- '#domain/configuration'
- '#domain/networking'
- '#zone/3-fleet'
- '#type/repository'
- '#state/active'
---

# Config Server

Config Server is a lightweight, high-performance configuration management service designed for real-time applications. It provides a centralized store for configuration data, capable of persisting changes to disk and broadcasting updates to connected clients instantly.

## Features

- **Dynamic Service Registry & Discovery**: Automatically maps incoming client nodes and their advertised listening addresses (`ServiceAddress`). Deterministically sorted address mappings (`service_addresses`) and active client names (`active_services`) are broadcast across the fleet via `BROADCAST_REGISTRY` to enable dynamic service-to-service routing without static configuration.
- **Persistent Storage**: Backed by a human-readable JSON file (default: `config_store.json`) with debounced 1-second atomic writes, versioned envelope tracking (`__store_version__`), synchronous administrative commits (`PersistConfig`), automatic retry on transient disk failures, and strict error propagation on reload.
- **Read-Fast Architecture**: Uses `atomic.Pointer[ConfigMap]` with Copy-On-Write (COW) semantics: `Store.Get()` provides 100% lock-free, zero-allocation reads (`BenchmarkStore_Get`), `Store.GetWithVersion()` pairs the snapshot and monotonic version with zero allocations under a brief mutex (`BenchmarkStore_GetWithVersion`), and `Store.UpdateSection()` performs path-copying single-section COW updates (`BenchmarkStore_UpdateSection` in `src/store/store_test.go`). Listener fan-out uses `atomic.Pointer[map[string]*clientMailbox]` with lifecycle-safe `done` channels.
- **Reliable Transport**: Built on **[safe-socket](https://github.com/Bastien-Antigravity/safe-socket)** using the dual-mode **`auto-hello`** (`auto-hello:config-server`) profile, accepting same-machine `tcp-hello` and remote mTLS `tls-hello` connections on port `3306` with identity handshakes.
- **Generic Protobuf Messaging**: Uses the `ConfigMsg` schema from `distributed-config` for high-performance binary serialization.
- **Standalone Mode**: Can run with local configuration or integrate into a distributed system.
 
## 🛡️ Feature Specs & Governance (BDD)
The behavior of this microservice is governed by strict specifications in the **Obsidian Brain**:
- **Handshake & Identity**: [FEAT-001: Mutual Identity Handshake](../obsidian-brain/02-Business-BDD/02-Behavior-Specs/config-server/FEAT-001-Handshake-Identity.md)
- **Atomic State Swap**: [FEAT-002: Atomic State Swap](../obsidian-brain/02-Business-BDD/02-Behavior-Specs/config-server/FEAT-002-Atomic-State-Swap.md)
- **Broadcast Propagation**: [FEAT-003: Broadcast Propagation](../obsidian-brain/02-Business-BDD/02-Behavior-Specs/config-server/FEAT-003-Broadcast-Propagation.md)
- **Persistence Safety**: [FEAT-004: Configuration Persistence & Recovery](../obsidian-brain/02-Business-BDD/02-Behavior-Specs/config-server/FEAT-004-Persistence-Safety.md)

## Architecture

For a detailed deep-dive into the system design, components, and data flow, please refer to [ARCHITECTURE.md](ARCHITECTURE.md).

The project is structured into three main layers:

- **Network Layer**: Leverages `safe-socket` lib for connection management, framing (`ReadMessage`), and handshakes.
- **Core Logic** (`src/core`, `src/server`): Manages request processing (`ProcessRequest`), client mailbox lifecycle, and background persistence.
- **Storage Layer** (`src/store`): Provides a thread-safe, in-memory configuration store using COW for maximum performance.

## Getting Started

### Prerequisites

- Go 1.25 or higher

### Installation

1. Clone the repository:
   ```bash
   git clone <repository-url>
   cd config-server
   ```

2. Build the server:
   ```bash
   go build -o bin/config-server ./cmd/config-server
   ```

### Usage

Run the server using the compiled executable. Network capabilities (ports, IPs) are resolved dynamically via `microservice-toolbox` and `distributed-config` (`standalone.yaml -> ../docker-deployment/modes/local/config/native.yaml`):

- **TCP Sync Protocol**: Port `3306` (`appConfig.GetListenAddr("config_server")`) — framed TCP distribution via `safe-socket`
- **gRPC Shadow Port**: Port `3307` (`appConfig.GetGRPCListenAddr("config_server")`) — management and remote sync
- **REST & OpenMFE**: Port `3308` (`appConfig.GetRESTAddr("config_server")`) — HTTP REST endpoints and OpenMFE micro-frontend host

```bash
# Run locally with default persistence store (config_store.json)
./bin/config-server

# Run with custom persistence store path
./bin/config-server --store /path/to/custom_store.json
```

## API Protocol

The server communicates using the **Safe-Socket** dual-mode **`auto-hello`** profile (`auto-hello:config-server`), accepting same-machine `tcp-hello` and remote mTLS `tls-hello` connections on port `3306`:

1.  **Handshake**: Clients must perform a handshake sending their Identity (`FromName` / `FromAddress`) upon connection.
2.  **Framing**: Handled natively via `ReadMessage()`.
3.  **Payload**: The body is a serialized `ConfigMsg` Protocol Buffer message carrying `Command`, `Payload`, `Version`, `request_id`, and `server_epoch`. Direct responses (`GET_SYNC`, `FULL_REFRESH`, `ACK`, `ERROR`) echo `request_id` and stamp `server_epoch`; server broadcasts (`BROADCAST_SYNC`, `FULL_REFRESH`, `BROADCAST_REGISTRY`) stamp `server_epoch` without a `request_id`.

### Supported Operations

- **Get Config / Full Refresh**: Retrieve the current in-memory configuration (`GET_SYNC`, `FULL_REFRESH`) stamped with `Version` and `server_epoch`.
- **Update Config**: Update specific sections/keys with optional Optimistic Concurrency Control (`PUT_SYNC`, REST `POST /api/v1/config/set`, gRPC `SetConfig`). `PUT_SYNC` enforces server-side `(IP, Port)` uniqueness (`validateUniqueStoreEndpoints`), returning `ConfigMsg_ERROR` without mutating memory or disk on endpoint collisions. Returning **`ACK` confirms an in-memory `Store` commit**; disk persistence to `config_store.json` is triggered asynchronously via the debounced 1-second worker (`TriggerSave`), while administrative `PersistConfig` and graceful shutdown flush synchronously via `SaveSync()`.
- **Delete Config**: Remove keys/sections atomically (`DELETE_SYNC`, `__DELETED__` sentinel, REST `POST /api/v1/config/delete`, gRPC `DeleteConfig`, OpenMFE & Telegram delete actions). Triggers an authoritative `FULL_REFRESH` broadcast.
- **Service Registration**: Triggered seamlessly on socket handshake (`BROADCAST_REGISTRY`).

## Project Structure

```
config-server/
├── cmd/
│   └── config-server/  # Application entry point
├── src/
│   ├── core/           # Request processing and ConfigController business logic
│   ├── grpc_control/   # Shadow Port gRPC management service & proto contracts
│   ├── helpers/        # Utility merge helpers (ApplyUpdates)
│   ├── rest/           # HTTP REST endpoints & OpenMFE Web Component bundle
│   ├── server/         # TCP daemon, mailbox pattern, and safe connection lifecycle
│   ├── store/          # In-memory COW store and debounced atomic persistence manager
│   └── telegram/       # Tele-Remote client integration and interactive menu manager
├── quick-overview/     # Modular system architectural summaries and test playbooks
└── config_store.json   # Default persistence file
```
