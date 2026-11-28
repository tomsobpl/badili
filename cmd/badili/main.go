// Copyright 2026 Tomasz Sobczak <ictslabs@gmail.com>
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/tomsobpl/badili/internal/app"
	"github.com/tomsobpl/badili/internal/config"
	"github.com/tomsobpl/badili/internal/logging"
	"github.com/tomsobpl/badili/internal/telemetry"
)

func init() {
	logging.SetupLogger()
	telemetry.InitTracer()
}

func main() {
	target := flag.String("target", "",
		fmt.Sprintf("comma-separated components to run: %s (default from config/BADILI_TARGET, else %q)",
			strings.Join(app.Targets(), ", "), config.TargetDefault))
	flag.Parse()

	// cancelled on SIGINT/SIGTERM
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// init configuration
	_c, span := telemetry.Tracer().Start(ctx, "InitConfiguration")
	cfg, err := config.InitConfiguration(_c)

	if err != nil {
		slog.Error(err.Error())
		os.Exit(1)
	}

	slog.DebugContext(ctx, "configuration loaded", "cfg", cfg)
	span.End()

	// the command line flag takes precedence over config and environment
	if *target != "" {
		cfg.Target = *target
	}

	targets, err := app.ParseTargets(cfg.Target)
	if err != nil {
		slog.Error(err.Error())
		os.Exit(1)
	}

	if cfg.Telemetry.Logs.Enabled {
		shutdown, err := attachOTLPLogs(ctx, cfg)
		if err != nil {
			slog.Error(err.Error())
			os.Exit(1)
		}
		defer shutdown() // runs after Run returns, so the shutdown lines are flushed
	}

	application, err := app.New(cfg, targets)
	if err != nil {
		slog.Error(err.Error())
		os.Exit(1)
	}

	slog.InfoContext(ctx, "starting", "targets", targets, "services", application.Names())

	// blocks until a shutdown signal or a service failure
	if err := application.Run(ctx); err != nil {
		slog.ErrorContext(ctx, "badili failed", "err", err)
		os.Exit(1)
	}

	slog.InfoContext(ctx, "shutdown complete")
}

// attachOTLPLogs also exports Badili's own logs over OTLP and returns the flush function.
func attachOTLPLogs(ctx context.Context, cfg *config.Config) (shutdown func(), err error) {
	var level slog.Level
	if err := level.UnmarshalText([]byte(cfg.Telemetry.Logs.Level)); err != nil {
		return nil, fmt.Errorf("telemetry.logs.level: %w", err)
	}

	instance, _ := os.Hostname()

	provider, err := telemetry.CreateSelfLogProvider(ctx, cfg.Exporter.OTLP, instance)
	if err != nil {
		return nil, err
	}

	logging.AttachOTLP(provider, level)

	return func() {
		flushCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		_ = provider.Shutdown(flushCtx)
	}, nil
}
