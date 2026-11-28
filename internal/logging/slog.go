// Copyright 2026 Tomasz Sobczak <ictslabs@gmail.com>
// SPDX-License-Identifier: AGPL-3.0-only

package logging

import (
	"context"
	"log/slog"
	"os"

	"github.com/go-slog/otelslog"
	contribotelslog "go.opentelemetry.io/contrib/bridges/otelslog"
	sdklog "go.opentelemetry.io/otel/sdk/log"
)

// loggerName is the instrumentation scope of Badili's own logs.
const loggerName = "badili"

// SetupLogger logs JSON to stdout, tagged with the trace and span of the context.
func SetupLogger() {
	slog.SetDefault(slog.New(stdoutHandler()))
}

// AttachOTLP also exports log records at or above min through provider. stdout
// stays on, so logs survive a collector outage and the early/late lines the
// provider never sees (config errors, final shutdown message) are not lost.
func AttachOTLP(provider *sdklog.LoggerProvider, min slog.Level) {
	slog.SetDefault(slog.New(newOTLPFanout(provider, min)))
}

func stdoutHandler() slog.Handler {
	return otelslog.NewHandler(slog.NewJSONHandler(os.Stdout, nil))
}

func newOTLPFanout(provider *sdklog.LoggerProvider, min slog.Level) slog.Handler {
	return slog.NewMultiHandler(
		stdoutHandler(),
		&levelHandler{
			min:  min,
			next: contribotelslog.NewHandler(loggerName, contribotelslog.WithLoggerProvider(provider)),
		},
	)
}

// levelHandler drops records below min before they reach next.
type levelHandler struct {
	min  slog.Level
	next slog.Handler
}

func (h *levelHandler) Enabled(ctx context.Context, l slog.Level) bool {
	return l >= h.min && h.next.Enabled(ctx, l)
}

func (h *levelHandler) Handle(ctx context.Context, r slog.Record) error {
	return h.next.Handle(ctx, r)
}

func (h *levelHandler) WithAttrs(a []slog.Attr) slog.Handler {
	return &levelHandler{min: h.min, next: h.next.WithAttrs(a)}
}

func (h *levelHandler) WithGroup(name string) slog.Handler {
	return &levelHandler{min: h.min, next: h.next.WithGroup(name)}
}
