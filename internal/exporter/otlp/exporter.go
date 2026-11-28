// Copyright 2026 Tomasz Sobczak <ictslabs@gmail.com>
// SPDX-License-Identifier: AGPL-3.0-only

package otlp

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/grafana/dskit/services"
	"github.com/tomsobpl/badili/api/gelfapi/v1"
	"github.com/tomsobpl/badili/internal/config"
	"github.com/tomsobpl/badili/internal/grpcapi"
	"github.com/tomsobpl/badili/internal/telemetry"
	sdklog "go.opentelemetry.io/otel/sdk/log"
)

const (
	messageQueueSize     = 1024
	serverShutdownGrace  = 5 * time.Second
	providerFlushTimeout = 10 * time.Second
)

// Exporter is a dskit service that receives messages over gRPC and emits them as OTLP log records.
type Exporter struct {
	services.Service

	cfg      config.ExporterConfig
	lis      net.Listener
	provider *sdklog.LoggerProvider
	messages chan *gelfapi.Message
}

func New(cfg config.ExporterConfig) *Exporter {
	e := &Exporter{
		cfg:      cfg,
		messages: make(chan *gelfapi.Message, messageQueueSize),
	}
	e.Service = services.NewBasicService(e.starting, e.running, e.stopping).WithName("exporter")

	return e
}

// starting creates the OTLP pipeline and binds the gRPC port, so bad configuration fails fast.
func (e *Exporter) starting(ctx context.Context) error {
	provider, err := telemetry.CreateRawOtlpProvider(ctx, e.cfg.OTLP)
	if err != nil {
		return fmt.Errorf("exporter: create OTLP logger provider: %w", err)
	}

	addr := net.JoinHostPort(e.cfg.BindAddress, strconv.Itoa(e.cfg.Port))

	lis, err := net.Listen("tcp", addr)
	if err != nil {
		_ = provider.Shutdown(ctx)
		return fmt.Errorf("exporter: listen on %s: %w", addr, err)
	}

	e.provider = provider
	e.lis = lis
	slog.InfoContext(ctx, "exporter started", "addr", lis.Addr().String(), "otlp_endpoint", e.cfg.OTLP.Endpoint)

	return nil
}

// running serves gRPC until the service context is cancelled, then drains queued messages.
func (e *Exporter) running(ctx context.Context) error {
	var workers sync.WaitGroup

	for i := 0; i < max(e.cfg.WorkersCount, 1); i++ {
		workers.Add(1)
		go StartWorkerSupervisor(ctx, i, e.messages, e.provider, &workers)
	}

	srv := grpcapi.NewServer()
	gelfapi.RegisterMessageServiceServer(srv, &grpcapi.MessageServerImplementation{MessagesChan: e.messages})

	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(e.lis) }()

	var failure error

	select {
	case <-ctx.Done():
		slog.InfoContext(ctx, "exporter stopping")
	case failure = <-serveErr:
	}

	// WaitForHandlers guarantees no handler is writing to the channel once this returns
	grpcapi.StopServer(srv, serverShutdownGrace)

	close(e.messages) // tell workers no more data is coming
	workers.Wait()    // wait for workers to finish the queue

	if failure != nil {
		return fmt.Errorf("exporter: serve: %w", failure)
	}

	return nil
}

// stopping flushes buffered log records to the collector.
func (e *Exporter) stopping(_ error) error {
	if e.lis != nil {
		_ = e.lis.Close()
	}

	if e.provider == nil {
		return nil
	}

	slog.Info("shutting down logger provider")

	ctx, cancel := context.WithTimeout(context.Background(), providerFlushTimeout)
	defer cancel()

	if err := e.provider.Shutdown(ctx); err != nil {
		return fmt.Errorf("exporter: shutdown logger provider: %w", err)
	}

	return nil
}
