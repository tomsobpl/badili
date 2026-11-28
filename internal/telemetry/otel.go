// Copyright 2026 Tomasz Sobczak <ictslabs@gmail.com>
// SPDX-License-Identifier: AGPL-3.0-only

package telemetry

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/tomsobpl/badili/internal/config"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploggrpc"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

func InitTracer() {
	otel.SetTracerProvider(sdktrace.NewTracerProvider())
}

func Tracer() trace.Tracer {
	return otel.Tracer("badili")
}

// ParseHeaders parses "key=value,key2=value2" (the OTEL_EXPORTER_OTLP_HEADERS format).
func ParseHeaders(s string) (map[string]string, error) {
	headers := map[string]string{}

	for _, pair := range strings.Split(s, ",") {
		pair = strings.TrimSpace(pair)
		if pair == "" {
			continue
		}

		k, v, ok := strings.Cut(pair, "=")
		k = strings.TrimSpace(k)
		if !ok || k == "" {
			return nil, fmt.Errorf("telemetry: parse headers: invalid pair %q, want key=value", pair)
		}

		headers[k] = strings.TrimSpace(v)
	}

	return headers, nil
}

// newLogExporter builds the OTLP/gRPC log exporter for cfg.
func newLogExporter(ctx context.Context, cfg config.OTLPConfig) (sdklog.Exporter, error) {
	headers, err := ParseHeaders(cfg.Headers)
	if err != nil {
		return nil, err
	}

	opts := []otlploggrpc.Option{otlploggrpc.WithEndpoint(cfg.Endpoint)}
	if cfg.Insecure {
		opts = append(opts, otlploggrpc.WithInsecure())
	}
	if len(headers) > 0 {
		opts = append(opts, otlploggrpc.WithHeaders(headers))
	}

	exporter, err := otlploggrpc.New(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("telemetry: create otlp log exporter: %w", err)
	}

	return exporter, nil
}

// CreateSelfLogProvider exports Badili's own logs as service "badili". It is
// separate from the provider that carries converted GELF data, which has no
// resource on purpose. Exporting never blocks: a full queue drops records.
func CreateSelfLogProvider(ctx context.Context, cfg config.OTLPConfig, instance string) (*sdklog.LoggerProvider, error) {
	exporter, err := newLogExporter(ctx, cfg)
	if err != nil {
		return nil, err
	}

	return sdklog.NewLoggerProvider(
		sdklog.WithProcessor(sdklog.NewBatchProcessor(exporter,
			sdklog.WithMaxQueueSize(1024),
			sdklog.WithExportTimeout(2*time.Second),
		)),
		sdklog.WithResource(resource.NewSchemaless(
			attribute.String("service.name", "badili"),
			attribute.String("service.instance.id", instance),
		)),
	), nil
}

func CreateRawOtlpProvider(ctx context.Context, cfg config.OTLPConfig) (*sdklog.LoggerProvider, error) {
	exporter, err := newLogExporter(ctx, cfg)
	if err != nil {
		return nil, err
	}

	processor := sdklog.NewBatchProcessor(
		exporter,
		sdklog.WithMaxQueueSize(2048),
		sdklog.WithExportMaxBatchSize(512),
		sdklog.WithExportTimeout(2*time.Second),
	)

	return sdklog.NewLoggerProvider(
		sdklog.WithProcessor(processor),
		sdklog.WithResource(resource.Empty()),
	), nil
}

//// Simplified initialization for the example
//func InitTracerProvider() *sdktrace.TracerProvider {
//	exporter, _ := stdouttrace.New(stdouttrace.WithPrettyPrint())
//	tp := sdktrace.NewTracerProvider(
//		sdktrace.WithBatcher(exporter),
//		sdktrace.WithResource(resource.NewWithAttributes(
//			semconv.SchemaURL,
//			semconv.ServiceNameKey.String("udp-worker-service"),
//		)),
//	)
//	otlp.SetTracerProvider(tp)
//	return tp
//}
