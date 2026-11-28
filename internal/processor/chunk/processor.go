// Copyright 2026 Tomasz Sobczak <ictslabs@gmail.com>
// SPDX-License-Identifier: AGPL-3.0-only

// Package chunk implements the processor component: it receives GELF chunks
// from listeners, reassembles them into complete messages and forwards the
// decoded messages to the exporter.
package chunk

import (
	"context"
	"fmt"
	"hash/fnv"
	"log/slog"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/grafana/dskit/services"
	"github.com/tomsobpl/badili/api/gelfapi/v1"
	"github.com/tomsobpl/badili/internal/config"
	"github.com/tomsobpl/badili/internal/gelf"
	"github.com/tomsobpl/badili/internal/grpcapi"
)

const (
	shardQueueSize   = 1024
	senderBufferSize = 1000
	shutdownGrace    = 5 * time.Second
)

// Processor is a dskit service that reassembles GELF chunks and forwards complete messages.
type Processor struct {
	services.Service

	cfg        config.ProcessorConfig
	member     services.Service // keeps this processor registered in the ring; nil when static
	leaveDelay time.Duration
	lis        net.Listener
}

// New creates the processor. member, if not nil, registers it in the processor
// ring once it is serving; leaveDelay is how long it keeps serving after leaving
// the ring, so listeners stop routing chunks to it before it drains.
func New(cfg config.ProcessorConfig, member services.Service, leaveDelay time.Duration) *Processor {
	p := &Processor{cfg: cfg, member: member, leaveDelay: leaveDelay}
	p.Service = services.NewBasicService(p.starting, p.running, p.stopping).WithName("processor")

	return p
}

// starting binds the gRPC port, so a bad address fails the service instead of retrying forever.
func (p *Processor) starting(ctx context.Context) error {
	addr := net.JoinHostPort(p.cfg.BindAddress, strconv.Itoa(p.cfg.Port))

	lis, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("processor: listen on %s: %w", addr, err)
	}

	p.lis = lis
	slog.InfoContext(ctx, "processor started", "addr", lis.Addr().String(), "exporter", p.cfg.ExporterAddress)

	return nil
}

func (p *Processor) running(ctx context.Context) error {
	var h hooks

	if p.member != nil {
		h.serving = func(ctx context.Context) error {
			if err := services.StartAndAwaitRunning(ctx, p.member); err != nil {
				return fmt.Errorf("processor: join ring: %w", err)
			}
			slog.InfoContext(ctx, "processor joined the ring")
			return nil
		}
		h.leaving = func() {
			if err := services.StopAndAwaitTerminated(context.Background(), p.member); err != nil {
				slog.Warn("processor: leaving the ring failed", "err", err)
			}
			time.Sleep(p.leaveDelay)
		}
	}

	return run(ctx, p.cfg, p.lis, h)
}

func (p *Processor) stopping(_ error) error {
	if p.lis != nil {
		_ = p.lis.Close()
	}

	return nil
}

// shard owns one Reassembler. All chunks of a message hash to the same shard,
// so shards need no locking and scale with the configured worker count.
type shard struct {
	id    int
	in    chan *gelfapi.Chunk
	re    *Reassembler
	out   *grpcapi.MessageWorkerImplementation
	sweep time.Duration
}

func (s *shard) run(stop <-chan struct{}) {
	l := slog.With("shard", s.id)
	ticker := time.NewTicker(s.sweep)
	defer ticker.Stop()

	for {
		select {
		case c := <-s.in:
			s.handle(l, c)
		case now := <-ticker.C:
			s.re.Expire(now)
			s.report(l)
		case <-stop:
			// drain what is already queued, then give up on incomplete messages
			for {
				select {
				case c := <-s.in:
					s.handle(l, c)
				default:
					if n := s.re.Pending(); n > 0 {
						l.Warn("processor: dropping incomplete messages on shutdown", "count", n)
					}
					s.report(l)
					return
				}
			}
		}
	}
}

func (s *shard) handle(l *slog.Logger, c *gelfapi.Chunk) {
	payload, done := s.re.Add(c, time.Now())
	if !done {
		return
	}

	msg, err := gelf.Decode(payload)
	if err != nil {
		l.Warn("processor: dropping undecodable reassembled message", "message_id", c.MessageId, "err", err)
		return
	}

	s.out.Submit(msg)
}

// report logs discard counters as one aggregate line instead of one line per chunk.
func (s *shard) report(l *slog.Logger) {
	if st := s.re.TakeStats(); !st.isZero() {
		l.Warn("processor: discarded chunks",
			"expired_messages", st.Expired,
			"rejected_chunks", st.Rejected,
			"invalid_chunks", st.Invalid,
			"duplicate_chunks", st.Duplicates,
		)
	}
}

func dispatcher(shards []*shard) func(ctx context.Context, c *gelfapi.Chunk) error {
	return func(ctx context.Context, c *gelfapi.Chunk) error {
		h := fnv.New32a()
		_, _ = h.Write([]byte(c.MessageId))
		s := shards[int(h.Sum32()%uint32(len(shards)))]

		select {
		case s.in <- c:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// hooks let the caller take part in the processor's lifecycle.
type hooks struct {
	// serving runs once the gRPC server accepts connections; an error stops the processor.
	serving func(ctx context.Context) error
	// leaving runs first on shutdown, before the server stops accepting chunks.
	leaving func()
}

// run serves ChunkService on lis until ctx is cancelled, then drains in-flight
// chunks and flushes forwarded messages before returning.
func run(ctx context.Context, cfg config.ProcessorConfig, lis net.Listener, h hooks) error {
	conn, err := grpcapi.NewClientConn(cfg.ExporterAddress)
	if err != nil {
		_ = lis.Close()
		return fmt.Errorf("processor: connect to exporter: %w", err)
	}
	defer conn.Close()

	n := max(cfg.WorkersCount, 1)
	maxPending := max(cfg.MaxPendingMessages/n, 1)
	sweep := min(max(cfg.ReassemblyTTL/2, 100*time.Millisecond), time.Second)

	// Senders outlive shutdown of the shards so the final batches are flushed.
	senderCtx, stopSenders := context.WithCancel(context.WithoutCancel(ctx))
	defer stopSenders()

	var sendersWG, shardsWG sync.WaitGroup
	stop := make(chan struct{})
	shards := make([]*shard, n)

	for i := range shards {
		out := grpcapi.NewMessageWorker(conn, senderBufferSize, i)

		sendersWG.Add(1)
		go func() {
			defer sendersWG.Done()
			out.Start(senderCtx)
		}()

		s := &shard{
			id:    i,
			in:    make(chan *gelfapi.Chunk, shardQueueSize),
			re:    NewReassembler(cfg.ReassemblyTTL, maxPending),
			out:   out,
			sweep: sweep,
		}
		shards[i] = s

		shardsWG.Add(1)
		go func() {
			defer shardsWG.Done()
			s.run(stop)
		}()
	}

	srv := grpcapi.NewServer()
	gelfapi.RegisterChunkServiceServer(srv, &grpcapi.ChunkServerImplementation{Sink: dispatcher(shards)})

	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(lis) }()

	var serveFailure error

	if h.serving != nil {
		serveFailure = h.serving(ctx)
	}

	if serveFailure == nil {
		select {
		case <-ctx.Done():
			slog.InfoContext(ctx, "processor stopping")
		case serveFailure = <-serveErr:
		}
	}

	// leave the ring first so no new chunks are routed here, then drain
	if h.leaving != nil {
		h.leaving()
	}

	grpcapi.StopServer(srv, shutdownGrace)

	close(stop)
	shardsWG.Wait()
	stopSenders()
	sendersWG.Wait()

	if serveFailure != nil {
		return fmt.Errorf("processor: serve: %w", serveFailure)
	}

	return nil
}
