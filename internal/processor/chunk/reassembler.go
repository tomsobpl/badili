// Copyright 2026 Tomasz Sobczak <ictslabs@gmail.com>
// SPDX-License-Identifier: AGPL-3.0-only

package chunk

import (
	"time"

	"github.com/tomsobpl/badili/api/gelfapi/v1"
	"github.com/tomsobpl/badili/internal/gelf"
)

// Stats counts messages and chunks the reassembler discarded since the last TakeStats.
type Stats struct {
	Expired    uint64 // messages dropped because the TTL elapsed before all chunks arrived
	Rejected   uint64 // chunks dropped because the pending-message limit was reached
	Invalid    uint64 // chunks dropped because they were malformed or inconsistent
	Duplicates uint64 // chunks dropped because that sequence number was already received
}

func (s Stats) isZero() bool { return s == Stats{} }

type partial struct {
	parts    [][]byte
	received int
	firstAt  time.Time
}

// Reassembler collects GELF chunks into complete payloads. It is not safe for
// concurrent use: each instance is owned by a single goroutine.
type Reassembler struct {
	ttl        time.Duration
	maxPending int
	pending    map[string]*partial
	stats      Stats
}

func NewReassembler(ttl time.Duration, maxPending int) *Reassembler {
	return &Reassembler{
		ttl:        ttl,
		maxPending: maxPending,
		pending:    make(map[string]*partial),
	}
}

// Add stores a chunk. It returns the reassembled payload and true when c completes a message.
func (r *Reassembler) Add(c *gelfapi.Chunk, now time.Time) ([]byte, bool) {
	count, seq := int(c.SequenceCount), int(c.SequenceNum)

	if c.MessageId == "" || count < 1 || count > gelf.MaxChunks || seq < 0 || seq >= count {
		r.stats.Invalid++
		return nil, false
	}

	if count == 1 {
		return c.Payload, true
	}

	p, ok := r.pending[c.MessageId]
	if !ok {
		if len(r.pending) >= r.maxPending {
			r.stats.Rejected++
			return nil, false
		}
		p = &partial{parts: make([][]byte, count), firstAt: now}
		r.pending[c.MessageId] = p
	}

	if len(p.parts) != count {
		// the sender disagrees with itself about the message size: drop the whole message
		delete(r.pending, c.MessageId)
		r.stats.Invalid++
		return nil, false
	}

	if p.parts[seq] != nil {
		r.stats.Duplicates++
		return nil, false
	}

	// a zero-length payload still has to mark the slot as received
	part := c.Payload
	if part == nil {
		part = []byte{}
	}
	p.parts[seq] = part
	p.received++

	if p.received < count {
		return nil, false
	}

	delete(r.pending, c.MessageId)

	total := 0
	for _, part := range p.parts {
		total += len(part)
	}

	payload := make([]byte, 0, total)
	for _, part := range p.parts {
		payload = append(payload, part...)
	}

	return payload, true
}

// Expire drops incomplete messages older than the TTL and returns how many were dropped.
func (r *Reassembler) Expire(now time.Time) int {
	n := 0
	for id, p := range r.pending {
		if now.Sub(p.firstAt) >= r.ttl {
			delete(r.pending, id)
			n++
		}
	}

	r.stats.Expired += uint64(n)

	return n
}

// Pending returns the number of incomplete messages currently held.
func (r *Reassembler) Pending() int { return len(r.pending) }

// TakeStats returns the discard counters and resets them.
func (r *Reassembler) TakeStats() Stats {
	s := r.stats
	r.stats = Stats{}
	return s
}
