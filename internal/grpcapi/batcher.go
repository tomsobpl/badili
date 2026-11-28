// Copyright 2026 Tomasz Sobczak <ictslabs@gmail.com>
// SPDX-License-Identifier: AGPL-3.0-only

package grpcapi

import (
	"context"
	"log/slog"
	"time"

	"github.com/grafana/dskit/backoff"
)

// BatchStream is one open client-streaming RPC that carries batches of T.
type BatchStream[T any] interface {
	// Send transmits one batch. An error means the stream is broken.
	Send(batch []T) error
	// Close ends the stream and waits for the server's reply.
	Close() error
}

// Batcher accumulates items, sends them to a server in batches over a
// client stream, and keeps doing so across failures:
//
//   - a stream that cannot be opened, or that breaks, is re-opened with
//     exponential backoff;
//   - the batch that failed to send is retried first on the new stream, so
//     nothing is dropped or reordered while the server is merely unreachable;
//   - on shutdown, queued items are flushed on a stream that outlives the stop
//     signal, bounded by flushTimeout.
//
// Delivery is at-most-once for batches already handed to a connection that
// dies: client streams have no per-batch acknowledgement.
type Batcher[T any] struct {
	name          string
	id            int
	open          func(ctx context.Context) (BatchStream[T], error)
	batchSize     int
	flushInterval time.Duration
	flushTimeout  time.Duration
	backoff       backoff.Config

	items chan T
	done  chan struct{} // closed when Run returns
}

func newBatcher[T any](name string, id, bufferSize, batchSize int, flushInterval time.Duration, open func(context.Context) (BatchStream[T], error)) *Batcher[T] {
	return &Batcher[T]{
		name:          name,
		id:            id,
		open:          open,
		batchSize:     max(batchSize, 1),
		flushInterval: flushInterval,
		flushTimeout:  5 * time.Second,
		backoff:       backoff.Config{MinBackoff: 200 * time.Millisecond, MaxBackoff: 10 * time.Second},
		items:         make(chan T, bufferSize),
		done:          make(chan struct{}),
	}
}

// Submit queues an item. It blocks while the queue is full (back-pressure) and
// returns false, dropping the item, once the batcher has stopped.
func (b *Batcher[T]) Submit(item T) bool {
	select {
	case <-b.done:
		return false
	default:
	}

	select {
	case b.items <- item:
		return true
	case <-b.done:
		return false
	}
}

// TrySubmit queues an item without ever blocking. It returns false, dropping the
// item, if the queue is full or the batcher has stopped. Use it when one slow
// destination must not stall producers that also feed other destinations.
func (b *Batcher[T]) TrySubmit(item T) bool {
	select {
	case <-b.done:
		return false
	default:
	}

	select {
	case b.items <- item:
		return true
	default:
		return false
	}
}

// Run sends batches until stopCtx is cancelled, then flushes what is left.
func (b *Batcher[T]) Run(stopCtx context.Context) {
	defer close(b.done)

	l := slog.With("batcher", b.name, "worker_id", b.id)
	bo := backoff.New(stopCtx, b.backoff)

	ticker := time.NewTicker(b.flushInterval)
	defer ticker.Stop()

	var (
		pending      []T
		stream       BatchStream[T]
		cancelStream context.CancelFunc
	)

	for stopCtx.Err() == nil {
		if stream == nil {
			s, cancel, err := b.connect(stopCtx)
			if err != nil {
				if stopCtx.Err() == nil {
					l.WarnContext(stopCtx, "batcher: cannot open stream, retrying", "retries", bo.NumRetries(), "err", err)
					bo.Wait()
				}
				continue
			}

			stream, cancelStream = s, cancel
			l.InfoContext(stopCtx, "batcher: stream opened")
		}

		err := b.pump(stopCtx, stream, &pending, ticker.C, bo)
		if err == nil {
			break // stopped
		}

		l.WarnContext(stopCtx, "batcher: stream failed, reconnecting", "pending", len(pending), "err", err)
		closeStream(stream, cancelStream)
		stream, cancelStream = nil, nil
		bo.Wait()
	}

	b.finish(l, stream, cancelStream, pending)
}

// pump moves items from the queue to the stream until stopCtx is cancelled
// (returns nil) or a send fails (returns the error, keeping pending intact).
func (b *Batcher[T]) pump(stopCtx context.Context, stream BatchStream[T], pending *[]T, tick <-chan time.Time, bo *backoff.Backoff) error {
	send := func() error {
		if len(*pending) == 0 {
			return nil
		}
		if err := stream.Send(*pending); err != nil {
			return err
		}
		clear(*pending) // do not retain sent items through the backing array
		*pending = (*pending)[:0]
		bo.Reset()
		return nil
	}

	// a batch left over from a failed stream goes first
	if err := send(); err != nil {
		return err
	}

	for {
		select {
		case <-stopCtx.Done():
			return nil
		case item := <-b.items:
			*pending = append(*pending, item)
			if len(*pending) >= b.batchSize {
				if err := send(); err != nil {
					return err
				}
			}
		case <-tick:
			if err := send(); err != nil {
				return err
			}
		}
	}
}

// finish flushes pending and queued items on a bounded final attempt.
func (b *Batcher[T]) finish(l *slog.Logger, stream BatchStream[T], cancelStream context.CancelFunc, pending []T) {
	for drained := false; !drained; {
		select {
		case item := <-b.items:
			pending = append(pending, item)
		default:
			drained = true
		}
	}

	if len(pending) == 0 {
		closeStream(stream, cancelStream)
		return
	}

	flushCtx, cancelFlush := context.WithTimeout(context.Background(), b.flushTimeout)
	defer cancelFlush()

	sendAll := func() error {
		for len(pending) > 0 {
			n := min(b.batchSize, len(pending))
			if err := stream.Send(pending[:n]); err != nil {
				return err
			}
			pending = pending[n:]
		}
		return nil
	}

	// A stream that sat idle may have died unnoticed (nothing was sent on it), so
	// allow one reconnect, as the normal loop would.
	var err error
	for attempt := 0; attempt < 2; attempt++ {
		if stream == nil {
			var s BatchStream[T]
			var cancel context.CancelFunc

			if s, cancel, err = b.connect(flushCtx); err != nil {
				break
			}
			stream, cancelStream = s, cancel
		}

		// the stream must not hang shutdown if the server stops answering
		guard := context.AfterFunc(flushCtx, cancelStream)

		err = sendAll()
		closeStream(stream, cancelStream)
		guard()

		if err == nil {
			return
		}

		stream, cancelStream = nil, nil
	}

	l.Warn("batcher: dropping undelivered items on shutdown", "count", len(pending), "err", err)
}

// connect opens a stream whose lifetime is independent of abortCtx: abortCtx
// only aborts the attempt to open it. The caller owns the returned cancel func.
func (b *Batcher[T]) connect(abortCtx context.Context) (BatchStream[T], context.CancelFunc, error) {
	streamCtx, cancel := context.WithCancel(context.WithoutCancel(abortCtx))
	stopAbort := context.AfterFunc(abortCtx, cancel)

	s, err := b.open(streamCtx)

	if !stopAbort() { // abortCtx fired while opening, so the stream is already cancelled
		cancel()
		if err == nil {
			err = abortCtx.Err()
		}
		return nil, nil, err
	}

	if err != nil {
		cancel()
		return nil, nil, err
	}

	return s, cancel, nil
}

func closeStream[T any](s BatchStream[T], cancel context.CancelFunc) {
	if s != nil {
		_ = s.Close()
	}
	if cancel != nil {
		cancel()
	}
}
