package server

// =============================================================================
// ESSENTIAL PROCESS:
// Zone 1 client-server protocol contract tests verifying shared Protobuf request_id
// correlation, server_epoch publication, FIFO broadcast/response mailbox ordering,
// restart epoch adoption, and DELETE_SYNC FULL_REFRESH ordering against real Server.
//
// DATA FLOW:
// 1. Input: Real ephemeral config-server Server instances and distributed-config Clients.
// 2. Logic: Executes concurrent PUT_SYNC, GET_SYNC, DELETE_SYNC, and server restarts.
// 3. Output: Assertions verifying protocol contract parity and monotonic revisions.
//
// KEY PARAMETERS:
// - t: Testing harness handle.
// =============================================================================

import (
	"context"
	"fmt"
	"net"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Bastien-Antigravity/config-server/src/core"
	"github.com/Bastien-Antigravity/config-server/src/store"

	distributed_config "github.com/Bastien-Antigravity/distributed-config"
	dist_core "github.com/Bastien-Antigravity/distributed-config/src/core"
	dist_net "github.com/Bastien-Antigravity/distributed-config/src/network"
	schemas "github.com/Bastien-Antigravity/distributed-config/src/schemas"
	dist_utils "github.com/Bastien-Antigravity/distributed-config/src/utils"
	utilconf "github.com/Bastien-Antigravity/microservice-toolbox/go/pkg/config"

	"google.golang.org/protobuf/proto"
)

// -----------------------------------------------------------------------------

func startEphemeralConfigServer(t *testing.T, addr string, initial store.ConfigMap) (*Server, func()) {
	t.Helper()
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatalf("split addr %q: %v", addr, err)
	}

	coreCfg := dist_core.NewConfigWithCapabilities(map[string]interface{}{
		"config_server": map[string]interface{}{
			"ip":   host,
			"port": port,
		},
		"log_server": map[string]interface{}{
			"ip":   "127.0.0.1",
			"port": "9020",
		},
	})
	coreCfg.Common = dist_core.CommonConfig{
		Name:     "config-server",
		PublicIP: host,
	}
	appCfg := &utilconf.AppConfig{
		Config: &distributed_config.Config{Config: coreCfg},
	}

	st := store.NewStore()
	if initial != nil {
		st.Replace(initial)
	}
	logger := &mockLogger{}
	pm := store.NewPersistenceManager(filepath.Join(t.TempDir(), "contract_store.json"), logger)
	srv := NewServer(appCfg, logger, st, pm)

	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Start()
	}()

	// Wait until TCP listener is accepting connections.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		conn, dialErr := net.DialTimeout("tcp", addr, 50*time.Millisecond)
		if dialErr == nil {
			_ = conn.Close()
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	stop := func() {
		srv.Stop()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
	}
	return srv, stop
}

func allocateLoopbackAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("allocate loopback port: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

// -----------------------------------------------------------------------------

func TestProtocolContract_RequestCorrelationAndEpoch(t *testing.T) {
	st := store.NewStore()
	req := &schemas.ConfigMsg{
		Command:   schemas.ConfigMsg_PUT_SYNC,
		RequestId: "contract-req-001",
		Payload:   []byte(`{"service":{"port":"9000"}}`),
	}
	raw, err := proto.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := core.ProcessRequestWithMeta(raw, st, "epoch-unit-1", nil, nil)
	if err != nil {
		t.Fatalf("ProcessRequestWithMeta failed: %v", err)
	}
	if resp.RequestId != "contract-req-001" {
		t.Fatalf("expected echoed RequestId 'contract-req-001', got %q", resp.RequestId)
	}
	if resp.ServerEpoch != "epoch-unit-1" {
		t.Fatalf("expected ServerEpoch 'epoch-unit-1', got %q", resp.ServerEpoch)
	}
	if resp.Command != schemas.ConfigMsg_ACK {
		t.Fatalf("expected ACK, got %v", resp.Command)
	}
	if st.Get()["service"]["port"] != "9000" {
		t.Fatal("configuration was not committed to store")
	}
}

// -----------------------------------------------------------------------------

func TestProtocolContract_RealSafeSocketOrderingRestartAndDelete(t *testing.T) {
	addr := allocateLoopbackAddr(t)
	srv1, stop1 := startEphemeralConfigServer(t, addr, store.ConfigMap{
		"baseline": {"k0": "v0"},
	})
	defer stop1()

	epoch1 := srv1.GetServerEpoch()
	if epoch1 == "" {
		t.Fatal("expected non-empty server epoch on Server 1")
	}

	cfgA := dist_core.NewDefaultConfig()
	cfgA.Common.Name = "client-a"
	cfgA.Common.RetryBaseMS = "50"
	cfgA.Common.RetryMaxSec = "1"
	cfgA.Logger = dist_utils.EnsureSafeLogger(nil)

	cfgB := dist_core.NewDefaultConfig()
	cfgB.Common.Name = "client-b"
	cfgB.Common.RetryBaseMS = "50"
	cfgB.Common.RetryMaxSec = "1"
	cfgB.Logger = dist_utils.EnsureSafeLogger(nil)

	clientA, err := dist_net.NewClient(addr, cfgA)
	if err != nil {
		t.Fatalf("clientA NewClient failed: %v", err)
	}
	defer func() { _ = clientA.Close() }()

	clientB, err := dist_net.NewClient(addr, cfgB)
	if err != nil {
		t.Fatalf("clientB NewClient failed: %v", err)
	}
	defer func() { _ = clientB.Close() }()

	// 1. Initial GET_SYNC adopts epoch1 and baseline config.
	if _, err := clientA.GetConfig(); err != nil {
		t.Fatalf("clientA GetConfig failed: %v", err)
	}
	if _, err := clientB.GetConfig(); err != nil {
		t.Fatalf("clientB GetConfig failed: %v", err)
	}
	if cfgA.GetServerEpoch() != epoch1 || cfgA.Get("baseline", "k0") != "v0" {
		t.Fatalf("clientA initial sync mismatch: epoch=%q val=%q", cfgA.GetServerEpoch(), cfgA.Get("baseline", "k0"))
	}

	clientA.Watch()
	clientB.Watch()

	// 2. Concurrent GET_SYNC from clientB while clientA hammers PUT_SYNC:
	//    FIFO mailbox ordering under broadcastMu ensures clientB never loses baseline or regresses revision.
	var wg sync.WaitGroup
	wg.Add(2)
	var writeErr error
	go func() {
		defer wg.Done()
		for i := 1; i <= 15; i++ {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_, _, err := clientA.UpdateConfigMapWithOCCContext(ctx, map[string]map[string]string{
				"burst": {"step": fmt.Sprintf("step-%d", i)},
			}, 0)
			cancel()
			if err != nil {
				writeErr = err
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 10; i++ {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_, _ = clientB.GetConfigContext(ctx)
			cancel()
			time.Sleep(5 * time.Millisecond)
		}
	}()
	wg.Wait()
	if writeErr != nil {
		t.Fatalf("burst writes failed: %v", writeErr)
	}

	// Wait for clientB to catch up to server's final version.
	finalVer := srv1.Store.GetVersion()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cfgB.GetVersion() == finalVer && cfgB.Get("baseline", "k0") == "v0" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if cfgB.GetVersion() != finalVer || cfgB.Get("baseline", "k0") != "v0" {
		t.Fatalf("clientB state diverged after concurrent burst: ver=%d (want %d) baseline=%q", cfgB.GetVersion(), finalVer, cfgB.Get("baseline", "k0"))
	}

	// 3. DELETE_SYNC broadcasts FULL_REFRESH in FIFO order and purges key on both clients.
	if err := clientA.DeleteKeys(map[string][]string{"baseline": {"k0"}}); err != nil {
		t.Fatalf("DeleteKeys failed: %v", err)
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cfgA.Get("baseline", "k0") == "" && cfgB.Get("baseline", "k0") == "" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if cfgA.Get("baseline", "k0") != "" || cfgB.Get("baseline", "k0") != "" {
		t.Fatalf("expected baseline.k0 deleted on both clients, got A=%q B=%q", cfgA.Get("baseline", "k0"), cfgB.Get("baseline", "k0"))
	}

	// 4. Restart server with fresh store (lower revision 1, new server_epoch) -> clients adopt new epoch automatically.
	stop1()
	time.Sleep(100 * time.Millisecond)

	srv2, stop2 := startEphemeralConfigServer(t, addr, store.ConfigMap{
		"restarted": {"status": "ok"},
	})
	defer stop2()

	epoch2 := srv2.GetServerEpoch()
	if epoch2 == "" || epoch2 == epoch1 {
		t.Fatalf("expected distinct server epoch after restart, got %q (same as %q)", epoch2, epoch1)
	}

	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cfgB.GetServerEpoch() == epoch2 && cfgB.Get("restarted", "status") == "ok" && cfgB.Get("burst", "step") == "" {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("expected clientB to reconcile new epoch %q after restart, got epoch=%q restarted=%q burst=%q",
		epoch2, cfgB.GetServerEpoch(), cfgB.Get("restarted", "status"), cfgB.Get("burst", "step"))
}
