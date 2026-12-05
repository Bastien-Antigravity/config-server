package server

// =============================================================================
// ESSENTIAL PROCESS:
// Unit tests for server.Server SafeSocket TCP transport, listener mailbox
// lifecycle, superseding collision avoidance, overflow recovery, and debounce.
//
// DATA FLOW:
// 1. Input: Mocked client mailboxes, concurrent broadcasters, and persistence errors.
// 2. Logic: Exercises addListener, removeListener, BroadcastConfig, and Controller integration.
// 3. Output: Go testing PASS/FAIL assertions.
//
// KEY PARAMETERS:
// - Server: Stateful SafeSocket TCP broadcaster and listener manager.
// =============================================================================

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Bastien-Antigravity/config-server/src/core"
	"github.com/Bastien-Antigravity/config-server/src/store"

	distributed_config "github.com/Bastien-Antigravity/distributed-config"
	dist_core "github.com/Bastien-Antigravity/distributed-config/src/core"
	schemas "github.com/Bastien-Antigravity/distributed-config/src/schemas"
	utilconf "github.com/Bastien-Antigravity/microservice-toolbox/go/pkg/config"
	"github.com/Bastien-Antigravity/universal-logger/src/interfaces"

	"google.golang.org/protobuf/proto"
)

// -----------------------------------------------------------------------------

type mockLogger struct {
	interfaces.Logger
}

func (m *mockLogger) Debug(format string, args ...any)    {}
func (m *mockLogger) Info(format string, args ...any)     {}
func (m *mockLogger) Logon(format string, args ...any)    {}
func (m *mockLogger) Logout(format string, args ...any)   {}
func (m *mockLogger) Warning(format string, args ...any)  {}
func (m *mockLogger) Error(format string, args ...any)    {}
func (m *mockLogger) Critical(format string, args ...any) {}

// -----------------------------------------------------------------------------

func createTestServer(t *testing.T) (*Server, *core.Controller) {
	t.Helper()
	coreCfg := &dist_core.Config{
		Common: dist_core.CommonConfig{
			Name:     "common",
			PublicIP: "127.0.0.1",
		},
		Capabilities: map[string]interface{}{
			"config_server": map[string]interface{}{
				"port": "3306",
				"ip":   "127.0.0.1",
			},
		},
	}
	distCfg := &distributed_config.Config{
		Config: coreCfg,
	}
	appCfg := &utilconf.AppConfig{
		Config: distCfg,
	}

	s := store.NewStore()
	logger := &mockLogger{}
	pm := store.NewPersistenceManager(filepath.Join(t.TempDir(), "test_store.json"), logger)

	srv := NewServer(appCfg, logger, s, pm)
	ctrl := core.NewController(appCfg, logger, s, pm, srv)
	t.Cleanup(srv.Stop)
	return srv, ctrl
}

// -----------------------------------------------------------------------------

func TestServer_AddAndRemoveListener(t *testing.T) {
	srv, _ := createTestServer(t)

	mb1 := &clientMailbox{name: "worker-127.0.0.1", send: make(chan []byte, 3)}

	srv.addListener("worker-127.0.0.1", mb1)
	if srv.GetActiveClients() != 1 {
		t.Fatalf("expected 1 active client, got %d", srv.GetActiveClients())
	}

	srv.removeListener("worker-127.0.0.1", mb1)
	if srv.GetActiveClients() != 0 {
		t.Fatalf("expected 0 active clients after removal, got %d", srv.GetActiveClients())
	}

	srv.removeListener("worker-127.0.0.1", mb1)
	if srv.GetActiveClients() != 0 {
		t.Fatalf("expected 0 active clients, got %d", srv.GetActiveClients())
	}
}

// -----------------------------------------------------------------------------

func TestServer_ConcurrentOnUpdateAndBroadcast(t *testing.T) {
	srv, _ := createTestServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-ctx.Done():
					return
				default:
					srv.SetOnUpdate(func() {})
				}
			}
		}()
	}

	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-ctx.Done():
					return
				default:
					srv.BroadcastConfig()
					srv.BroadcastFullRefresh()
				}
			}
		}()
	}

	wg.Wait()
}

// -----------------------------------------------------------------------------

func TestServer_SuperseededListenerClosesMailbox(t *testing.T) {
	srv, _ := createTestServer(t)

	mb1 := newClientMailbox("worker-1", "127.0.0.1:9001", nil, 3)
	mb2 := newClientMailbox("worker-1", "127.0.0.1:9001", nil, 3)

	srv.addListener("worker-1", mb1)
	srv.addListener("worker-1", mb2)

	select {
	case <-mb1.done:
	case <-time.After(500 * time.Millisecond):
		t.Fatalf("expected mb1.done to be closed, timed out")
	}

	select {
	case mb2.send <- []byte("test"):
	default:
		t.Fatalf("expected mb2.send to be open")
	}
}

// -----------------------------------------------------------------------------

func TestServer_BroadcastFullRefreshOnDelete(t *testing.T) {
	srv, ctrl := createTestServer(t)
	ctx := context.Background()

	mb := &clientMailbox{name: "worker-test", send: make(chan []byte, 64)}
	srv.addListener("worker-test", mb)

	select {
	case <-mb.send:
	case <-time.After(500 * time.Millisecond):
	}

	if err := ctrl.SetConfig(ctx, "app", "mode", "prod"); err != nil {
		t.Fatalf("SetConfig failed: %v", err)
	}

	var syncMsg schemas.ConfigMsg
	select {
	case raw := <-mb.send:
		if err := proto.Unmarshal(raw, &syncMsg); err != nil {
			t.Fatalf("failed to unmarshal msg: %v", err)
		}
		if syncMsg.Command != schemas.ConfigMsg_BROADCAST_SYNC {
			t.Fatalf("expected BROADCAST_SYNC for SetConfig, got %v", syncMsg.Command)
		}
	case <-time.After(1 * time.Second):
		t.Fatalf("timed out waiting for SetConfig broadcast")
	}

	if err := ctrl.DeleteConfig(ctx, "app", "mode"); err != nil {
		t.Fatalf("DeleteConfig failed: %v", err)
	}

	var refreshMsg schemas.ConfigMsg
	select {
	case raw := <-mb.send:
		if err := proto.Unmarshal(raw, &refreshMsg); err != nil {
			t.Fatalf("failed to unmarshal msg: %v", err)
		}
		if refreshMsg.Command != schemas.ConfigMsg_FULL_REFRESH {
			t.Fatalf("expected FULL_REFRESH for DeleteConfig, got %v", refreshMsg.Command)
		}
	case <-time.After(1 * time.Second):
		t.Fatalf("timed out waiting for DeleteConfig broadcast")
	}
}

// -----------------------------------------------------------------------------

func TestServer_OverflowElevatesToFullRefresh(t *testing.T) {
	srv, _ := createTestServer(t)

	mb := &clientMailbox{
		name: "slow-worker",
		send: make(chan []byte, 1),
	}
	mb.send <- []byte("initial")

	srv.addListener("slow-worker", mb)
	srv.BroadcastConfig()

	if !mb.needsRefresh.Load() {
		t.Fatalf("expected needsRefresh to be set on mailbox overflow")
	}

	<-mb.send
	srv.BroadcastConfig()

	select {
	case raw := <-mb.send:
		var msg schemas.ConfigMsg
		if err := proto.Unmarshal(raw, &msg); err != nil {
			t.Fatalf("unmarshal error: %v", err)
		}
		if msg.Command != schemas.ConfigMsg_FULL_REFRESH {
			t.Fatalf("expected overflow recovery to elevate to FULL_REFRESH, got %v", msg.Command)
		}
		if mb.needsRefresh.Load() {
			t.Fatalf("expected needsRefresh to be cleared after sending FULL_REFRESH")
		}
	case <-time.After(1 * time.Second):
		t.Fatalf("timed out waiting for FULL_REFRESH recovery message")
	}
}

// -----------------------------------------------------------------------------

func TestServer_ConcurrentBroadcastAndDisconnectNoPanic(t *testing.T) {
	srv, _ := createTestServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()

	var wg sync.WaitGroup

	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			name := "churn-worker"
			if id%2 == 0 {
				name = "churn-worker-even"
			}
			for {
				select {
				case <-ctx.Done():
					return
				default:
					mb := newClientMailbox(name, "127.0.0.1:8080", nil, 3)
					srv.addListener(name, mb)
					srv.removeListener(name, mb)
				}
			}
		}(i)
	}

	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-ctx.Done():
					return
				default:
					srv.BroadcastConfig()
					srv.BroadcastFullRefresh()
					srv.broadcastRegistry()
				}
			}
		}()
	}

	wg.Wait()
}

// -----------------------------------------------------------------------------

func TestServer_PersistenceRetryAndReloadErrorPropagation(t *testing.T) {
	srv, ctrl := createTestServer(t)
	ctx := context.Background()

	if err := srv.Persistence.Save(store.ConfigMap{"init": {"k": "v"}}); err != nil {
		t.Fatalf("initial save failed: %v", err)
	}

	badDir := t.TempDir()
	badPM := store.NewPersistenceManager(badDir, srv.Logger)
	srv.Persistence = badPM
	ctrl = core.NewController(srv.AppConfig, srv.Logger, srv.Store, badPM, srv)

	srv.TriggerSave()
	srv.flushDirtyOnce()
	if !srv.dirty.Load() {
		t.Fatal("expected dirty flag to be restored to true when background persistence Save fails")
	}

	if err := ctrl.ReloadConfig(ctx); err == nil {
		t.Fatal("expected ReloadConfig to return error when Persistence.Load fails")
	}
}

// -----------------------------------------------------------------------------

func TestServer_DeterministicRegistrySorting(t *testing.T) {
	srv, _ := createTestServer(t)

	mbZ := newClientMailbox("z-service", "10.0.0.3:9000", nil, 16)
	mbA := newClientMailbox("a-service", "10.0.0.1:9000", nil, 16)
	mbM := newClientMailbox("m-service", "10.0.0.2:9000", nil, 16)

	srv.addListener("z-service", mbZ)
	srv.addListener("a-service", mbA)
	srv.addListener("m-service", mbM)

	names := srv.GetClientNames()
	if len(names) != 3 || names[0] != "a-service" || names[1] != "m-service" || names[2] != "z-service" {
		t.Fatalf("expected sorted client names [a-service m-service z-service], got %v", names)
	}
}

// -----------------------------------------------------------------------------

func TestServer_ConcurrentMutationsPreserveStrictBroadcastVersionOrder(t *testing.T) {
	srv, ctrl := createTestServer(t)
	ctx := context.Background()

	const totalMutations = 32
	mb := newClientMailbox("order-verifier", "127.0.0.1:9991", nil, totalMutations+16)
	srv.addListener("order-verifier", mb)

	var wg sync.WaitGroup
	for i := 0; i < totalMutations; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_ = ctrl.SetConfig(ctx, "concurrent", "k", string(rune('A'+(idx%26))))
		}(i)
	}
	wg.Wait()
	srv.Stop()

	var lastVer uint64
	var syncFrames int
drainOrdered:
	for {
		select {
		case raw := <-mb.send:
			var msg schemas.ConfigMsg
			if err := proto.Unmarshal(raw, &msg); err != nil {
				t.Fatalf("failed to unmarshal frame: %v", err)
			}
			if msg.Command != schemas.ConfigMsg_BROADCAST_SYNC {
				continue
			}
			syncFrames++
			if msg.Version <= lastVer {
				t.Fatalf("out-of-order broadcast frame detected: version %d arrived after %d", msg.Version, lastVer)
			}
			lastVer = msg.Version
		default:
			break drainOrdered
		}
	}
	if syncFrames != totalMutations {
		t.Fatalf("expected %d ordered BROADCAST_SYNC frames, got %d", totalMutations, syncFrames)
	}
}

// -----------------------------------------------------------------------------

func TestServer_RegistryBroadcastDebouncesBurstJoins(t *testing.T) {
	srv, _ := createTestServer(t)
	srv.registryDebounce = 25 * time.Millisecond

	const numClients = 10
	mailboxes := make([]*clientMailbox, 0, numClients)
	for i := 0; i < numClients; i++ {
		name := fmt.Sprintf("svc-%02d", i)
		mb := newClientMailbox(name, fmt.Sprintf("127.0.0.1:%d", 9100+i), nil, 32)
		mailboxes = append(mailboxes, mb)
		srv.addListener(name, mb)
	}

	time.Sleep(100 * time.Millisecond)

	for idx, mb := range mailboxes {
		var regFrames int
		var lastServices []string
	drainLoop:
		for {
			select {
			case raw := <-mb.send:
				var msg schemas.ConfigMsg
				if err := proto.Unmarshal(raw, &msg); err != nil {
					t.Fatalf("client %d failed to unmarshal: %v", idx, err)
				}
				if msg.Command != schemas.ConfigMsg_BROADCAST_REGISTRY {
					continue
				}
				regFrames++
				var decoded map[string][]string
				if err := json.Unmarshal(msg.Payload, &decoded); err != nil {
					t.Fatalf("client %d failed to unmarshal registry JSON: %v", idx, err)
				}
				lastServices = decoded["active_services"]
			default:
				break drainLoop
			}
		}
		if regFrames == 0 || regFrames > 2 {
			t.Fatalf("client %d expected 1-2 coalesced registry frames (not %d bursts), got %d", idx, numClients, regFrames)
		}
		if len(lastServices) != numClients {
			t.Fatalf("client %d expected %d active_services in final registry frame, got %v", idx, numClients, lastServices)
		}
	}
}

// -----------------------------------------------------------------------------

func TestServer_SaveSyncAndPersistEndToEnd(t *testing.T) {
	srv, ctrl := createTestServer(t)
	ctx := context.Background()

	if err := ctrl.SetConfig(ctx, "cluster", "nodes", "4"); err != nil {
		t.Fatalf("SetConfig failed: %v", err)
	}
	if err := srv.SaveSync(); err != nil {
		t.Fatalf("srv.SaveSync failed: %v", err)
	}

	loaded, ver, err := srv.Persistence.LoadWithVersion()
	if err != nil || loaded["cluster"]["nodes"] != "4" || ver == 0 {
		t.Fatalf("expected srv.SaveSync durable persisted state, got %+v ver=%d err=%v", loaded, ver, err)
	}

	if err := ctrl.SetConfig(ctx, "sec", "k", "val2"); err != nil {
		t.Fatalf("SetConfig failed: %v", err)
	}
	if err := ctrl.PersistConfig(ctx); err != nil {
		t.Fatalf("ctrl.PersistConfig failed: %v", err)
	}

	loaded2, ver2, err := srv.Persistence.LoadWithVersion()
	if err != nil || loaded2["sec"]["k"] != "val2" || ver2 <= ver {
		t.Fatalf("expected ctrl.PersistConfig updated versioned state, got %+v ver2=%d (prev %d) err=%v", loaded2, ver2, ver, err)
	}
}
