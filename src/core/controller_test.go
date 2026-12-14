package core

// =============================================================================
// ESSENTIAL PROCESS:
// Unit tests for core.Controller configuration operations: store mutations,
// optimistic concurrency control (OCC), capability baseline merging with wildcard
// IP filtering, reload recovery, and durable persistence.
//
// DATA FLOW:
// 1. Input: Mocked AppConfig, Store, PersistenceManager, and optional PeerBroadcaster.
// 2. Logic: Invokes Controller methods and inspects Store / disk / broadcaster outputs.
// 3. Output: Go testing PASS/FAIL assertions.
//
// KEY PARAMETERS:
// - Controller: Core ConfigController implementation.
// =============================================================================

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Bastien-Antigravity/config-server/src/models"
	"github.com/Bastien-Antigravity/config-server/src/store"

	distributed_config "github.com/Bastien-Antigravity/distributed-config"
	dist_core "github.com/Bastien-Antigravity/distributed-config/src/core"
	dist_schemas "github.com/Bastien-Antigravity/distributed-config/src/schemas"
	utilconf "github.com/Bastien-Antigravity/microservice-toolbox/go/pkg/config"
	unilog_interfaces "github.com/Bastien-Antigravity/universal-logger/src/interfaces"

	"google.golang.org/protobuf/proto"
)

// -----------------------------------------------------------------------------

type mockControllerLogger struct {
	unilog_interfaces.Logger
}

func (m *mockControllerLogger) Debug(format string, args ...any)    {}
func (m *mockControllerLogger) Info(format string, args ...any)     {}
func (m *mockControllerLogger) Logon(format string, args ...any)    {}
func (m *mockControllerLogger) Logout(format string, args ...any)   {}
func (m *mockControllerLogger) Warning(format string, args ...any)  {}
func (m *mockControllerLogger) Error(format string, args ...any)    {}
func (m *mockControllerLogger) Critical(format string, args ...any) {}

type stubBroadcaster struct {
	mu               sync.Mutex
	deltas           []models.ConfigMap
	refreshes        []models.ConfigMap
	saveTriggerCount int
	saveSyncFn       func() error
}

func (b *stubBroadcaster) WithBroadcastLock(fn func() error) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return fn()
}

func (b *stubBroadcaster) BroadcastDelta(delta models.ConfigMap, _ uint64) {
	b.deltas = append(b.deltas, delta)
}

func (b *stubBroadcaster) BroadcastFullRefreshSnapshot(snapshot models.ConfigMap, _ uint64) {
	b.refreshes = append(b.refreshes, snapshot)
}

func (b *stubBroadcaster) TriggerSave() {
	b.saveTriggerCount++
}

func (b *stubBroadcaster) SaveSync() error {
	if b.saveSyncFn != nil {
		return b.saveSyncFn()
	}
	return nil
}

func (b *stubBroadcaster) ActiveClientStats() (int, []string) {
	return 0, nil
}

func (b *stubBroadcaster) IsShuttingDown() bool {
	return false
}

func createTestController(t *testing.T) (*Controller, *store.Store, *store.PersistenceManager, *stubBroadcaster) {
	t.Helper()
	coreCfg := dist_core.NewConfigWithCapabilities(map[string]interface{}{
		"config_server": map[string]interface{}{
			"port": "3306",
			"ip":   "127.0.0.1",
		},
	})
	coreCfg.Common = dist_core.CommonConfig{
		Name:     "common",
		PublicIP: "127.0.0.1",
	}
	appCfg := &utilconf.AppConfig{
		Config: &distributed_config.Config{Config: coreCfg},
	}
	st := store.NewStore()
	logger := &mockControllerLogger{}
	pm := store.NewPersistenceManager(filepath.Join(t.TempDir(), "test_store.json"), logger)
	bc := &stubBroadcaster{
		saveSyncFn: func() error {
			snap, ver := st.GetWithVersion()
			return pm.SaveWithVersion(snap, ver)
		},
	}
	return NewController(appCfg, logger, st, pm, bc), st, pm, bc
}

// -----------------------------------------------------------------------------

func TestController_GetSetDeleteConfig(t *testing.T) {
	ctrl, _, _, bc := createTestController(t)
	ctx := context.Background()

	val, exists, err := ctrl.GetConfig(ctx, "config_server", "port")
	if err != nil || exists || val != "" {
		t.Fatalf("expected non-existent dynamic config, got exists=%v val=%q err=%v", exists, val, err)
	}

	if err := ctrl.SetConfig(ctx, "config_server", "port", "3399"); err != nil {
		t.Fatalf("SetConfig failed: %v", err)
	}
	if len(bc.deltas) != 1 {
		t.Fatalf("expected 1 delta broadcast, got %d", len(bc.deltas))
	}

	val, exists, err = ctrl.GetConfig(ctx, "config_server", "port")
	if err != nil || !exists || val != "3399" {
		t.Fatalf("expected overridden port 3399, got exists=%v val=%q", exists, val)
	}

	if err := ctrl.DeleteConfig(ctx, "config_server", "port"); err != nil {
		t.Fatalf("DeleteConfig failed: %v", err)
	}
	if len(bc.refreshes) != 1 {
		t.Fatalf("expected 1 full refresh broadcast after delete, got %d", len(bc.refreshes))
	}

	val, exists, err = ctrl.GetConfig(ctx, "config_server", "port")
	if err != nil || exists || val != "" {
		t.Fatalf("expected non-existent after delete, got exists=%v val=%q", exists, val)
	}
}

// -----------------------------------------------------------------------------

func TestController_GetStatus(t *testing.T) {
	ctrl, _, _, _ := createTestController(t)
	status, err := ctrl.GetStatus(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !status.Healthy {
		t.Fatalf("expected healthy status")
	}
	if status.Version != ServerVersion {
		t.Fatalf("expected version %s, got %s", ServerVersion, status.Version)
	}
}

// -----------------------------------------------------------------------------

func TestController_SaveSyncAndVersionIncrement(t *testing.T) {
	ctrl, st, _, bc := createTestController(t)
	ctx := context.Background()

	if err := ctrl.SetConfig(ctx, "cluster", "nodes", "1"); err != nil {
		t.Fatalf("SetConfig failed: %v", err)
	}
	v1 := st.GetVersion()

	if err := ctrl.SetConfig(ctx, "cluster", "nodes", "2"); err != nil {
		t.Fatalf("SetConfig failed: %v", err)
	}
	v2 := st.GetVersion()
	if v2 != v1+1 {
		t.Fatalf("expected version %d, got %d", v1+1, v2)
	}

	if err := ctrl.SetConfigWithOCC(ctx, "cluster", "nodes", "4", v1); err == nil {
		t.Fatalf("expected OCC version mismatch error")
	}
	if err := ctrl.SetConfigWithOCC(ctx, "cluster", "nodes", "4", v2); err != nil {
		t.Fatalf("unexpected OCC error: %v", err)
	}
	if st.GetVersion() != v2+1 {
		t.Fatalf("expected version %d, got %d", v2+1, st.GetVersion())
	}
	if err := bc.SaveSync(); err != nil {
		t.Fatalf("SaveSync failed: %v", err)
	}
}

// -----------------------------------------------------------------------------

func TestController_PersistConfigDurableSave(t *testing.T) {
	ctrl, _, pm, _ := createTestController(t)
	ctx := context.Background()

	if err := ctrl.SetConfig(ctx, "sec", "k", "val"); err != nil {
		t.Fatalf("SetConfig failed: %v", err)
	}
	if err := ctrl.PersistConfig(ctx); err != nil {
		t.Fatalf("PersistConfig failed: %v", err)
	}

	loaded, ver, err := pm.LoadWithVersion()
	if err != nil || loaded["sec"]["k"] != "val" || ver == 0 {
		t.Fatalf("expected durable persisted config with non-zero version, got %+v ver=%d err=%v", loaded, ver, err)
	}

	badDir := t.TempDir()
	ctrl.persistence = store.NewPersistenceManager(badDir, ctrl.logger)
	ctrl.broadcaster = nil
	if err := ctrl.PersistConfig(ctx); err == nil {
		t.Fatal("expected PersistConfig to return synchronous disk error when save fails")
	}
}

// -----------------------------------------------------------------------------

func TestController_ListConfigSkipsNonScalarCapabilityStructures(t *testing.T) {
	ctrl, _, _, _ := createTestController(t)
	ctrl.appConfig.SetCapability("nats", map[string]interface{}{
		"ip":              "127.0.0.1",
		"port":            "4222",
		"max_connections": 100,
		"servers":         []interface{}{"nats://127.0.0.1:4222"},
		"jetstream": map[string]interface{}{
			"enabled": true,
		},
	})
	ctrl.appConfig.SetCapability("rag_engine", map[string]interface{}{
		"ip":   "127.0.0.1",
		"port": "8090",
		"dashboard": map[string]interface{}{
			"ip":   "127.0.0.1",
			"port": "8082",
		},
	})

	listed, err := ctrl.ListConfig(context.Background())
	if err != nil {
		t.Fatalf("ListConfig failed: %v", err)
	}
	if listed["nats"]["ip"] != "127.0.0.1" || listed["nats"]["max_connections"] != "100" {
		t.Fatalf("expected scalar nats fields in ListConfig, got %v", listed["nats"])
	}
	if _, hasServers := listed["nats"]["servers"]; hasServers {
		t.Fatalf("expected non-scalar slice 'servers' excluded, got %q", listed["nats"]["servers"])
	}
	if _, hasJetStream := listed["nats"]["jetstream"]; hasJetStream {
		t.Fatalf("expected non-scalar map 'jetstream' excluded, got %q", listed["nats"]["jetstream"])
	}
	if _, hasDashboard := listed["rag_engine"]["dashboard"]; hasDashboard {
		t.Fatalf("expected non-scalar map 'dashboard' excluded, got %q", listed["rag_engine"]["dashboard"])
	}
}

// -----------------------------------------------------------------------------

func TestController_ReloadPreservesBaselineAndFiltersWildcardIP(t *testing.T) {
	yamlPath := filepath.Join(t.TempDir(), "test.yaml")
	yamlContent := "common:\n  name: \"config-server\"\n  public_ip: \"127.0.0.1\"\ncapabilities:\n  config_server:\n    ip: \"0.0.0.0\"\n    port: \"3306\"\n  nats:\n    ip: \"127.0.0.1\"\n    port: \"4222\"\n"
	if err := os.WriteFile(yamlPath, []byte(yamlContent), 0644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CONFIG_PATH", yamlPath)

	logger := &mockControllerLogger{}
	distCfg := distributed_config.New("standalone")
	if distCfg.Config == nil || !distCfg.Config.HasCapabilities() {
		t.Fatalf("expected distributed_config.New(standalone) to load capabilities from %s", yamlPath)
	}
	appCfg := &utilconf.AppConfig{Config: distCfg}
	st := store.NewStore()
	pm := store.NewPersistenceManager(filepath.Join(t.TempDir(), "store.json"), logger)
	ctrl := NewController(appCfg, logger, st, pm, &stubBroadcaster{})

	if err := pm.SaveWithVersion(models.ConfigMap{"dynamic": {"k": "v"}}, 12); err != nil {
		t.Fatalf("SaveWithVersion failed: %v", err)
	}
	if err := ctrl.ReloadConfig(context.Background()); err != nil {
		t.Fatalf("ReloadConfig failed: %v", err)
	}

	snap := st.Get()
	if snap["dynamic"]["k"] != "v" {
		t.Fatalf("expected dynamic override preserved after reload, got %+v", snap)
	}
	if snap["nats"]["port"] != "4222" {
		t.Fatalf("expected baseline nats capability preserved after reload, got %+v", snap["nats"])
	}
	if _, hasWildcard := snap["config_server"]["ip"]; hasWildcard {
		t.Fatalf("expected wildcard bind IP 0.0.0.0 filtered from baseline, got %q", snap["config_server"]["ip"])
	}
	if st.GetVersion() != 12 {
		t.Fatalf("expected restored version 12 after ReloadConfig, got %d", st.GetVersion())
	}
}

// -----------------------------------------------------------------------------

func TestProcessRequest_RejectsDuplicateEndpointPutSync(t *testing.T) {
	st := store.NewStore()
	st.Replace(store.ConfigMap{
		"rag_engine": {"ip": "127.0.0.1", "port": "8090"},
	})
	baseVer := st.GetVersion()

	reqBytes, err := proto.Marshal(&dist_schemas.ConfigMsg{
		Command:   dist_schemas.ConfigMsg_PUT_SYNC,
		RequestId: "dup-endpoint-req",
		Payload:   []byte(`{"svc1":{"ip":"[::]","port":"8090"}}`),
	})
	if err != nil {
		t.Fatal(err)
	}

	var saved, broadcasted bool
	resp, err := ProcessRequestWithMeta(
		reqBytes,
		st,
		"epoch-test",
		func(dist_schemas.ConfigMsg_Cmd, []byte, uint64) { broadcasted = true },
		func() { saved = true },
	)
	if err != nil {
		t.Fatalf("ProcessRequestWithMeta returned unexpected protocol error: %v", err)
	}
	if resp.Command != dist_schemas.ConfigMsg_ERROR {
		t.Fatalf("expected ERROR response for colliding endpoint, got %v", resp.Command)
	}
	if !strings.Contains(string(resp.Payload), "duplicate endpoint detected") {
		t.Fatalf("expected duplicate endpoint error message, got %q", string(resp.Payload))
	}
	if resp.RequestId != "dup-endpoint-req" {
		t.Fatalf("expected echoed request_id, got %q", resp.RequestId)
	}
	if saved || broadcasted {
		t.Fatalf("rejected PUT_SYNC must not trigger save (%v) or broadcast (%v)", saved, broadcasted)
	}
	if st.GetVersion() != baseVer {
		t.Fatalf("store version mutated on rejected PUT_SYNC: %d -> %d", baseVer, st.GetVersion())
	}
	if _, exists := st.Get()["svc1"]; exists {
		t.Fatalf("store must not persist colliding svc1 section")
	}
}
