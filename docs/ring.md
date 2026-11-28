# Processor ring

GELF splits large messages into UDP chunks. All chunks of a message must reach the
same processor to be reassembled, so processors register in a hash ring
(`grafana/dskit` ring over memberlist gossip) and listeners route each chunk by
`fnv32a(message_id)`.

## Stores (`ring.store`)

| Store | Use |
|---|---|
| `static` (default) | One processor at `listener.processor_address`; no ring, no gossip |
| `inmemory` | Ring inside one process (`-target=all`, tests) |
| `memberlist` | Ring shared by gossip between processes; needs `ring.memberlist.join_members` |

`join_members` is a comma-separated list of `host:port`. Prefix a name with `dns+`
to use every A record (Kubernetes headless service, Compose service name).
Only listeners and processors take part in gossip; the exporter does not.

## Behaviour

- **Join:** a processor registers after its gRPC server is accepting connections.
- **Leave:** on SIGTERM it leaves the ring first, waits `ring.leave_delay` so listeners
  stop routing to it, then drains and flushes.
- **Failure:** a processor silent for `ring.heartbeat_timeout` is skipped; its share
  moves to the next healthy processor and returns when it recovers. After
  `ring.auto_forget_period` it is removed.
- **Listener side:** one batched, reconnecting stream per processor; idle ones close
  after a minute.

## Loss and back-pressure

- A message whose chunks straddle a ring change (join, leave, crash) is lost; it
  expires after `processor.reassembly_ttl`.
- `static`: single destination, so submitting blocks when the queue is full.
- Ring modes: a full queue drops the chunk, counted and logged as one summary line
  per 10 s (`no_processor_available`, `processor_queue_full`). This stops a dead
  processor from stalling chunks for healthy ones.
- Delivery to a processor is at-most-once; there are no per-batch acknowledgements.

## Ports

| Port | Protocol | Component |
|---|---|---|
| 12201 | UDP | listener (GELF) |
| 50051 | TCP | exporter (gRPC) |
| 50052 | TCP | processor (gRPC) |
| 7946 | TCP + UDP | listener, processor (gossip) |
