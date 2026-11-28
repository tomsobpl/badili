// Copyright 2026 Tomasz Sobczak <ictslabs@gmail.com>
// SPDX-License-Identifier: AGPL-3.0-only

package cluster

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"testing"
	"time"

	"github.com/grafana/dskit/ring"
	"github.com/grafana/dskit/services"
	"github.com/tomsobpl/badili/internal/config"
	"github.com/tomsobpl/badili/internal/logging"
)

func testRingConfig(store, id, addr string) config.RingConfig {
	return config.RingConfig{
		Store:            store,
		InstanceID:       id,
		InstanceAddr:     addr,
		NumTokens:        64,
		HeartbeatPeriod:  100 * time.Millisecond,
		HeartbeatTimeout: time.Second,
		AutoForgetPeriod: 30 * time.Second,
	}
}

func newCluster(t *testing.T, cfg config.RingConfig) *Cluster {
	t.Helper()

	c, err := New(cfg, "", logging.NewGoKitLogger(slog.Default()))
	if err != nil {
		t.Fatal(err)
	}

	return c
}

func start(t *testing.T, s services.Service) {
	t.Helper()

	if s == nil {
		return
	}

	// The parent context bounds the service's lifetime (cancelling it stops the
	// service), so it must outlive the test; only the wait gets a timeout.
	if err := s.StartAsync(context.Background()); err != nil {
		t.Fatalf("start %s: %v", services.DescribeService(s), err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := s.AwaitRunning(ctx); err != nil {
		t.Fatalf("await %s: %v", services.DescribeService(s), err)
	}
}

func stop(s services.Service) {
	if s != nil {
		_ = services.StopAndAwaitTerminated(context.Background(), s)
	}
}

// startMember registers a processor at addr in the ring of the given store.
func startMember(t *testing.T, cfg config.RingConfig) services.Service {
	t.Helper()

	c := newCluster(t, cfg)

	if kv := c.KVService(); kv != nil {
		start(t, kv)
		t.Cleanup(func() { stop(kv) })
	}

	host, port, err := net.SplitHostPort(cfg.InstanceAddr)
	if err != nil {
		t.Fatal(err)
	}
	var p int
	fmt.Sscanf(port, "%d", &p)

	m, err := c.NewMember(host, p)
	if err != nil {
		t.Fatal(err)
	}

	start(t, m)

	return m
}

// startRingClient returns a cluster whose Owner works once the ring is running.
func startRingClient(t *testing.T, cfg config.RingConfig) *Cluster {
	t.Helper()

	c := newCluster(t, cfg)

	if kv := c.KVService(); kv != nil {
		start(t, kv)
		t.Cleanup(func() { stop(kv) })
	}

	r, err := c.RingService()
	if err != nil {
		t.Fatal(err)
	}

	start(t, r)
	t.Cleanup(func() { stop(r) })

	return c
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()

	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func owners(c *Cluster, n int) map[string]string {
	out := make(map[string]string, n)
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("msg-%d", i)
		if addr, err := c.Owner(id); err == nil {
			out[id] = addr
		}
	}
	return out
}

func TestStaticOwner(t *testing.T) {
	c, err := New(config.RingConfig{Store: StoreStatic}, "10.0.0.1:50052", logging.NewGoKitLogger(slog.Default()))
	if err != nil {
		t.Fatal(err)
	}

	if addr, err := c.Owner("anything"); err != nil || addr != "10.0.0.1:50052" {
		t.Errorf("Owner = %q, %v; want the static address", addr, err)
	}

	empty, _ := New(config.RingConfig{}, "", logging.NewGoKitLogger(slog.Default()))
	if _, err := empty.Owner("x"); err == nil {
		t.Error("expected ErrNoOwner without a static address")
	}

	if m, _ := c.NewMember("127.0.0.1", 1); m != nil {
		t.Error("static mode must not register in a ring")
	}
}

func TestNewRejectsBadConfig(t *testing.T) {
	logger := logging.NewGoKitLogger(slog.Default())

	if _, err := New(config.RingConfig{Store: "consul"}, "", logger); err == nil {
		t.Error("expected error for unknown store")
	}

	if _, err := New(config.RingConfig{Store: StoreMemberlist}, "", logger); err == nil {
		t.Error("expected error for memberlist without join_members")
	}
}

func TestInMemoryRingRoutesConsistently(t *testing.T) {
	addrs := []string{"127.0.0.1:41001", "127.0.0.1:41002", "127.0.0.1:41003"}

	members := make([]services.Service, len(addrs))
	for i, a := range addrs {
		members[i] = startMember(t, testRingConfig(StoreInMemory, fmt.Sprintf("proc-%d", i), a))
	}
	t.Cleanup(func() {
		for _, m := range members {
			stop(m)
		}
	})

	client := startRingClient(t, testRingConfig(StoreInMemory, "client", ""))

	const n = 3000
	var before map[string]string
	waitFor(t, "all three processors in the ring", func() bool {
		before = owners(client, n)
		seen := map[string]bool{}
		for _, a := range before {
			seen[a] = true
		}
		return len(before) == n && len(seen) == 3
	})

	// the same id always maps to the same processor
	again := owners(client, n)
	for id, a := range before {
		if again[id] != a {
			t.Fatalf("%s moved from %s to %s without a ring change", id, a, again[id])
		}
	}

	// reasonably even spread (64 tokens each): none below a third of its fair share
	count := map[string]int{}
	for _, a := range before {
		count[a]++
	}
	for a, c := range count {
		if c < n/3/3 {
			t.Errorf("%s owns only %d of %d messages, spread is too uneven: %v", a, c, n, count)
		}
	}

	// one processor leaves: only its messages move, everything else stays
	leaving := addrs[1]
	stop(members[1])
	members[1] = nil

	var after map[string]string
	waitFor(t, "ring to drop the processor that left", func() bool {
		after = owners(client, n)
		for _, a := range after {
			if a == leaving {
				return false
			}
		}
		return len(after) == n
	})

	moved := 0
	for id, a := range before {
		switch {
		case a == leaving:
			moved++
		case after[id] != a:
			t.Errorf("%s moved from %s to %s although its owner stayed", id, a, after[id])
		}
	}
	if moved == 0 {
		t.Error("expected the departed processor to have owned some messages")
	}
}

func TestEmptyRingHasNoOwner(t *testing.T) {
	client := startRingClient(t, testRingConfig(StoreInMemory, "lonely-client", ""))

	// other tests clean up after themselves, so nothing should be registered
	waitFor(t, "an empty ring", func() bool {
		_, err := client.Owner("x")
		return err != nil
	})
}

func freePort(t *testing.T) int {
	t.Helper()

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	return l.Addr().(*net.TCPAddr).Port
}

func TestMemberlistGossipsRingBetweenNodes(t *testing.T) {
	if testing.Short() {
		t.Skip("gossip test takes a few seconds")
	}

	portA, portB := freePort(t), freePort(t)
	join := fmt.Sprintf("127.0.0.1:%d,127.0.0.1:%d", portA, portB)

	node := func(id string, port int, addr string) config.RingConfig {
		cfg := testRingConfig(StoreMemberlist, id, addr)
		cfg.Memberlist = config.MemberlistConfig{BindAddr: "127.0.0.1", BindPort: port, JoinMembers: join}
		return cfg
	}

	// node A hosts a processor; node B is a listener that only reads the ring
	member := startMember(t, node("proc-a", portA, "127.0.0.1:42001"))
	t.Cleanup(func() { stop(member) })

	client := startRingClient(t, node("listener-b", portB, ""))

	waitFor(t, "processor to be visible on the other node via gossip", func() bool {
		addr, err := client.Owner("some-message")
		return err == nil && addr == "127.0.0.1:42001"
	})

	// a second processor on node B's side joins; node B must see both
	member2 := startMember(t, testMemberlistSecond(t, join, freePort(t)))
	t.Cleanup(func() { stop(member2) })

	waitFor(t, "second processor to be visible", func() bool {
		seen := map[string]bool{}
		for _, a := range owners(client, 500) {
			seen[a] = true
		}
		return len(seen) == 2
	})
}

func testMemberlistSecond(t *testing.T, join string, port int) config.RingConfig {
	cfg := testRingConfig(StoreMemberlist, "proc-c", "127.0.0.1:42002")
	cfg.Memberlist = config.MemberlistConfig{BindAddr: "127.0.0.1", BindPort: port, JoinMembers: join}
	return cfg
}

func TestRingFailsOverFromUnhealthyInstance(t *testing.T) {
	addrs := []string{"127.0.0.1:43001", "127.0.0.1:43002"}
	for i, a := range addrs {
		m := startMember(t, testRingConfig(StoreInMemory, fmt.Sprintf("failover-%d", i), a))
		t.Cleanup(func() { stop(m) })
	}

	client := startRingClient(t, testRingConfig(StoreInMemory, "failover-client", ""))

	const n = 2000
	var healthyOnly map[string]string
	waitFor(t, "both processors in the ring", func() bool {
		healthyOnly = owners(client, n)
		seen := map[string]bool{}
		for _, a := range healthyOnly {
			seen[a] = true
		}
		return len(healthyOnly) == n && len(seen) == 2
	})

	// A crashed processor never unregisters: it stays in the ring with a stale heartbeat.
	ghost := "127.0.0.1:1"
	tokens := make([]uint32, 64)
	for i := range tokens {
		tokens[i] = uint32(i) * (1 << 26)
	}

	err := client.ring.KVClient.CAS(context.Background(), ringKey, func(in any) (any, bool, error) {
		desc := in.(*ring.Desc)
		desc.Ingesters["ghost"] = ring.InstanceDesc{
			Id: "ghost", Addr: ghost, State: ring.ACTIVE, Tokens: tokens,
			Timestamp: time.Now().Add(-time.Hour).Unix(),
		}
		return desc, true, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = client.ring.KVClient.CAS(context.Background(), ringKey, func(in any) (any, bool, error) {
			desc := in.(*ring.Desc)
			delete(desc.Ingesters, "ghost")
			return desc, true, nil
		})
	})

	// the ring must really contain the ghost, otherwise this test proves nothing
	waitFor(t, "ghost to appear in the ring", func() bool { return client.ring.InstancesCount() == 3 })

	// The ghost owns a large part of the keyspace. Walking past it must land every
	// message on the same live processor as a ring that never had the ghost, so
	// nothing is unroutable and nothing moves.
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("msg-%d", i)

		addr, err := client.Owner(id)
		if err != nil {
			t.Fatalf("%s is unroutable with an unhealthy instance in the ring: %v", id, err)
		}
		if addr == ghost {
			t.Fatalf("%s routed to the unhealthy instance", id)
		}
		if addr != healthyOnly[id] {
			t.Fatalf("%s moved from %s to %s because of an unhealthy instance", id, healthyOnly[id], addr)
		}
	}
}
