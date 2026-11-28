// Copyright 2026 Tomasz Sobczak <ictslabs@gmail.com>
// SPDX-License-Identifier: AGPL-3.0-only

// Package cluster lets listeners find the processor that owns a GELF message.
//
// All chunks of one message must reach the same processor, so processors
// register in a dskit hash ring and listeners route chunks by hash(message_id).
// Depending on ring.store the ring lives nowhere (static address), in this
// process (inmemory), or is replicated between processes by gossip (memberlist).
package cluster

import (
	"errors"
	"fmt"
	"hash/fnv"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/grafana/dskit/dns"
	"github.com/grafana/dskit/flagext"
	"github.com/grafana/dskit/kv"
	"github.com/grafana/dskit/kv/codec"
	"github.com/grafana/dskit/kv/memberlist"
	"github.com/grafana/dskit/netutil"
	"github.com/grafana/dskit/ring"
	"github.com/grafana/dskit/services"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/tomsobpl/badili/internal/config"
	"github.com/tomsobpl/badili/internal/logging"
)

// Values of ring.store.
const (
	StoreStatic     = "static"
	StoreInMemory   = "inmemory"
	StoreMemberlist = "memberlist"
)

const (
	ringName = "processor"
	ringKey  = "processor"
	kvPrefix = "badili/"
)

// ErrNoOwner is returned when no processor can currently own a message.
var ErrNoOwner = errors.New("cluster: no processor available")

// Cluster owns the shared ring plumbing: the KV store, the read-only ring used
// by listeners, and the registration of processors.
type Cluster struct {
	cfg    config.RingConfig
	static string
	logger logging.GoKitLogger
	reg    *prometheus.Registry

	kvCfg  kv.Config
	kvInit *memberlist.KVInitService // memberlist only
	ring   *ring.Ring                // set by RingService
	op     ring.Operation
}

// New validates the ring configuration. staticAddr is the processor address used when ring.store is static.
func New(cfg config.RingConfig, staticAddr string, logger logging.GoKitLogger) (*Cluster, error) {
	if cfg.Store == "" {
		cfg.Store = StoreStatic
	}

	c := &Cluster{
		cfg:    cfg,
		static: staticAddr,
		logger: logger,
		reg:    prometheus.NewRegistry(),
		op:     ring.NewOp([]ring.InstanceState{ring.ACTIVE}, nil),
	}

	switch cfg.Store {
	case StoreStatic:
	case StoreInMemory:
		// dskit's inmemory store is process-wide, so listener and processor in one process share it
		c.kvCfg = kv.Config{Store: "inmemory", Prefix: kvPrefix}
	case StoreMemberlist:
		if err := c.initMemberlist(); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("cluster: unknown ring.store %q (valid: %s, %s, %s)", cfg.Store, StoreStatic, StoreInMemory, StoreMemberlist)
	}

	return c, nil
}

func (c *Cluster) initMemberlist() error {
	var mcfg memberlist.KVConfig
	flagext.DefaultValues(&mcfg)

	ml := c.cfg.Memberlist
	mcfg.Codecs = []codec.Codec{ring.GetCodec()}
	mcfg.TCPTransport.BindAddrs = []string{ml.BindAddr}
	mcfg.TCPTransport.BindPort = ml.BindPort
	mcfg.AdvertiseAddr = ml.AdvertiseAddr
	mcfg.AdvertisePort = ml.AdvertisePort
	mcfg.JoinMembers = splitCSV(ml.JoinMembers)

	if len(mcfg.JoinMembers) == 0 {
		return errors.New("cluster: ring.memberlist.join_members must list at least one peer (a node may list itself)")
	}

	resolver := dns.NewProvider(dns.GolangResolverType, 100, c.logger, c.reg)
	c.kvInit = memberlist.NewKVInitService(&mcfg, c.logger, resolver, c.reg)
	c.kvCfg = kv.Config{
		Store:       "memberlist",
		Prefix:      kvPrefix,
		StoreConfig: kv.StoreConfig{MemberlistKV: c.kvInit.GetMemberlistKV},
	}

	return nil
}

// Static reports whether routing uses a fixed processor address instead of a ring.
func (c *Cluster) Static() bool { return c.cfg.Store == StoreStatic }

// KVService returns the gossip service for ring.store=memberlist, else nil.
func (c *Cluster) KVService() services.Service {
	if c.kvInit == nil {
		return nil
	}
	return c.kvInit
}

// RingService creates the read-only ring used by Owner and returns its service
// (nil for a static setup). Call it at most once.
func (c *Cluster) RingService() (services.Service, error) {
	if c.Static() {
		return nil, nil
	}

	store, err := kv.NewClient(c.kvCfg, ring.GetCodec(), kv.RegistererWithKVName(c.reg, ringName+"-ring"), c.logger)
	if err != nil {
		return nil, fmt.Errorf("cluster: create kv client: %w", err)
	}

	// ReplicationFactor 2 makes the ring return the owner plus the next instance, so
	// failoverStrategy can fall back to it; only the first healthy instance is ever used.
	r, err := ring.NewWithStoreClientAndStrategy(ring.Config{
		KVStore:           c.kvCfg,
		HeartbeatTimeout:  c.cfg.HeartbeatTimeout,
		ReplicationFactor: 2,
	}, ringName, ringKey, store, failoverStrategy{}, c.reg, c.logger)
	if err != nil {
		return nil, fmt.Errorf("cluster: create ring: %w", err)
	}

	c.ring = r

	return r, nil
}

// Owner returns the address of the processor that owns messageID.
func (c *Cluster) Owner(messageID string) (string, error) {
	if c.Static() {
		if c.static == "" {
			return "", ErrNoOwner
		}
		return c.static, nil
	}

	if c.ring == nil {
		return "", errors.New("cluster: ring is not initialised")
	}

	var (
		descs [2]ring.InstanceDesc
		hosts [2]string
	)

	set, err := c.ring.Get(hashKey(messageID), c.op, descs[:0], hosts[:0], nil)
	if err != nil || len(set.Instances) == 0 {
		return "", fmt.Errorf("%w: %v", ErrNoOwner, err)
	}

	return set.Instances[0].Addr, nil
}

// NewMember returns the service that keeps this processor registered in the
// ring while it runs (nil for a static setup). grpcAddr is the processor's
// bind address; the advertised address comes from ring.instance_addr or is derived from it.
func (c *Cluster) NewMember(bindAddr string, port int) (services.Service, error) {
	if c.Static() {
		return nil, nil
	}

	addr, err := c.advertiseAddr(bindAddr, port)
	if err != nil {
		return nil, err
	}

	id := c.cfg.InstanceID
	if id == "" {
		host, _ := os.Hostname()
		id = host + "-" + strconv.Itoa(port)
	}

	store, err := kv.NewClient(c.kvCfg, ring.GetCodec(), kv.RegistererWithKVName(c.reg, "processor-member"), c.logger)
	if err != nil {
		return nil, fmt.Errorf("cluster: create kv client: %w", err)
	}

	var delegate ring.BasicLifecyclerDelegate = ring.NewInstanceRegisterDelegate(ring.ACTIVE, c.cfg.NumTokens)
	delegate = ring.NewLeaveOnStoppingDelegate(delegate, c.logger)
	delegate = ring.NewAutoForgetDelegate(c.cfg.AutoForgetPeriod, delegate, c.logger)

	lc, err := ring.NewBasicLifecycler(ring.BasicLifecyclerConfig{
		ID:               id,
		Addr:             addr,
		HeartbeatPeriod:  c.cfg.HeartbeatPeriod,
		HeartbeatTimeout: c.cfg.HeartbeatTimeout,
		NumTokens:        c.cfg.NumTokens,
	}, ringName, ringKey, store, delegate, c.logger, c.reg)
	if err != nil {
		return nil, fmt.Errorf("cluster: create lifecycler: %w", err)
	}

	return lc, nil
}

// LeaveDelay is how long a stopping processor waits after leaving the ring.
func (c *Cluster) LeaveDelay() time.Duration { return c.cfg.LeaveDelay }

func (c *Cluster) advertiseAddr(bindAddr string, port int) (string, error) {
	if c.cfg.InstanceAddr != "" {
		return c.cfg.InstanceAddr, nil
	}

	host := bindAddr
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		names := netutil.PrivateNetworkInterfacesWithFallback([]string{"eth0", "en0"}, c.logger)

		detected, err := netutil.GetFirstAddressOf(names, c.logger, false)
		if err != nil {
			return "", fmt.Errorf("cluster: cannot detect an address to advertise (set ring.instance_addr): %w", err)
		}
		host = detected
	}

	return net.JoinHostPort(host, strconv.Itoa(port)), nil
}

// failoverStrategy picks the first healthy instance on the ring, starting at the
// key's owner. dskit's default strategy demands a quorum of live replicas, so with
// one owner an instance that stopped heartbeating would make its whole share of the
// keyspace unroutable until the ring forgets it. Here the next instance takes over
// instead, and ownership returns when the owner is healthy again.
type failoverStrategy struct{}

func (failoverStrategy) Filter(instances []ring.InstanceDesc, op ring.Operation, _ int, heartbeatTimeout time.Duration, _ bool) ([]ring.InstanceDesc, int, error) {
	now := time.Now()
	healthy := instances[:0:0]

	for _, in := range instances {
		if in.IsHealthy(op, heartbeatTimeout, now) {
			healthy = append(healthy, in)
		}
	}

	if len(healthy) == 0 {
		return nil, 0, errors.New("no healthy processor in the ring")
	}

	return healthy, len(healthy) - 1, nil
}

func (failoverStrategy) SupportsExpandedReplication() bool { return false }

func hashKey(s string) uint32 {
	h := fnv.New32a()
	_, _ = h.Write([]byte(s))
	return h.Sum32()
}

func splitCSV(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
