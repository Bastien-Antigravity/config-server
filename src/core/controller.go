package core

// =============================================================================
// ESSENTIAL PROCESS:
// Implements interfaces.ConfigController in src/core, decoupling domain
// configuration queries, Copy-On-Write mutations, OCC verification, baseline
// capability merging, and status reporting from the SafeSocket TCP server.
//
// DATA FLOW:
// 1. Input: Management requests from REST, gRPC, and Telegram adapters.
// 2. Logic: Mutates the in-memory Store atomically, delegates persistence and
//    broadcast fan-out to PeerBroadcaster, and resolves baseline AppConfig state.
// 3. Output: Normalized configuration values, StatusInfo snapshots, and errors.
//
// KEY PARAMETERS:
// - AppConfig: Ecosystem configuration facade providing static capability defaults.
// - Store: Atomic Copy-On-Write configuration store.
// - PeerBroadcaster: Optional TCP fan-out and dirty persistence coordinator.
// =============================================================================

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/Bastien-Antigravity/config-server/src/interfaces"
	"github.com/Bastien-Antigravity/config-server/src/models"
	"github.com/Bastien-Antigravity/config-server/src/store"

	toolbox_config "github.com/Bastien-Antigravity/microservice-toolbox/go/pkg/config"
	toolbox_version "github.com/Bastien-Antigravity/microservice-toolbox/go/pkg/version"
	unilog_interfaces "github.com/Bastien-Antigravity/universal-logger/src/interfaces"
)

// -----------------------------------------------------------------------------

// Re-export core contracts and models for convenience of downstream callers.
type ConfigController = interfaces.ConfigController
type StatusInfo = models.StatusInfo

// ServerVersion defines the fallback release version for minimal unit structs without AppConfig.
var ServerVersion = toolbox_version.Get()

// Ensure *Controller implements interfaces.ConfigController.
var _ interfaces.ConfigController = (*Controller)(nil)

// -----------------------------------------------------------------------------

// Controller implements interfaces.ConfigController over Store, PersistenceManager, and PeerBroadcaster.
type Controller struct {
	appConfig   *toolbox_config.AppConfig
	logger      unilog_interfaces.Logger
	store       *store.Store
	persistence *store.PersistenceManager
	broadcaster interfaces.PeerBroadcaster
}

// -----------------------------------------------------------------------------

// NewController constructs a core ConfigController backed by the provided store, persistence, and optional broadcaster.
func NewController(
	ac *toolbox_config.AppConfig,
	logger unilog_interfaces.Logger,
	st *store.Store,
	pm *store.PersistenceManager,
	broadcaster interfaces.PeerBroadcaster,
) *Controller {
	return &Controller{
		appConfig:   ac,
		logger:      logger,
		store:       st,
		persistence: pm,
		broadcaster: broadcaster,
	}
}

// -----------------------------------------------------------------------------

// GetConfig returns a specific configuration value from the dynamic store.
func (c *Controller) GetConfig(ctx context.Context, section, key string) (string, bool, error) {
	c.logger.Debug("Controller : GetConfig request for [%s] %s", section, key)

	val := c.store.Get()
	if secMap, ok := val[section]; ok {
		if v, ok := secMap[key]; ok {
			return v, true, nil
		}
	}
	return "", false, nil
}

// -----------------------------------------------------------------------------

// SetConfig updates a configuration value atomically and broadcasts the change.
func (c *Controller) SetConfig(ctx context.Context, section, key, value string) error {
	return c.SetConfigWithOCC(ctx, section, key, value, 0)
}

// -----------------------------------------------------------------------------

// SetConfigWithOCC updates a configuration value atomically with OCC verification, commits to persistence, and broadcasts.
func (c *Controller) SetConfigWithOCC(ctx context.Context, section, key, value string, expectedVersion uint64) error {
	if section == "" || key == "" {
		return fmt.Errorf("section and key must not be empty")
	}
	c.logger.Info("Controller : SetConfig request for [%s] %s = %s (expected_version: %d)", section, key, RedactValue(key, value), expectedVersion)

	mutate := func() error {
		var committedVer uint64
		var err error
		if expectedVersion == 0 {
			committedVer, err = c.store.UpdateSectionWithVersion(section, func(sec map[string]string) error {
				sec[key] = value
				return nil
			})
		} else {
			_, committedVer, err = c.store.UpdateAtomicWithVersion(expectedVersion, func(sandbox models.ConfigMap) (models.ConfigMap, error) {
				if _, ok := sandbox[section]; !ok {
					sandbox[section] = make(map[string]string)
				}
				sandbox[section][key] = value
				return sandbox, nil
			})
		}
		if err != nil {
			return err
		}

		if c.broadcaster != nil {
			c.broadcaster.TriggerSave()
			delta := models.ConfigMap{
				section: {key: value},
			}
			c.broadcaster.BroadcastDelta(delta, committedVer)
		}
		return nil
	}

	if c.broadcaster != nil {
		return c.broadcaster.WithBroadcastLock(mutate)
	}
	return mutate()
}

// -----------------------------------------------------------------------------

// DeleteConfig deletes a configuration key atomically and broadcasts a FULL_REFRESH.
func (c *Controller) DeleteConfig(ctx context.Context, section, key string) error {
	if section == "" || key == "" {
		return fmt.Errorf("section and key must not be empty")
	}
	c.logger.Info("Controller : DeleteConfig request for [%s] %s", section, key)

	mutate := func() error {
		committedVer, err := c.store.UpdateSectionWithVersion(section, func(sec map[string]string) error {
			delete(sec, key)
			return nil
		})
		if err != nil {
			return err
		}

		if c.broadcaster != nil {
			c.broadcaster.TriggerSave()
			c.broadcaster.BroadcastFullRefreshSnapshot(c.store.Get(), committedVer)
		}
		return nil
	}

	if c.broadcaster != nil {
		return c.broadcaster.WithBroadcastLock(mutate)
	}
	return mutate()
}

// -----------------------------------------------------------------------------

func isWildcardBindIP(ip string) bool {
	trimmed := strings.TrimSpace(ip)
	return trimmed == "0.0.0.0" || trimmed == "::" || trimmed == "[::]"
}

// BuildBaselineConfig merges static AppConfig Common and non-wildcard Capabilities
// underneath any overlay (store snapshot or persisted state).
func (c *Controller) BuildBaselineConfig(overlay models.ConfigMap) models.ConfigMap {
	merged := store.DeepCopy(overlay)
	if c.appConfig == nil {
		return merged
	}

	setIfEmpty := func(sec map[string]string, k, v string) {
		if _, exists := sec[k]; !exists && v != "" {
			sec[k] = v
		}
	}

	if _, ok := merged["common"]; !ok {
		merged["common"] = make(map[string]string)
	}
	commonSec := merged["common"]
	setIfEmpty(commonSec, "name", c.appConfig.Common.Name)
	setIfEmpty(commonSec, "brain_id", c.appConfig.Common.BrainID)
	setIfEmpty(commonSec, "public_key", c.appConfig.Common.PublicKey)
	setIfEmpty(commonSec, "public_ip", c.appConfig.Common.PublicIP)
	setIfEmpty(commonSec, "retry_base_ms", c.appConfig.Common.RetryBaseMS)
	setIfEmpty(commonSec, "retry_max_sec", c.appConfig.Common.RetryMaxSec)
	setIfEmpty(commonSec, "request_timeout_ms", c.appConfig.Common.RequestTimeoutMS)
	setIfEmpty(commonSec, "tls_mode", c.appConfig.Common.TLSMode)
	setIfEmpty(commonSec, "log_level", c.appConfig.Common.LogLevel)
	setIfEmpty(commonSec, "wiretap_enabled", c.appConfig.Common.WiretapEnabled)
	setIfEmpty(commonSec, "subject_prefix", c.appConfig.Common.SubjectPrefix)

	if len(commonSec) == 0 {
		delete(merged, "common")
	}

	for capName, capVal := range c.appConfig.CapabilitiesSnapshot() {
		if capMap, ok := capVal.(map[string]any); ok {
			if _, ok := merged[capName]; !ok {
				merged[capName] = make(map[string]string)
			}
			sec := merged[capName]
			for k, v := range capMap {
				switch typed := v.(type) {
				case string:
					if k == "ip" && isWildcardBindIP(typed) {
						continue
					}
					setIfEmpty(sec, k, typed)
				case bool, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
					setIfEmpty(sec, k, fmt.Sprintf("%v", typed))
				}
			}
			if len(sec) == 0 {
				delete(merged, capName)
			}
		}
	}

	return merged
}

// -----------------------------------------------------------------------------

// ListConfig returns the full current configuration state, merging static base configurations with dynamic overrides.
func (c *Controller) ListConfig(ctx context.Context) (models.ConfigMap, error) {
	c.logger.Debug("Controller : ListConfig request")
	return c.BuildBaselineConfig(c.store.Get()), nil
}

// -----------------------------------------------------------------------------

// ReloadConfig reloads the configuration from the base YAML file and persistence store,
// re-merging AppConfig baseline capabilities before broadcasting a FULL_REFRESH.
func (c *Controller) ReloadConfig(ctx context.Context) error {
	c.logger.Info("Reloading configuration from disk...")

	if c.appConfig != nil && c.appConfig.Config != nil {
		if err := c.appConfig.Config.Reload(); err != nil {
			return fmt.Errorf("failed to reload config: %w", err)
		}
	}

	var persisted models.ConfigMap
	var persistedVer uint64
	if c.persistence != nil {
		loaded, ver, err := c.persistence.LoadWithVersion()
		if err != nil {
			c.logger.Error("Failed to load persisted store during reload: %v", err)
			return fmt.Errorf("failed to load persisted store: %w", err)
		}
		persisted = loaded
		persistedVer = ver
	}

	merged := c.BuildBaselineConfig(persisted)
	apply := func() error {
		ver := c.store.ReplaceWithVersion(merged, persistedVer)
		c.logger.Info("Config reloaded successfully (version: %d)", ver)
		if c.broadcaster != nil {
			c.broadcaster.BroadcastFullRefreshSnapshot(merged, ver)
		}
		return nil
	}

	if c.broadcaster != nil {
		return c.broadcaster.WithBroadcastLock(apply)
	}
	return apply()
}

// -----------------------------------------------------------------------------

// PersistConfig commits the current store state synchronously to disk, returning any persistence failure.
func (c *Controller) PersistConfig(ctx context.Context) error {
	c.logger.Info("Controller : PersistConfig request")
	if c.persistence == nil {
		if c.broadcaster != nil {
			c.broadcaster.TriggerSave()
		}
		return nil
	}
	if c.broadcaster != nil {
		return c.broadcaster.SaveSync()
	}
	snap, ver := c.store.GetWithVersion()
	return c.persistence.SaveWithVersion(snap, ver)
}

// -----------------------------------------------------------------------------

// GetStoreVersion returns the current monotonic configuration version.
func (c *Controller) GetStoreVersion(ctx context.Context) uint64 {
	return c.store.GetVersion()
}

// -----------------------------------------------------------------------------

// GetStatus returns the health status, active client counts, and client names.
func (c *Controller) GetStatus(ctx context.Context) (models.StatusInfo, error) {
	c.logger.Debug("Controller : GetStatus request")
	ver := ServerVersion
	if c.appConfig != nil && c.appConfig.Config != nil {
		if resolved := c.appConfig.GetVersion(); resolved != "" {
			ver = resolved
		}
	}

	healthy := c.store != nil
	status := "Operational"
	if !healthy {
		status = "Degraded"
	} else if c.broadcaster != nil && c.broadcaster.IsShuttingDown() {
		healthy = false
		status = "ShuttingDown"
	}

	var storeVer uint64
	if c.store != nil {
		storeVer = c.store.GetVersion()
	}

	var activeClients int
	var clientNames []string
	if c.broadcaster != nil {
		activeClients, clientNames = c.broadcaster.ActiveClientStats()
	}

	now := time.Now().UTC()
	return models.StatusInfo{
		Healthy:       healthy,
		Status:        status,
		Version:       ver,
		StoreVersion:  storeVer,
		Timestamp:     now.Unix(),
		TimestampUTC:  now.Format(time.RFC3339),
		ActiveClients: activeClients,
		ClientNames:   clientNames,
	}, nil
}
