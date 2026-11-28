# AI agent & developer instructions (Badili project)

## Project vision

**Badili** (Swahili: "to change/transform") is a high-throughput GELF-to-OTel pipeline.
It ingests GELF log packets over UDP and exports them as OpenTelemetry `LogRecord`s to an
OTLP-compatible collector (e.g. Uptrace). Internally, three microservices communicate via
gRPC + Protocol Buffers:

```
UDP:12201 → Listener → (gRPC) → Exporter → OTLP Collector
                 └─ chunks ─(gRPC, routed by hash ring)→ Processor ─(gRPC)→ Exporter
```
Complete GELF messages go straight from listener to exporter. Only chunked messages
take the detour through the processor, which reassembles them.

---

## Directory map

```
cmd/badili/          – binary entry point (flags, signal handling + DI only)
internal/app/        – target selection (-target) and component lifecycle manager
api/gelfapi/v1/      – Protobuf + gRPC definitions (generated files, do not edit by hand)
internal/
  config/            – Viper-based configuration loader and compiled defaults
  cluster/           – processor ring (dskit ring + memberlist): owner lookup, processor membership, listener-side ChunkRouter
  gelf/              – GELF wire format shared by listener and processor (chunk header parsing, decompress + JSON decode)
  listener/udp/      – UDP socket, packet routing: complete messages → exporter, chunks → processor
  processor/chunk/   – ChunkService gRPC server, sharded chunk reassembly, forwards decoded messages to exporter
  exporter/otlp/     – gRPC server, Message → OTel LogRecord, OTLP/gRPC emission
  grpcapi/           – Shared gRPC server (MessageService) and client batcher (MessageWorker)
  telemetry/         – OTel tracer/logger provider setup; GELF→OTel severity mapping
  logging/           – slog + OTel handler initialisation
examples/            – Docker Compose + Uptrace config for local testing
```

---

## Data flow (detailed)

```
UDP socket (port 12201)
  └─ raw packets → buffered channel (cap 1024)
        └─ Listener workers (×N)
              ├─ detect magic bytes → chunked / gzip / zlib / plain
              ├─ decompress
              ├─ unmarshal JSON → gelfapi.Message (Protobuf)
              └─ MessageWorker (gRPC client batcher)
                    ├─ accumulate up to 100 messages OR 2 s flush
                    └─ StreamMessageBatch RPC → Exporter gRPC server :50051
                          └─ messages channel (cap 1024)
                                └─ Exporter workers (×N)
                                      ├─ gelfapi.Message → otellog.Record
                                      └─ Logger.Emit() → OTLP/gRPC batch processor → Uptrace :4317
```

### GELF → OTel LogRecord field mapping

| GELF field       | OTel LogRecord            |
|------------------|---------------------------|
| `short_message`  | Body                      |
| `level` (0–7)    | Severity (see table below)|
| `timestamp`      | Timestamp (Unix epoch)    |
| `version`        | Attribute `gelf.version`  |
| `host`           | Attribute `host.name`     |
| `full_message`   | Attribute `exception.stacktrace` |
| `_key` (extras)  | Attribute `app.extra.key` |

### GELF level → OTel severity

| GELF | Syslog name  | OTel Severity  |
|------|--------------|----------------|
| 0    | Emergency    | SeverityFatal4 |
| 1    | Alert        | SeverityFatal1 |
| 2    | Critical     | SeverityError4 |
| 3    | Error        | SeverityError1 |
| 4    | Warning      | SeverityWarn   |
| 5    | Notice       | SeverityInfo2  |
| 6    | Informational| SeverityInfo1  |
| 7    | Debug        | SeverityDebug  |

---

## gRPC / Protobuf API (`api/gelfapi/v1/`)

### MessageService (`message.proto`)
- `StreamMessageBatch(stream MessageBatch) → MessageBatchSummary`
- `MessageBatch` carries repeated `Message` (version, host, short_message, full_message,
  timestamp, level, extras as `google.protobuf.Struct`).
- **Wired** in listener worker (client) and exporter (server).

### ChunkService (`chunk.proto`)
- `StreamChunkBatch(stream ChunkBatch) → ChunkBatchSummary`
- `Chunk` carries message_id, sequence_num, sequence_count, payload (bytes), timestamp.
- **Wired** in listener worker (client, `grpcapi.ChunkWorkerImplementation`) and processor (server).
- `message_id` is the hex of the 8-byte GELF id; `timestamp` is the listener's receive time in Unix nanoseconds.

**Generated files** (`*.pb.go`, `*_grpc.pb.go`) must never be edited by hand.
Regenerate with `make proto`.

---

## Configuration (`internal/config/`)

Sources, highest priority first:
1. Environment variables — prefix `BADILI_` (e.g. `BADILI_LISTENER_PORT=12201`)
2. `config.yaml` in the current working directory
3. Compiled defaults

| Key                  | Default     | Description                      |
|----------------------|-------------|----------------------------------|
| `target`             | `all`       | Components to run: `all`, `listener`, `processor`, `exporter` (comma-separated). Also `-target` flag (highest priority) |
| `listener.port`      | `12201`     | UDP port                         |
| `listener.upstream_address` | `127.0.0.1:50051` | gRPC address messages are forwarded to (DNS names allowed) |
| `listener.type`      | `"udp"`     |                                  |
| `listener.processor_address` | `127.0.0.1:50052` | gRPC address GELF chunks are sent to; empty drops chunked messages |
| `processor.bind_address` | `127.0.0.1` | ChunkService bind address       |
| `processor.port`     | `50052`     | ChunkService gRPC port           |
| `processor.exporter_address` | `127.0.0.1:50051` | Where reassembled messages are forwarded |
| `processor.workers_count` | `3`    | Reassembly shards (chunks are routed by `hash(message_id)`) |
| `processor.reassembly_ttl` | `5s`  | Incomplete messages older than this are dropped |
| `processor.max_pending_messages` | `10000` | Cap on incomplete messages in memory (split across shards) |
| `telemetry.logs.enabled` / `.level` | `false` / `warn` | Also export Badili's own logs over OTLP (to `exporter.otlp.*`); stdout always on. `logging.AttachOTLP` fans `slog` out to stdout + an OTel handler |
| `ring.store`         | `static`    | How listeners find processors: `static` (fixed `listener.processor_address`, no ring), `inmemory` (ring inside one process), `memberlist` (gossip between processes) |
| `ring.instance_id`   | `<host>-<processor.port>` | This processor's ID in the ring |
| `ring.instance_addr` | derived     | `host:port` listeners dial; default is the processor bind address, or the first private interface address when binding `0.0.0.0` |
| `ring.num_tokens`    | `128`       | Ring tokens per processor |
| `ring.heartbeat_period` / `ring.heartbeat_timeout` | `5s` / `15s` | A processor silent for longer than the timeout is skipped (failover) |
| `ring.auto_forget_period` | `1m`   | Silent processors are removed from the ring after this |
| `ring.leave_delay`   | `1s`        | A stopping processor leaves the ring, waits this long, then drains |
| `ring.memberlist.bind_addr` / `.bind_port` | `0.0.0.0` / `7946` | Gossip socket (TCP+UDP) |
| `ring.memberlist.advertise_addr` / `.advertise_port` | `""` / `0` | Address other nodes use to reach this one (needed behind NAT) |
| `ring.memberlist.join_members` | `""` | Comma-separated `host:port` gossip peers; required for `memberlist`. `dns+name:port` resolves all A records (Kubernetes headless service) |
| `exporter.bind_address` | `127.0.0.1` | gRPC bind address; use `0.0.0.0` when listener runs in another process/pod |
| `exporter.port`      | `50051`     | Internal gRPC server port        |
| `exporter.otlp.endpoint` | `localhost:4317` | OTLP/gRPC collector `host:port` |
| `exporter.otlp.insecure` | `false`  | Plaintext gRPC (no TLS)          |
| `exporter.otlp.headers`  | `""`     | `key=value,key2=value2` sent with every export (e.g. `uptrace-dsn=...`) |
| `exporter.type`      | `"otlpgrpc"`|                                  |

---

## Core architectural rules

### Serialization
- All internal data transfer must use `google.golang.org/protobuf`. No other serialisation
  formats (JSON, msgpack, etc.) are permitted between internal services.

### Observability
- Use the **OpenTelemetry Go SDK** for all internal logging, metrics, and tracing.
- Never use `log`, `fmt.Printf`, or bare `fmt.Println` for production logging.
- Structured logs via `slog` backed by the OTel handler (`internal/logging/slog.go`).
- Exception: `grafana/dskit` logs through a go-kit logger interface. It is bridged to slog
  (`internal/logging/gokit.go`), so dskit output still goes through the same pipeline.

### Logic placement
- `cmd/badili`: Signal handling and dependency injection only — no business logic.
- `internal/`: All business logic. Never import `internal/` packages from `cmd/` except
  for wiring.

### Concurrency and scaling
- **No hardcoded worker counts.** Worker pools must scale dynamically (e.g. based on
  channel depth or a `context`-managed goroutine per request).
- **Non-blocking I/O.** Use buffered channels and `select` with context cancellation;
  never block the goroutine supervisor on a single operation.

### State management
- **Stateless services.** Services must not retain message state between requests except
  where explicitly required (e.g. chunk reassembly in the processor).
- **Graceful shutdown.** Components are `dskit/services`; the app stops them via
  `StopAsync`, which cancels the service context passed to `running`. Drain in-flight
  messages before `running` returns; senders (`MessageWorker`, `ChunkWorker`) must flush
  their remaining batch on a context that outlives the packet/message loop.

### Error handling
- Use the **Return Early** pattern — handle errors at the call site, not deep in call stacks.
- Wrap errors with context: `fmt.Errorf("component: action: %w", err)`.
- Worker supervisors must recover from panics and restart workers with backoff rather than
  crashing the whole process.
- Startup failures (port in use, bad config) fail the service in `starting`; the process
  exits non-zero and the orchestrator restarts it. Do not retry binds in a loop.

---

## Processor ring (`internal/cluster/`)

All chunks of one GELF message must reach the same processor, so processors register in a
dskit hash ring and listeners route each chunk by `fnv32a(message_id)`.

- **Membership:** a processor registers (ACTIVE, `ring.num_tokens` tokens) once it is serving
  and heartbeats every `ring.heartbeat_period`. On shutdown it leaves the ring first, waits
  `ring.leave_delay` so listeners stop routing to it, then drains.
- **Routing:** `cluster.ChunkRouter` keeps one `Batcher` stream per processor. The owner is
  the first *healthy* instance walking the ring from the key. Unhealthy (silent) instances
  are skipped, so a crashed processor's share moves to the next one after
  `ring.heartbeat_timeout` and returns when it recovers. This is `failoverStrategy`; dskit's
  default would instead refuse to route those keys until the instance is forgotten.
- **Back-pressure:** with `ring.store=static` there is one destination and the router blocks
  when its queue is full. With a ring, submits never block: a full queue drops the chunk
  (counted, logged as one aggregate line), so one dead processor cannot stall chunks for others.
- **Not guaranteed:** a message whose chunks straddle a ring change (processor joined, left or
  crashed) is lost; it expires at the processor after `processor.reassembly_ttl`. In-flight
  chunks to a processor that died before its heartbeat timeout are lost the same way.
- **Modules:** `memberlist-kv` and `processor-ring` are hidden dskit modules. `listener` depends
  on `processor-ring`, `processor` on `memberlist-kv`; with `static` they have no service.
- **Go modules:** `go.mod` carries two workarounds. `replace github.com/hashicorp/memberlist`
  mirrors dskit's own (Go ignores a dependency's `replace`), and `exclude` of the 2018
  `google.golang.org/genproto` keeps it from overlapping the split genproto modules.

---

## Service pattern

Each component (`internal/{listener/udp,processor/chunk,exporter/otlp}`) is a
`services.Service` built with `services.NewBasicService(starting, running, stopping)`
and created by `New(cfg)`:

- `starting(ctx)` — acquire resources that can fail (bind sockets/ports, create the OTLP
  pipeline). An error fails the service and the process.
- `running(ctx)` — start workers, serve until `ctx` is cancelled, then drain and return.
  Return an error only for unrecoverable runtime failures.
- `stopping(err)` — release resources and flush (close sockets, `LoggerProvider.Shutdown`).

`internal/app` registers the components as `dskit/modules` (`listener`, `processor`,
`exporter`, plus `all` which only groups them) and runs them with `services.Manager`.
Components have no in-process dependencies (they talk over gRPC), so `-target=listener`
starts only the listener.

Senders to other components (`MessageWorker`, `ChunkWorker`) are `grpcapi.Batcher`s. Their
streams are deliberately **not** tied to the stop context: cancelling it only stops intake and
triggers a flush, which needs a live stream. `Submit` never blocks after the batcher stopped.

Inside a component, worker goroutines are still supervised (restart with a delay on
failure) via `StartWorkerSupervisor`. gRPC servers are created with `grpcapi.NewServer`
(`WaitForHandlers`) and stopped with `grpcapi.StopServer`, so channels that handlers
write to can be closed safely afterwards.

---

## Known gaps / WIP areas

| Area | Status | Notes |
|---|---|---|
| Processor reassembly | **Done** | Incomplete messages are dropped after `reassembly_ttl`; no partial forwarding |
| `MessageWorker` / `ChunkWorker` | **Done** | Both are thin wrappers over `grpcapi.Batcher`: reconnect with backoff, failed batch retried first on the new stream, bounded final flush on shutdown. Delivery is at-most-once for batches already handed to a connection that dies (client streams have no per-batch ack) |
| Metrics | **Missing** | Only traces and logs are emitted; no OTel metrics |
| Processor ring | **Done** | `static` / `inmemory` / `memberlist` stores; failover past silent processors; verified with real multi-process gossip (graceful leave, SIGKILL). Messages straddling a ring change are lost (TTL-expired) |
| Tests | **Partial** | Unit tests for gelf, batcher, workers, reassembler, processor, cluster/router, app. No Docker/compose or live-collector tests |
| Examples / docs | **Done, unrun** | `examples/distributed` (compose) and `examples/kubernetes` (kustomize) validate (`docker compose config`, `kubectl kustomize`) but were not run against a live Docker daemon / cluster. User docs are in `docs/` |
| Dynamic worker counts | **Partial** | Worker counts come from config (`*.workers_count`), not from load |
| Configurable endpoints | **Done** | listener upstream address, exporter bind address and OTLP endpoint/headers are configurable |

---

## Tooling

| Tool | Version / Notes |
|---|---|
| `grafana/dskit` | Pinned to an exact commit (pseudo-version) in `go.mod`; it has no semver tags. Never use `@main`/`@latest` |
| Go | 1.26.10 (pinned in `go.mod`, `.go-version`, Dockerfile) |
| `protoc-gen-go` | Use with `protoc-gen-go-grpc`; run via `make proto` |
| Linter | `golangci-lint` — follow standard rule set |
| Docker | Multi-stage build; see `Dockerfile` and `make docker-build` |

---

## Common commands

```bash
make proto          # regenerate *.pb.go from .proto files
make docker-build   # build badili:latest Docker image
make docker-clean   # remove Docker image
make clean          # remove generated .pb.go files
go test ./...       # run all tests
golangci-lint run   # lint
```
