package interfaces

// =============================================================================
// ESSENTIAL PROCESS:
// Defines the core ConfigController and PeerBroadcaster contracts for config-server,
// decoupling REST, gRPC, and Telegram adapters from the SafeSocket TCP server.
//
// DATA FLOW:
// 1. Transport adapters invoke ConfigController methods implemented by src/core.
// 2. Core controller coordinates Store mutations and broadcasts via PeerBroadcaster.
//
// KEY PARAMETERS:
// - ConfigController: Unified interface for querying, mutating, reloading, and auditing.
// - PeerBroadcaster: Abstraction over TCP client mailboxes and persistence signaling.
// =============================================================================

import (
	"context"

	"github.com/Bastien-Antigravity/config-server/src/models"
)

// -----------------------------------------------------------------------------

// ConfigController defines the unified interface for configuration management.
type ConfigController interface {
	GetConfig(ctx context.Context, section, key string) (string, bool, error)
	SetConfig(ctx context.Context, section, key, value string) error
	SetConfigWithOCC(ctx context.Context, section, key, value string, expectedVersion uint64) error
	DeleteConfig(ctx context.Context, section, key string) error
	ListConfig(ctx context.Context) (models.ConfigMap, error)
	GetStoreVersion(ctx context.Context) uint64
	ReloadConfig(ctx context.Context) error
	PersistConfig(ctx context.Context) error
	GetStatus(ctx context.Context) (models.StatusInfo, error)
}

// -----------------------------------------------------------------------------

// PeerBroadcaster decouples core mutations from SafeSocket TCP client fan-out and dirty persistence.
type PeerBroadcaster interface {
	WithBroadcastLock(fn func() error) error
	BroadcastDelta(delta models.ConfigMap, version uint64)
	BroadcastFullRefreshSnapshot(snapshot models.ConfigMap, version uint64)
	TriggerSave()
	SaveSync() error
	ActiveClientStats() (int, []string)
	IsShuttingDown() bool
}
