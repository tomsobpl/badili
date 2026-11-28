# Deployment

Badili is one binary and one image. `-target` (or `BADILI_TARGET`) selects which
components a process runs, so the same image serves a single container or a fleet.

| Target | Runs | Needs |
|---|---|---|
| `all` (default) | listener + processor + exporter | an OTLP collector |
| `listener` | UDP GELF ingress | exporter, processors |
| `processor` | chunk reassembly | exporter |
| `exporter` | OTLP export | an OTLP collector |

Targets can be combined, e.g. `-target=listener,processor`. Components always talk
to each other over gRPC, even inside one process, so moving between modes only
changes addresses, never behaviour.

```
UDP:12201 -> listener --complete messages--------------------> exporter -> OTLP collector
                 |                                                ^
                 +--chunks (routed by hash ring)--> processor ----+
```

## Choosing a mode

| | All-in-one | Distributed |
|---|---|---|
| Fits | internal use, modest volume | independent scaling, HA |
| Moving parts | 1 container | 3 deployments + gossip |
| `ring.store` | `static` (default) | `memberlist` |
| Scale | vertically (`*.workers_count`) | each component separately |

## All-in-one

[`examples/all-in-one`](../examples/all-in-one) runs `-target=all` next to Uptrace.
No ring configuration is needed; the listener sends chunks to the in-process
processor at `listener.processor_address` (default `127.0.0.1:50052`).

Note: its compose file builds a GELF producer from `examples/gelf-producer`, which
is no longer in the tree. Use [`examples/tools/send_gelf.py`](../examples/tools/send_gelf.py) instead.

## Distributed with Docker Compose

[`examples/distributed`](../examples/distributed): one image, four services (listener,
processor, exporter, and a collector that prints what it receives).

```bash
cd examples/distributed
docker compose up --build --scale processor=3
python3 ../tools/send_gelf.py --count 20
docker compose logs collector | grep demo-
```

How it fits together:

- Processors bind `0.0.0.0` and register in the ring with the container's address.
- Every ring participant (listener and processors) joins gossip through
  `dns+processor:7946`; the `dns+` prefix uses every A record of the service.
- `docker compose up --scale processor=5` adds processors with no other change.
  Listeners learn about them within a heartbeat or two.

## Kubernetes

[`examples/kubernetes`](../examples/kubernetes), applied with `kubectl apply -k examples/kubernetes`.

| Resource | Why |
|---|---|
| `Deployment badili-exporter` + `Service` | stateless; scale for OTLP throughput |
| `Deployment badili-processor` (+ PDB) | joins the ring; holds partial messages in memory |
| `Deployment badili-listener` + `Service` (UDP `LoadBalancer`) | stateless GELF ingress |
| `Service badili-gossip` (headless) | DNS discovery for gossip; selects listener and processor pods by label `badili.dev/gossip` |
| `ConfigMap badili`, `Secret badili-otlp` | shared settings; OTLP credentials |

Before applying: set the image, `BADILI_EXPORTER_OTLP_ENDPOINT` and the OTLP headers.

Details that matter:

- Pods set `BADILI_RING_INSTANCE_ADDR` and `BADILI_RING_MEMBERLIST_ADVERTISE_ADDR`
  from the pod IP (downward API), so peers always get a routable address.
- The gossip service uses `publishNotReadyAddresses` so a starting pod can find
  peers before it is ready.
- UDP load balancing needs a provider that supports it. Chunks of one message may
  reach different listeners; that is fine, each routes by message id.

## Scaling and shutdown

- **Listeners / exporters:** add replicas freely.
- **Processors:** add or remove replicas freely. A message whose chunks span the
  change is lost after `processor.reassembly_ttl`; complete messages are unaffected.
- **Graceful stop (SIGTERM):** a processor leaves the ring, waits `ring.leave_delay`,
  then drains. Listeners and exporters flush queued batches (bounded wait).
  Keep `terminationGracePeriodSeconds` above `leave_delay` plus a few seconds.
- **Crash:** the ring skips a silent processor after `ring.heartbeat_timeout`;
  chunks sent in that window are lost.
- **Back-pressure:** with `ring.store=static` listeners block when the processor is
  down (nothing dropped, UDP socket buffer may overflow). With a ring they drop and
  count instead; see [ring.md](ring.md).

## Badili's own logs

Logs are JSON on stdout (with `trace_id`/`span_id`). Set `BADILI_TELEMETRY_LOGS_ENABLED=true`
to also send them over OTLP to the same collector as the converted data, as service
`badili` with `service.instance.id` set to the hostname. Only `warn` and above by default
(`telemetry.logs.level`), so per-message lines stay out of the pipeline.
If the collector is down, stdout still has everything; exports are dropped, never blocked,
and shutdown waits at most about 5 s to flush.

## Troubleshooting

| Symptom | Check |
|---|---|
| Chunked messages never appear | listener log "chunk router: new processor"; processors "joined the ring"; `join_members` correct |
| `cannot detect an address to advertise` | set `ring.instance_addr` (and `ring.memberlist.advertise_addr`) |
| Listener logs `no_processor_available` drops | ring empty: processors not joined or gossip blocked (7946 TCP+UDP) |
| Listener logs `processor_queue_full` drops | a processor is slow or down; scale processors |
| Startup error about `join_members` | `ring.store=memberlist` requires it |
