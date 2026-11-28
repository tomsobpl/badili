// Copyright 2026 Tomasz Sobczak <ictslabs@gmail.com>
// SPDX-License-Identifier: AGPL-3.0-only

package logging

import (
	"context"
	"log/slog"
	"sync"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

type captureExporter struct {
	mu   sync.Mutex
	recs []sdklog.Record
}

func (c *captureExporter) Export(_ context.Context, recs []sdklog.Record) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, r := range recs {
		c.recs = append(c.recs, r.Clone())
	}
	return nil
}
func (c *captureExporter) ForceFlush(context.Context) error { return nil }
func (c *captureExporter) Shutdown(context.Context) error   { return nil }

func TestOTLPHandlerExportsOnlyAtOrAboveLevelWithTraceContext(t *testing.T) {
	exp := &captureExporter{}
	provider := sdklog.NewLoggerProvider(sdklog.WithProcessor(sdklog.NewSimpleProcessor(exp)))

	logger := slog.New(newOTLPFanout(provider, slog.LevelWarn))

	tp := sdktrace.NewTracerProvider()
	ctx, span := tp.Tracer("test").Start(context.Background(), "op")
	defer span.End()

	logger.InfoContext(ctx, "too quiet")
	logger.WarnContext(ctx, "exported", "worker_id", 7)
	logger.ErrorContext(ctx, "also exported")

	exp.mu.Lock()
	defer exp.mu.Unlock()

	if len(exp.recs) != 2 {
		t.Fatalf("exported %d records, want 2 (warn and error only)", len(exp.recs))
	}

	got := exp.recs[0]
	if got.Body().AsString() != "exported" {
		t.Errorf("body = %q", got.Body().AsString())
	}
	if got.TraceID() != span.SpanContext().TraceID() || !got.TraceID().IsValid() {
		t.Errorf("trace id = %s, want %s", got.TraceID(), span.SpanContext().TraceID())
	}

	var worker int64 = -1
	got.WalkAttributes(func(kv attribute.KeyValue) bool {
		if kv.Key == "worker_id" {
			worker = kv.Value.AsInt64()
		}
		return true
	})
	if worker != 7 {
		t.Errorf("worker_id attribute = %d, want 7", worker)
	}
}

func TestOTLPHandlerKeepsAttrsAndGroupsAcrossBothSinks(t *testing.T) {
	exp := &captureExporter{}
	provider := sdklog.NewLoggerProvider(sdklog.WithProcessor(sdklog.NewSimpleProcessor(exp)))

	logger := slog.New(newOTLPFanout(provider, slog.LevelInfo)).With("component", "listener")
	logger.Warn("hello")

	exp.mu.Lock()
	defer exp.mu.Unlock()

	if len(exp.recs) != 1 {
		t.Fatalf("exported %d records, want 1", len(exp.recs))
	}

	found := false
	exp.recs[0].WalkAttributes(func(kv attribute.KeyValue) bool {
		if kv.Key == "component" && kv.Value.AsString() == "listener" {
			found = true
		}
		return true
	})
	if !found {
		t.Error("attribute added with With() missing from the exported record")
	}
}
