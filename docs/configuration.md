# Configuration

Sources, highest priority first: environment variables, `config.yaml` in the working
directory, defaults. A variable is `BADILI_` plus the key in upper case with dots as
underscores: `ring.memberlist.join_members` is `BADILI_RING_MEMBERLIST_JOIN_MEMBERS`.
`-target` overrides `target`.

| Key | Default | Description |
|---|---|---|
| `target` | `all` | Components to run: `all`, `listener`, `processor`, `exporter`, comma-separated |
| `listener.port` | `12201` | UDP port for GELF |
| `listener.upstream_address` | `127.0.0.1:50051` | Exporter address for complete messages |
| `listener.processor_address` | `127.0.0.1:50052` | Processor address when `ring.store=static` |
| `listener.workers_count` | `3` | Listener workers |
| `processor.bind_address` | `127.0.0.1` | gRPC bind address (`0.0.0.0` in containers) |
| `processor.port` | `50052` | gRPC port |
| `processor.exporter_address` | `127.0.0.1:50051` | Where reassembled messages go |
| `processor.workers_count` | `3` | Reassembly shards |
| `processor.reassembly_ttl` | `5s` | Incomplete messages are dropped after this |
| `processor.max_pending_messages` | `10000` | Cap on incomplete messages in memory |
| `exporter.bind_address` | `127.0.0.1` | gRPC bind address (`0.0.0.0` in containers) |
| `exporter.port` | `50051` | gRPC port |
| `exporter.workers_count` | `3` | Export workers |
| `exporter.otlp.endpoint` | `localhost:4317` | OTLP/gRPC collector |
| `exporter.otlp.insecure` | `false` | Plain-text OTLP |
| `exporter.otlp.headers` | `""` | `k=v,k2=v2` sent with every export (e.g. `uptrace-dsn=...`) |
| `telemetry.logs.enabled` | `false` | Also export Badili's own logs over OTLP to `exporter.otlp.*`, as service `badili`. stdout is always on |
| `telemetry.logs.level` | `warn` | Minimum level exported: `debug`, `info`, `warn`, `error` |
| `ring.store` | `static` | `static`, `inmemory`, `memberlist` |
| `ring.instance_id` | `<hostname>-<processor.port>` | Processor's ring ID |
| `ring.instance_addr` | detected | `host:port` listeners dial; detected from the bind address or first private interface |
| `ring.num_tokens` | `128` | Ring tokens per processor |
| `ring.heartbeat_period` | `5s` | Heartbeat interval |
| `ring.heartbeat_timeout` | `15s` | Silence after which a processor is skipped |
| `ring.auto_forget_period` | `1m` | Silent processors are removed after this |
| `ring.leave_delay` | `1s` | Wait between leaving the ring and draining |
| `ring.memberlist.bind_addr` / `bind_port` | `0.0.0.0` / `7946` | Gossip socket |
| `ring.memberlist.advertise_addr` / `advertise_port` | `""` / `0` | Address peers use to reach this node (behind NAT, in pods) |
| `ring.memberlist.join_members` | `""` | Gossip peers; required for `memberlist` |
