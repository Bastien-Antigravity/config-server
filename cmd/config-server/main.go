package main

// =============================================================================
// ESSENTIAL PROCESS:
// Boots and initializes the config-server microservice, establishing
// dynamic capabilities discovery, core controller wiring, and protocol servers.
//
// DATA FLOW:
// 1. Input: Loads configuration using the layered microservice-toolbox loader.
// 2. Logic: Instantiates Store, TCP Server, Core Controller, gRPC, REST, and Tele-Remote.
// 3. Output: Runs config-server listeners under unified LifecycleManager supervision.
//
// KEY PARAMETERS:
// - config_server: Capabilities section representing the server's ports.
// - web_interface: Sibling dashboard details used for dynamic MFE registration.
// =============================================================================

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/Bastien-Antigravity/config-server/src/core"
	"github.com/Bastien-Antigravity/config-server/src/grpc_control"
	"github.com/Bastien-Antigravity/config-server/src/rest"
	"github.com/Bastien-Antigravity/config-server/src/server"
	"github.com/Bastien-Antigravity/config-server/src/store"
	"github.com/Bastien-Antigravity/config-server/src/telegram"

	toolbox_bootstrap "github.com/Bastien-Antigravity/microservice-toolbox/go/pkg/bootstrap"
	toolbox_lifecycle "github.com/Bastien-Antigravity/microservice-toolbox/go/pkg/lifecycle"
	toolbox_spec "github.com/Bastien-Antigravity/microservice-toolbox/go/pkg/spec"
	toolbox_utils "github.com/Bastien-Antigravity/microservice-toolbox/go/pkg/utils"
)

// -----------------------------------------------------------------------------

func main() {
	appConfig, appLogger := toolbox_bootstrap.BootstrapService("config-server", "store")
	if appConfig == nil {
		panic("config-server: bootstrap failed to produce non-nil appConfig")
	}
	if appLogger == nil {
		panic("config-server: bootstrap failed to produce non-nil appLogger")
	}
	defer appLogger.Close()

	addr, err := appConfig.GetListenAddr("config_server")
	if err != nil {
		appLogger.Critical("Failed to resolve listen address for config_server: %v", err)
		os.Exit(1)
	}
	appLogger.Info("Starting Config Server on %s...", addr)

	baseDir := toolbox_utils.GetBaseDir()
	storePath := "config_store.json"
	if baseDir != "" {
		storePath = filepath.Join(baseDir, "config_store.json")
	}
	if customPath := appConfig.Args.Extra["store"]; customPath != "" {
		storePath = customPath
		appLogger.Info("Using custom persistence store: %s", storePath)
	}
	pm := store.NewPersistenceManager(storePath, appLogger)

	initialConfig, persistedVer, err := pm.LoadWithVersion()
	if err != nil {
		appLogger.Warning("Failed to load config persistence: %v", err)
		initialConfig = make(store.ConfigMap)
	}

	configStore := store.NewStore()
	configStore.ReplaceWithVersion(initialConfig, persistedVer)

	srv := server.NewServer(appConfig, appLogger, configStore, pm)
	ctrl := core.NewController(appConfig, appLogger, configStore, pm, srv)
	if mergedBaseline, listErr := ctrl.ListConfig(context.Background()); listErr == nil && len(mergedBaseline) > 0 {
		configStore.ReplaceWithVersion(mergedBaseline, persistedVer)
	}

	grpcSrv, err := grpc_control.NewGRPCService(appConfig, ctrl, appLogger)
	if err != nil {
		appLogger.Error("Failed to initialize gRPC management service: %v", err)
	} else if err := grpcSrv.Start(); err != nil {
		appLogger.Error("Failed to start gRPC management service: %v", err)
	}

	restAddr, err := appConfig.GetRESTAddr("config_server")
	if err != nil {
		appLogger.Critical("Failed to resolve REST address for config_server: %v", err)
		os.Exit(1)
	}

	restHandler := rest.NewRESTHandler(ctrl, appLogger)
	restHandler.SetAppConfig(appConfig)
	go func() {
		if err := restHandler.StartServer(restAddr); err != nil {
			appLogger.Error("REST management server failed: %v", err)
		}
	}()

	lm := toolbox_lifecycle.NewManagerWithLogger(appLogger)

	_ = toolbox_spec.PublishWithLifecycle(appConfig, appLogger, lm, "config_server", toolbox_spec.ServiceSpec{
		Name:        "Config Server",
		Tag:         "config-server-mfe",
		URL:         fmt.Sprintf("http://%s/static/js/mfe-loader.js", restAddr),
		NavTitle:    "Config Server",
		Layer:       "L1",
		Category:    "Base Fleet",
		Priority:    20,
		Icon:        "fa-cogs",
		Description: "Centralized configuration repository and real-time distributor across the Bastien-Antigravity fleet via TCP, REST, and gRPC.",
		Protocol:    "TCP, REST & gRPC",
		Framing:     "Port %s TCP / Port %s REST / Port %s gRPC",
		DocLink:     "obsidian-brain/06-Microservices/Config-Server-Hub.md",
		Contracts:   rest.BuildExchangeContracts(appConfig, nil),
	})

	go func() {
		if err := srv.Start(); err != nil {
			appLogger.Critical("Server failed: %v", err)
		}
	}()

	telegram.SetupTelegram(appConfig, ctrl, appLogger, func(cb func()) {
		srv.SetOnUpdate(cb)
	}, lm)

	lm.Register("StopServer", func() error {
		srv.Stop()
		if grpcSrv != nil {
			_ = grpcSrv.Stop(context.Background())
		}
		if restHandler != nil {
			_ = restHandler.Stop(context.Background())
		}
		return nil
	})

	lm.Register("ConfigPersistence", func() error {
		appLogger.Info("Performing final terminal state save...")
		snap, ver := configStore.GetWithVersion()
		return pm.SaveWithVersion(snap, ver)
	})

	lm.Wait(context.Background())
}
