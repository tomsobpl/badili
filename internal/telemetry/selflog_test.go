// Copyright 2026 Tomasz Sobczak <ictslabs@gmail.com>
// SPDX-License-Identifier: AGPL-3.0-only

package telemetry

import (
	"context"
	"log/slog"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/tomsobpl/badili/internal/config"
	"github.com/tomsobpl/badili/internal/logging"
	collogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	"google.golang.org/grpc"
)

type logsSink struct {
	collogs.UnimplementedLogsServiceServer
	mu  sync.Mutex
	req []*collogs.ExportLogsServiceRequest
}

func (s *logsSink) Export(_ context.Context, r *collogs.ExportLogsServiceRequest) (*collogs.ExportLogsServiceResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.req = append(s.req, r)
	return &collogs.ExportLogsServiceResponse{}, nil
}

// Badili's own logs reach a real OTLP/gRPC endpoint, tagged as service "badili",
// and shutting the provider down flushes what is queued.
func TestSelfLogsAreExportedOverOTLP(t *testing.T) {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	sink := &logsSink{}
	srv := grpc.NewServer()
	collogs.RegisterLogsServiceServer(srv, sink)
	go srv.Serve(lis)
	t.Cleanup(srv.Stop)

	provider, err := CreateSelfLogProvider(context.Background(),
		config.OTLPConfig{Endpoint: lis.Addr().String(), Insecure: true}, "test-host")
	if err != nil {
		t.Fatal(err)
	}

	prev := slog.Default()
	t.Cleanup(func() { slog.SetDefault(prev) })

	logging.AttachOTLP(provider, slog.LevelWarn)
	slog.Info("not exported")
	slog.Warn("exported over otlp", "k", "v")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := provider.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}

	sink.mu.Lock()
	defer sink.mu.Unlock()

	var bodies []string
	attrs := map[string]string{}
	for _, r := range sink.req {
		for _, rl := range r.ResourceLogs {
			for _, a := range rl.Resource.Attributes {
				attrs[a.Key] = a.Value.GetStringValue()
			}
			for _, sl := range rl.ScopeLogs {
				for _, rec := range sl.LogRecords {
					bodies = append(bodies, rec.Body.GetStringValue())
				}
			}
		}
	}

	if len(bodies) != 1 || bodies[0] != "exported over otlp" {
		t.Errorf("received %v, want only the warn record", bodies)
	}
	if attrs["service.name"] != "badili" || attrs["service.instance.id"] != "test-host" {
		t.Errorf("resource attributes = %v", attrs)
	}
}
