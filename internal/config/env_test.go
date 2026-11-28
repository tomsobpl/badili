// Copyright 2026 Tomasz Sobczak <ictslabs@gmail.com>
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"context"
	"testing"
)

// The deployment examples configure Badili only through these variables.
func TestDeploymentEnvVarsReachConfig(t *testing.T) {
	t.Chdir(t.TempDir()) // no config.yaml

	for k, v := range map[string]string{
		"BADILI_TARGET":                         "processor",
		"BADILI_PROCESSOR_BIND_ADDRESS":         "0.0.0.0",
		"BADILI_PROCESSOR_EXPORTER_ADDRESS":     "exporter:50051",
		"BADILI_LISTENER_UPSTREAM_ADDRESS":      "exporter:50051",
		"BADILI_EXPORTER_BIND_ADDRESS":          "0.0.0.0",
		"BADILI_RING_STORE":                     "memberlist",
		"BADILI_RING_INSTANCE_ID":               "pod-1",
		"BADILI_RING_INSTANCE_ADDR":             "10.0.0.5:50052",
		"BADILI_RING_MEMBERLIST_JOIN_MEMBERS":   "dns+gossip:7946",
		"BADILI_RING_MEMBERLIST_ADVERTISE_ADDR": "10.0.0.5",
		"BADILI_RING_HEARTBEAT_PERIOD":          "2s",
		"BADILI_RING_LEAVE_DELAY":               "3s",
	} {
		t.Setenv(k, v)
	}

	cfg, err := InitConfiguration(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	checks := map[string][2]string{
		"target":             {cfg.Target, "processor"},
		"processor bind":     {cfg.Processor.BindAddress, "0.0.0.0"},
		"processor exporter": {cfg.Processor.ExporterAddress, "exporter:50051"},
		"listener upstream":  {cfg.Listener.UpstreamAddress, "exporter:50051"},
		"exporter bind":      {cfg.Exporter.BindAddress, "0.0.0.0"},
		"ring store":         {cfg.Ring.Store, "memberlist"},
		"ring instance id":   {cfg.Ring.InstanceID, "pod-1"},
		"ring instance addr": {cfg.Ring.InstanceAddr, "10.0.0.5:50052"},
		"join members":       {cfg.Ring.Memberlist.JoinMembers, "dns+gossip:7946"},
		"advertise addr":     {cfg.Ring.Memberlist.AdvertiseAddr, "10.0.0.5"},
		"heartbeat period":   {cfg.Ring.HeartbeatPeriod.String(), "2s"},
		"leave delay":        {cfg.Ring.LeaveDelay.String(), "3s"},
	}
	for name, c := range checks {
		if c[0] != c[1] {
			t.Errorf("%s = %q, want %q", name, c[0], c[1])
		}
	}
}
