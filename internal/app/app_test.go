// Copyright 2026 Tomasz Sobczak <ictslabs@gmail.com>
// SPDX-License-Identifier: AGPL-3.0-only

package app

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/grafana/dskit/services"
	"github.com/tomsobpl/badili/internal/cluster"
	"github.com/tomsobpl/badili/internal/config"
)

func TestParseTargets(t *testing.T) {
	tests := []struct {
		in      string
		want    []string
		wantErr bool
	}{
		{in: "all", want: []string{"all"}},
		{in: "listener, processor", want: []string{"listener", "processor"}},
		{in: "exporter,exporter", want: []string{"exporter"}},
		{in: "", wantErr: true},
		{in: " , ", wantErr: true},
		{in: "listener,bogus", wantErr: true},
	}

	for _, tt := range tests {
		got, err := ParseTargets(tt.in)
		if (err != nil) != tt.wantErr {
			t.Fatalf("ParseTargets(%q) err = %v, wantErr %v", tt.in, err, tt.wantErr)
		}
		if !tt.wantErr && !reflect.DeepEqual(got, tt.want) {
			t.Errorf("ParseTargets(%q) = %v, want %v", tt.in, got, tt.want)
		}
	}
}

func TestTargets(t *testing.T) {
	want := []string{"all", "exporter", "listener", "processor"}
	if got := Targets(); !reflect.DeepEqual(got, want) {
		t.Errorf("Targets() = %v, want %v", got, want)
	}
}

// fakeService runs until stopped and records its lifecycle.
func fakeService(name string, started, stopped *atomic.Int32, startErr, runErr error) services.Service {
	return services.NewBasicService(
		func(context.Context) error { started.Add(1); return startErr },
		func(ctx context.Context) error {
			if runErr != nil {
				return runErr
			}
			<-ctx.Done()
			return nil
		},
		func(error) error { stopped.Add(1); return nil },
	).WithName(name)
}

func fakeFactories(started, stopped *atomic.Int32) factories {
	mk := func(name string) func(*config.Config, *cluster.Cluster) (services.Service, error) {
		return func(*config.Config, *cluster.Cluster) (services.Service, error) {
			return fakeService(name, started, stopped, nil, nil), nil
		}
	}
	return factories{listener: mk("listener"), processor: mk("processor"), exporter: mk("exporter")}
}

func TestStandaloneTargetsInitOnlyThemselves(t *testing.T) {
	var started, stopped atomic.Int32
	mm, err := newModuleManager(&config.Config{}, fakeFactories(&started, &stopped))
	if err != nil {
		t.Fatal(err)
	}

	for _, target := range []string{TargetListener, TargetProcessor, TargetExporter} {
		svcs, err := mm.InitModuleServices(target)
		if err != nil {
			t.Fatal(err)
		}
		if len(svcs) != 1 || svcs[target] == nil {
			t.Errorf("target %s initialised %d services, want only itself", target, len(svcs))
		}
	}

	svcs, err := mm.InitModuleServices(TargetAll)
	if err != nil {
		t.Fatal(err)
	}
	if len(svcs) != 3 {
		t.Errorf("target all initialised %d services, want 3", len(svcs))
	}
}

func TestRunStopsAllServicesOnCancel(t *testing.T) {
	var started, stopped atomic.Int32
	mm, err := newModuleManager(&config.Config{}, fakeFactories(&started, &stopped))
	if err != nil {
		t.Fatal(err)
	}
	svcs, err := mm.InitModuleServices(TargetAll)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- runServices(ctx, svcs) }()

	deadline := time.Now().Add(2 * time.Second)
	for started.Load() < 3 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Run returned %v, want nil on graceful stop", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after cancel")
	}

	if started.Load() != 3 || stopped.Load() != 3 {
		t.Errorf("started=%d stopped=%d, want 3/3", started.Load(), stopped.Load())
	}
}

func TestRunReturnsFailureAndStopsOthers(t *testing.T) {
	var started, stopped atomic.Int32
	boom := errors.New("boom")

	f := fakeFactories(&started, &stopped)
	f.exporter = func(*config.Config, *cluster.Cluster) (services.Service, error) {
		return fakeService("exporter", &started, &stopped, boom, nil), nil
	}

	mm, err := newModuleManager(&config.Config{}, f)
	if err != nil {
		t.Fatal(err)
	}
	svcs, err := mm.InitModuleServices(TargetAll)
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() { done <- runServices(context.Background(), svcs) }()

	select {
	case err := <-done:
		if !errors.Is(err, boom) {
			t.Errorf("Run returned %v, want error wrapping boom", err)
		}
		if err != nil && !strings.Contains(err.Error(), "service exporter failed") {
			t.Errorf("error %q should name the failed module", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after a service failed")
	}
}
