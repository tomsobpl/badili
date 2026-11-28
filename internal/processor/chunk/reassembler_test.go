// Copyright 2026 Tomasz Sobczak <ictslabs@gmail.com>
// SPDX-License-Identifier: AGPL-3.0-only

package chunk

import (
	"testing"
	"time"

	"github.com/tomsobpl/badili/api/gelfapi/v1"
)

func ck(id string, seq, count int32, payload string) *gelfapi.Chunk {
	return &gelfapi.Chunk{MessageId: id, SequenceNum: seq, SequenceCount: count, Payload: []byte(payload)}
}

func TestReassembleOutOfOrder(t *testing.T) {
	r := NewReassembler(time.Second, 10)
	now := time.Now()

	for _, c := range []*gelfapi.Chunk{ck("m", 2, 3, "C"), ck("m", 0, 3, "A")} {
		if _, done := r.Add(c, now); done {
			t.Fatal("completed too early")
		}
	}

	got, done := r.Add(ck("m", 1, 3, "B"), now)
	if !done || string(got) != "ABC" {
		t.Fatalf("got %q done=%v, want ABC", got, done)
	}
	if r.Pending() != 0 {
		t.Errorf("pending = %d, want 0 after completion", r.Pending())
	}
}

func TestSingleChunkMessage(t *testing.T) {
	r := NewReassembler(time.Second, 10)
	got, done := r.Add(ck("m", 0, 1, "X"), time.Now())
	if !done || string(got) != "X" || r.Pending() != 0 {
		t.Fatalf("got %q done=%v pending=%d", got, done, r.Pending())
	}
}

func TestInterleavedMessages(t *testing.T) {
	r := NewReassembler(time.Second, 10)
	now := time.Now()

	r.Add(ck("a", 0, 2, "a0"), now)
	r.Add(ck("b", 0, 2, "b0"), now)
	if got, done := r.Add(ck("b", 1, 2, "b1"), now); !done || string(got) != "b0b1" {
		t.Fatalf("b: got %q done=%v", got, done)
	}
	if got, done := r.Add(ck("a", 1, 2, "a1"), now); !done || string(got) != "a0a1" {
		t.Fatalf("a: got %q done=%v", got, done)
	}
}

func TestDuplicateChunkIgnored(t *testing.T) {
	r := NewReassembler(time.Second, 10)
	now := time.Now()

	r.Add(ck("m", 0, 2, "A"), now)
	r.Add(ck("m", 0, 2, "A"), now)

	if s := r.TakeStats(); s.Duplicates != 1 {
		t.Errorf("duplicates = %d, want 1", s.Duplicates)
	}
	if got, done := r.Add(ck("m", 1, 2, "B"), now); !done || string(got) != "AB" {
		t.Fatalf("got %q done=%v", got, done)
	}
}

func TestInvalidChunks(t *testing.T) {
	r := NewReassembler(time.Second, 10)
	now := time.Now()

	for _, c := range []*gelfapi.Chunk{
		ck("", 0, 2, "x"),
		ck("m", 0, 0, "x"),
		ck("m", 2, 2, "x"),
		ck("m", -1, 2, "x"),
		ck("m", 0, 129, "x"),
	} {
		if _, done := r.Add(c, now); done {
			t.Errorf("invalid chunk %+v completed a message", c)
		}
	}
	if s := r.TakeStats(); s.Invalid != 5 {
		t.Errorf("invalid = %d, want 5", s.Invalid)
	}

	// inconsistent sequence count for the same id drops the whole message
	r.Add(ck("m", 0, 2, "A"), now)
	r.Add(ck("m", 1, 3, "B"), now)
	if r.Pending() != 0 || r.TakeStats().Invalid != 1 {
		t.Error("expected inconsistent message to be dropped and counted")
	}
}

func TestExpire(t *testing.T) {
	r := NewReassembler(5*time.Second, 10)
	t0 := time.Now()

	r.Add(ck("old", 0, 2, "A"), t0)
	r.Add(ck("new", 0, 2, "A"), t0.Add(4*time.Second))

	if n := r.Expire(t0.Add(5 * time.Second)); n != 1 {
		t.Fatalf("expired %d, want 1", n)
	}
	if r.Pending() != 1 {
		t.Errorf("pending = %d, want 1", r.Pending())
	}
	if s := r.TakeStats(); s.Expired != 1 {
		t.Errorf("stats expired = %d, want 1", s.Expired)
	}
	if !r.TakeStats().isZero() {
		t.Error("TakeStats must reset counters")
	}

	// a late chunk of an expired message starts a new (never completing) entry, not a completion
	if _, done := r.Add(ck("old", 1, 2, "B"), t0.Add(6*time.Second)); done {
		t.Error("late chunk must not complete an expired message")
	}
}

func TestMaxPendingRejectsNewMessages(t *testing.T) {
	r := NewReassembler(time.Second, 2)
	now := time.Now()

	r.Add(ck("a", 0, 2, "x"), now)
	r.Add(ck("b", 0, 2, "x"), now)
	r.Add(ck("c", 0, 2, "x"), now)

	if r.Pending() != 2 || r.TakeStats().Rejected != 1 {
		t.Errorf("pending=%d, want 2 with 1 rejected", r.Pending())
	}

	// existing messages can still complete when the limit is reached
	if _, done := r.Add(ck("a", 1, 2, "y"), now); !done {
		t.Error("existing message must still complete")
	}
}
