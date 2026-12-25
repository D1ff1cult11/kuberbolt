package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/kuberbolt/financial-pod/internal/config"
	"github.com/kuberbolt/financial-pod/internal/gateway"
	"github.com/kuberbolt/financial-pod/internal/ln"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

func main() {
	cfgPath  := flag.String("config", "", "Path to config.yaml (overrides default location)")
	agentName := flag.String("name", "", "Agent name (used to locate default config directory)")
	initMode  := flag.Bool("init", false, "Removed: use `kuberbolt init --name <agent>`")
	check     := flag.Duration("check", 0, "Connect to LND, print its status as JSON and exit; the value is the time limit (e.g. 10s)")
	flag.Parse()

	zapCfg := zap.NewDevelopmentConfig()
	zapCfg.EncoderConfig.EncodeLevel = zapcore.CapitalColorLevelEncoder
	zapCfg.EncoderConfig.TimeKey = "time"
	zapCfg.EncoderConfig.EncodeTime = zapcore.TimeEncoderOfLayout("15:04:05")
	logger, err := zapCfg.Build()
	if err != nil {
		log.Fatalf("failed to build logger: %v", err)
	}
	defer logger.Sync()

	// Key generation is owned by the Python SDK; the pod only loads identity.json.
	if *initMode {
		fmt.Fprintln(os.Stderr, "error: --init was removed; run `kuberbolt init --name <agent>` (Python SDK) to create the config and identity")
		os.Exit(1)
	}

	// Load config.
	var cfg *config.Config
	if *cfgPath != "" {
		cfg, err = config.LoadFromFile(*cfgPath)
	} else if *agentName != "" {
		cfg, err = config.LoadFromDefaultLocation(*agentName)
	} else {
		fmt.Fprintln(os.Stderr, "error: provide --config <path> or --name <agent>")
		os.Exit(1)
	}
	if err != nil {
		logger.Fatal("failed to load config", zap.Error(err))
	}

	if *check > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), *check)
		defer cancel()
		if err := printLightningStatus(ctx, cfg, logger); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}

	// Root context wired to OS signals.
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	// Build and start the Financial Pod server.
	fp, err := gateway.NewServer(ctx, cfg, logger)
	if err != nil {
		logger.Fatal("failed to build Financial Pod", zap.Error(err))
	}

	logger.Info("starting Financial Pod",
		zap.String("agent", cfg.Agent.Name),
		zap.Int("grpc_port", cfg.Network.GRPCPort),
	)

	if err := fp.Start(ctx); err != nil {
		logger.Fatal("Financial Pod start failed", zap.Error(err))
	}

	// Block until SIGINT/SIGTERM.
	<-ctx.Done()
	logger.Info("shutdown signal received, stopping gracefully…")

	stopCtx, stopCancel := context.WithTimeout(context.Background(), 30*1e9) // 30 s
	defer stopCancel()
	if err := fp.Stop(stopCtx); err != nil {
		logger.Error("error during shutdown", zap.Error(err))
	}
	logger.Info("shutdown complete")
}

// printLightningStatus reports whether this agent's LND can make or take a payment now.
// `kuberbolt doctor` and `kuberbolt up` read the JSON.
func printLightningStatus(ctx context.Context, cfg *config.Config, logger *zap.Logger) error {
	client, err := ln.NewClient(ctx, &ln.Config{
		Host:         cfg.Lightning.LNDHost,
		GRPCPort:     cfg.Lightning.LNDGRPCPort,
		TLSCertPath:  cfg.Lightning.TLSCertPath,
		MacaroonPath: cfg.Lightning.MacaroonPath,
	}, logger)
	if err != nil {
		return err
	}
	defer client.Close()
	info, err := client.GetInfo(ctx)
	if err != nil {
		return err
	}
	channels, err := client.ListChannels(ctx)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(map[string]any{
		"alias":           info.Alias,
		"synced_to_chain": info.SyncedToChain,
		"active_channels": len(channels),
	})
}
