# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Project Overview

**Badili** (Swahili: "to change/transform") is a high-throughput GELF-to-OpenTelemetry pipeline. It ingests GELF log packets and exports them as OTel LogRecords to OTLP-compatible collectors (e.g. Uptrace).

## Commands

```bash
# Generate Protobuf Go code from .proto files
make proto

# Build Docker image
make docker-build

# Remove Docker image
make docker-clean

# Remove generated .pb.go files
make clean

# Run tests
go test ./...

# Run a single test
go test ./internal/listener/gelf/... -run TestName

# Lint
golangci-lint run
```

## Architecture

Three internal microservices communicate via gRPC + Protocol Buffers:

```
UDP:12201 → Listener → (gRPC) → Exporter → OTLP Collector
                 └─ chunks ─(gRPC, routed by hash ring)→ Processor ─(gRPC)→ Exporter
```

1. **`internal/listener/udp/`** — Receives UDP packets. Complete messages are decoded (gzip/zlib, JSON → `gelfapi.Message`) and sent via gRPC to the exporter; GELF chunks are sent to the processor.
2. **`internal/processor/chunk/`** — gRPC server (`ChunkService`) that reassembles chunked GELF messages (sharded by message id, TTL-bounded), decodes them and forwards them to the exporter. Shared wire-format code lives in `internal/gelf/`. `internal/cluster/` is the processor hash ring (dskit ring + memberlist): processors register, listeners route chunks by `message_id`; `ring.store` selects `static` (default), `inmemory` or `memberlist`.
3. **`internal/exporter/otlp/`** — gRPC server that receives batched messages and converts them to `otellog.Record`, emitting via the OTLP batch processor.
4. **`internal/grpcapi/`** — gRPC service implementations (`MessageService`) and the client-side message batcher (100 items or 2000ms flush).
5. **`api/gelfapi/v1/`** — Protobuf definitions; generated files (`*.pb.go`, `*_grpc.pb.go`) must not be edited by hand — run `make proto`.

**Entry point:** `cmd/badili/main.go` parses `-target` (or `BADILI_TARGET`, default `all`), builds the component set via `internal/app` (dskit `modules` + `services`), then blocks until SIGINT/SIGTERM or a service failure (non-zero exit). One binary runs any subset of `listener`, `processor`, `exporter` (e.g. `badili -target=listener`), so the same image serves all-in-one and per-component deployments.

**Configuration:** Viper-based. Sources in priority order: env vars (`BADILI_` prefix) > `config.yaml` in CWD > compiled defaults. Key defaults: listener port `12201`, exporter gRPC port `50051`.

## Architectural Rules (from AGENTS.md)

- All internal data transfer uses `google.golang.org/protobuf` — no other serialization formats internally.
- Use the **OpenTelemetry Go SDK** for internal logging/metrics/spans. Never use `log` or `fmt.Printf` for production logging.
- `cmd/badili` is only for signal handling and dependency injection; business logic belongs in `internal/`.
- **No hardcoded worker counts.** Use dynamic worker pools that scale based on channel depth or context-managed goroutines.
- Network I/O must be non-blocking: use buffered channels and `select` with context cancellation.
- Services must be stateless where possible.
- Components are `grafana/dskit` services (`starting`/`running`/`stopping`) selected as dskit modules by `-target`; graceful shutdown happens by cancelling the service context and draining in `running`.
- Error handling: "Return Early" pattern; wrap errors with context using `fmt.Errorf("component: action: %w", err)`.

## Repository rules

- Always use Conventional Commits messages
- Always format commits descriptions with Markdown
- Keep commits descriptions clean and short, stick to the facts only
- Do not add any boilerplate about agent usage and coauthoring
