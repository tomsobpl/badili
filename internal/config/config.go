// Copyright 2026 Tomasz Sobczak <ictslabs@gmail.com>
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/spf13/viper"
)

// OTLPConfig describes the OTLP/gRPC collector the exporter sends logs to.
type OTLPConfig struct {
	Endpoint string `mapstructure:"endpoint"` // host:port
	Insecure bool   `mapstructure:"insecure"` // plaintext gRPC instead of TLS
	Headers  string `mapstructure:"headers"`  // "key=value,key2=value2" (same format as OTEL_EXPORTER_OTLP_HEADERS)
}

type ExporterConfig struct {
	BindAddress  string     `mapstructure:"bind_address"`
	OTLP         OTLPConfig `mapstructure:"otlp"`
	Port         int        `mapstructure:"port"`
	Type         string     `mapstructure:"type"`
	WorkersCount int        `mapstructure:"workers_count"`
}

type ListenerConfig struct {
	// UpstreamAddress is the gRPC address (host:port, DNS names allowed) messages are forwarded to.
	UpstreamAddress string `mapstructure:"upstream_address"`
	// ProcessorAddress is the gRPC address GELF chunks are sent to. Empty drops chunked messages.
	ProcessorAddress string `mapstructure:"processor_address"`
	Port             int    `mapstructure:"port"`
	Type             string `mapstructure:"type"`
	WorkersCount     int    `mapstructure:"workers_count"`
}

type ProcessorConfig struct {
	BindAddress string `mapstructure:"bind_address"`
	Port        int    `mapstructure:"port"`
	// ExporterAddress is the gRPC address reassembled messages are forwarded to.
	ExporterAddress string `mapstructure:"exporter_address"`
	WorkersCount    int    `mapstructure:"workers_count"`
	// ReassemblyTTL is how long an incomplete chunked message is kept before it is dropped.
	ReassemblyTTL time.Duration `mapstructure:"reassembly_ttl"`
	// MaxPendingMessages bounds the number of incomplete messages held in memory (split across workers).
	MaxPendingMessages int `mapstructure:"max_pending_messages"`
}

// MemberlistConfig configures gossip-based discovery (ring.store = memberlist).
type MemberlistConfig struct {
	BindAddr      string `mapstructure:"bind_addr"`
	BindPort      int    `mapstructure:"bind_port"`
	AdvertiseAddr string `mapstructure:"advertise_addr"`
	AdvertisePort int    `mapstructure:"advertise_port"` // 0 = same as bind_port
	// JoinMembers is a comma-separated list of host:port gossip peers. Prefix a name with
	// "dns+" to resolve all its A records, e.g. "dns+badili-processor-headless:7946".
	JoinMembers string `mapstructure:"join_members"`
}

// RingConfig configures how listeners find processors.
//
//	static     – listeners send chunks to listener.processor_address; no ring (default)
//	inmemory   – ring shared inside one process (all-in-one, tests)
//	memberlist – ring replicated between processes by gossip (horizontal scaling)
type RingConfig struct {
	Store string `mapstructure:"store"`
	// InstanceID identifies this processor in the ring. Default: <hostname>-<processor.port>.
	InstanceID string `mapstructure:"instance_id"`
	// InstanceAddr is the host:port listeners dial to reach this processor. Default: processor
	// bind address, or the first private network interface address when binding to 0.0.0.0.
	InstanceAddr     string        `mapstructure:"instance_addr"`
	NumTokens        int           `mapstructure:"num_tokens"`
	HeartbeatPeriod  time.Duration `mapstructure:"heartbeat_period"`
	HeartbeatTimeout time.Duration `mapstructure:"heartbeat_timeout"`
	AutoForgetPeriod time.Duration `mapstructure:"auto_forget_period"`
	// LeaveDelay is how long a stopping processor stays up after leaving the ring, so listeners
	// stop routing to it before it drains.
	LeaveDelay time.Duration    `mapstructure:"leave_delay"`
	Memberlist MemberlistConfig `mapstructure:"memberlist"`
}

// TelemetryConfig controls Badili's own telemetry (not the GELF data it converts).
type TelemetryConfig struct {
	Logs TelemetryLogsConfig `mapstructure:"logs"`
}

// TelemetryLogsConfig exports Badili's own logs over OTLP, to exporter.otlp.*.
// Logs always go to stdout as well.
type TelemetryLogsConfig struct {
	Enabled bool `mapstructure:"enabled"`
	// Level is the minimum level exported: debug, info, warn or error.
	Level string `mapstructure:"level"`
}

type Config struct {
	// Target is a comma-separated list of components to run (all, listener, processor, exporter).
	Target    string          `mapstructure:"target"`
	Exporter  ExporterConfig  `mapstructure:"exporter"`
	Listener  ListenerConfig  `mapstructure:"listener"`
	Processor ProcessorConfig `mapstructure:"processor"`
	Ring      RingConfig      `mapstructure:"ring"`
	Telemetry TelemetryConfig `mapstructure:"telemetry"`
}

func load(ctx context.Context) (*Config, error) {
	var cfg Config
	v := viper.New()

	v.SetConfigName("config")
	v.SetConfigType("yaml")
	v.AddConfigPath(".")

	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
	v.SetEnvPrefix("BADILI")
	v.AutomaticEnv()

	v.SetDefault("target", TargetDefault)

	v.SetDefault("exporter.bind_address", ExporterBindAddressDefault)
	v.SetDefault("exporter.otlp.endpoint", ExporterOTLPEndpointDefault)
	v.SetDefault("exporter.otlp.insecure", ExporterOTLPInsecureDefault)
	v.SetDefault("exporter.otlp.headers", ExporterOTLPHeadersDefault)
	v.SetDefault("exporter.port", ExporterPortDefault)
	v.SetDefault("exporter.type", ExporterTypeDefault)
	v.SetDefault("exporter.workers_count", ExporterWorkersCountDefault)

	v.SetDefault("listener.upstream_address", ListenerUpstreamAddressDefault)
	v.SetDefault("listener.processor_address", ListenerProcessorAddressDefault)
	v.SetDefault("listener.port", ListenerPortDefault)
	v.SetDefault("listener.type", ListenerTypeDefault)
	v.SetDefault("listener.workers_count", ListenerWorkersCountDefault)

	v.SetDefault("processor.bind_address", ProcessorBindAddressDefault)
	v.SetDefault("processor.port", ProcessorPortDefault)
	v.SetDefault("processor.exporter_address", ProcessorExporterAddressDefault)
	v.SetDefault("processor.workers_count", ProcessorWorkersCountDefault)
	v.SetDefault("processor.reassembly_ttl", ProcessorReassemblyTTLDefault)
	v.SetDefault("processor.max_pending_messages", ProcessorMaxPendingMessagesDefault)

	v.SetDefault("ring.store", RingStoreDefault)
	v.SetDefault("ring.instance_id", "")
	v.SetDefault("ring.instance_addr", "")
	v.SetDefault("ring.num_tokens", RingNumTokensDefault)
	v.SetDefault("ring.heartbeat_period", RingHeartbeatPeriodDefault)
	v.SetDefault("ring.heartbeat_timeout", RingHeartbeatTimeoutDefault)
	v.SetDefault("ring.auto_forget_period", RingAutoForgetPeriodDefault)
	v.SetDefault("ring.leave_delay", RingLeaveDelayDefault)
	v.SetDefault("ring.memberlist.bind_addr", RingMemberlistBindAddrDefault)
	v.SetDefault("ring.memberlist.bind_port", RingMemberlistBindPortDefault)
	v.SetDefault("ring.memberlist.advertise_addr", "")
	v.SetDefault("ring.memberlist.advertise_port", 0)
	v.SetDefault("ring.memberlist.join_members", "")

	v.SetDefault("telemetry.logs.enabled", TelemetryLogsEnabledDefault)
	v.SetDefault("telemetry.logs.level", TelemetryLogsLevelDefault)

	if err := v.ReadInConfig(); err != nil {
		var configFileNotFoundError viper.ConfigFileNotFoundError
		if errors.As(err, &configFileNotFoundError) {
			slog.InfoContext(ctx, "config file not found, proceeding with defaults", "err", err)
		}
	}

	if err := v.Unmarshal(&cfg); err != nil {
		return nil, fmt.Errorf("unable to decode into struct: %w", err)
	}

	var level slog.Level
	if err := level.UnmarshalText([]byte(cfg.Telemetry.Logs.Level)); err != nil {
		return nil, fmt.Errorf("config: telemetry.logs.level %q: %w", cfg.Telemetry.Logs.Level, err)
	}

	return &cfg, nil
}

func InitConfiguration(ctx context.Context) (*Config, error) {
	cfg, err := load(ctx)

	if err != nil {
		return nil, err
	}

	return cfg, nil
}
