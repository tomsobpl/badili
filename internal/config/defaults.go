// Copyright 2026 Tomasz Sobczak <ictslabs@gmail.com>
// SPDX-License-Identifier: AGPL-3.0-only

package config

import "time"

const (
	TargetDefault string = "all"

	ExporterBindAddressDefault  string = "127.0.0.1"
	ExporterOTLPEndpointDefault string = "localhost:4317"
	ExporterOTLPInsecureDefault bool   = false
	ExporterOTLPHeadersDefault  string = ""
	ExporterPortDefault         int    = 50051
	ExporterTypeDefault         string = "otlpgrpc"
	ExporterWorkersCountDefault int    = 3

	ListenerUpstreamAddressDefault string = "127.0.0.1:50051"
	ListenerPortDefault            int    = 12201
	ListenerTypeDefault            string = "udp"
	ListenerWorkersCountDefault    int    = 3

	ListenerProcessorAddressDefault string = "127.0.0.1:50052"

	ProcessorBindAddressDefault        string        = "127.0.0.1"
	ProcessorPortDefault               int           = 50052
	ProcessorExporterAddressDefault    string        = "127.0.0.1:50051"
	ProcessorWorkersCountDefault       int           = 3
	ProcessorReassemblyTTLDefault      time.Duration = 5 * time.Second
	ProcessorMaxPendingMessagesDefault int           = 10000

	TelemetryLogsEnabledDefault bool   = false
	TelemetryLogsLevelDefault   string = "warn"

	RingStoreDefault              string        = "static"
	RingNumTokensDefault          int           = 128
	RingHeartbeatPeriodDefault    time.Duration = 5 * time.Second
	RingHeartbeatTimeoutDefault   time.Duration = 15 * time.Second
	RingAutoForgetPeriodDefault   time.Duration = time.Minute
	RingLeaveDelayDefault         time.Duration = time.Second
	RingMemberlistBindAddrDefault string        = "0.0.0.0"
	RingMemberlistBindPortDefault int           = 7946
)
