// Copyright 2026 Tomasz Sobczak <ictslabs@gmail.com>
// SPDX-License-Identifier: AGPL-3.0-only

// Package app selects and runs Badili components ("targets") inside one process.
// Components are grafana/dskit services; the targets are dskit modules.
package app

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"

	"github.com/grafana/dskit/modules"
	"github.com/grafana/dskit/services"
	"github.com/tomsobpl/badili/internal/cluster"
	"github.com/tomsobpl/badili/internal/config"
	exporter "github.com/tomsobpl/badili/internal/exporter/otlp"
	listener "github.com/tomsobpl/badili/internal/listener/udp"
	"github.com/tomsobpl/badili/internal/logging"
	processor "github.com/tomsobpl/badili/internal/processor/chunk"
)

// Component names accepted by the -target flag.
const (
	TargetAll       = "all"
	TargetListener  = "listener"
	TargetProcessor = "processor"
	TargetExporter  = "exporter"
)

// Hidden infrastructure modules: they only exist to be dependencies.
const (
	moduleMemberlistKV  = "memberlist-kv"
	moduleProcessorRing = "processor-ring"
)

// factories build the component services. Tests replace them with fakes.
type factories struct {
	listener, processor, exporter func(*config.Config, *cluster.Cluster) (services.Service, error)
}

func defaultFactories() factories {
	return factories{
		listener: func(c *config.Config, cl *cluster.Cluster) (services.Service, error) {
			// Without a ring there is one destination, so keep back-pressure; with a
			// ring, never let a dead processor block chunks for the others.
			router := cluster.NewChunkRouter(cl.Owner, cl.Static())
			return listener.New(c.Listener, router), nil
		},
		processor: func(c *config.Config, cl *cluster.Cluster) (services.Service, error) {
			member, err := cl.NewMember(c.Processor.BindAddress, c.Processor.Port)
			if err != nil {
				return nil, err
			}
			return processor.New(c.Processor, member, cl.LeaveDelay()), nil
		},
		exporter: func(c *config.Config, _ *cluster.Cluster) (services.Service, error) {
			return exporter.New(c.Exporter), nil
		},
	}
}

// newModuleManager registers the targets.
//
// Components talk to each other over gRPC, so a standalone "-target=listener"
// must not pull in the exporter; "all" only groups them. The only in-process
// dependencies are the ring plumbing: the listener needs the ring to find
// processors, the processor needs the gossip service to register in it.
func newModuleManager(cfg *config.Config, f factories) (*modules.Manager, error) {
	// cfg is nil only when listing targets, where no module is initialised
	var cl *cluster.Cluster
	if cfg != nil {
		var err error

		cl, err = cluster.New(cfg.Ring, cfg.Listener.ProcessorAddress, logging.NewGoKitLogger(slog.Default()))
		if err != nil {
			return nil, err
		}
	}

	mm := modules.NewManager(logging.NewGoKitLogger(slog.Default()))

	mm.RegisterModule(moduleMemberlistKV, func() (services.Service, error) { return cl.KVService(), nil }, modules.UserInvisibleModule)
	mm.RegisterModule(moduleProcessorRing, func() (services.Service, error) { return cl.RingService() }, modules.UserInvisibleModule)
	mm.RegisterModule(TargetListener, func() (services.Service, error) { return f.listener(cfg, cl) })
	mm.RegisterModule(TargetProcessor, func() (services.Service, error) { return f.processor(cfg, cl) })
	mm.RegisterModule(TargetExporter, func() (services.Service, error) { return f.exporter(cfg, cl) })
	mm.RegisterModule(TargetAll, nil)

	deps := map[string][]string{
		moduleProcessorRing: {moduleMemberlistKV},
		TargetListener:      {moduleProcessorRing},
		TargetProcessor:     {moduleMemberlistKV},
		TargetAll:           {TargetListener, TargetProcessor, TargetExporter},
	}
	for name, d := range deps {
		if err := mm.AddDependency(name, d...); err != nil {
			panic(fmt.Sprintf("app: register modules: %v", err)) // programming error: names are constants
		}
	}

	return mm, nil
}

// Targets returns the valid target names in sorted order.
func Targets() []string {
	mm, _ := newModuleManager(nil, defaultFactories()) // cannot fail without a config
	return mm.UserVisibleModuleNames()
}

// ParseTargets splits a comma-separated target list, trims, de-duplicates and validates it.
func ParseTargets(s string) ([]string, error) {
	mm, _ := newModuleManager(nil, defaultFactories()) // cannot fail without a config
	seen := map[string]bool{}
	var out []string

	for _, t := range strings.Split(s, ",") {
		t = strings.TrimSpace(t)
		if t == "" {
			continue
		}
		if !mm.IsModuleRegistered(t) || !mm.IsTargetableModule(t) {
			return nil, fmt.Errorf("app: parse targets: unknown target %q (valid: %s)", t, strings.Join(Targets(), ", "))
		}
		if !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}

	if len(out) == 0 {
		return nil, fmt.Errorf("app: parse targets: no target given (valid: %s)", strings.Join(Targets(), ", "))
	}

	return out, nil
}

// App runs the services selected by the targets.
type App struct {
	services map[string]services.Service
}

// New builds an App for the given targets, initialising their modules.
func New(cfg *config.Config, targets []string) (*App, error) {
	mm, err := newModuleManager(cfg, defaultFactories())
	if err != nil {
		return nil, fmt.Errorf("app: %w", err)
	}

	svcs, err := mm.InitModuleServices(targets...)
	if err != nil {
		return nil, fmt.Errorf("app: init modules: %w", err)
	}

	return &App{services: svcs}, nil
}

// Names returns the names of the services that will run, sorted.
func (a *App) Names() []string {
	names := make([]string, 0, len(a.services))
	for n := range a.services {
		names = append(names, n)
	}
	sort.Strings(names)

	return names
}

// Run starts all services and blocks until ctx is cancelled (graceful stop) or a
// service fails (all others are stopped, and the failure is returned).
func (a *App) Run(ctx context.Context) error {
	return runServices(ctx, a.services)
}

func runServices(ctx context.Context, svcs map[string]services.Service) error {
	list := make([]services.Service, 0, len(svcs))
	for _, s := range svcs {
		list = append(list, s)
	}

	manager, err := services.NewManager(list...)
	if err != nil {
		return fmt.Errorf("app: create service manager: %w", err)
	}

	failed := make(chan services.Service, len(list))
	stopped := make(chan struct{})

	manager.AddListener(services.NewManagerListener(
		nil,
		func() { close(stopped) },
		func(s services.Service) { failed <- s },
	))

	// Services stop only through StopAsync below, never by parent cancellation,
	// so shutdown order and draining stay under the manager's control.
	if err := manager.StartAsync(context.WithoutCancel(ctx)); err != nil {
		return fmt.Errorf("app: start services: %w", err)
	}

	var runErr error

	select {
	case <-ctx.Done():
		slog.InfoContext(ctx, "stopping services")
	case s := <-failed:
		runErr = fmt.Errorf("app: service %s failed: %w", serviceName(svcs, s), s.FailureCase())
	case <-stopped:
		// every service terminated without being asked to
		return fmt.Errorf("app: all services stopped unexpectedly")
	}

	manager.StopAsync()
	_ = manager.AwaitStopped(context.Background())

	return runErr
}

// serviceName returns the module name a service was registered under.
func serviceName(svcs map[string]services.Service, s services.Service) string {
	for name, candidate := range svcs {
		if candidate == s {
			return name
		}
	}

	return services.DescribeService(s)
}
