// Command silo-plugin-upgrade-guard is a Silo plugin that holds back downloads
// that would replace a file while someone is watching it.
package main

import (
	"context"
	_ "embed"
	"errors"
	"log/slog"
	"os"
	"sync"
	"time"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/runtime"

	"github.com/Panda260/silo-plugin-upgrade-guard/internal/guard"
	"github.com/Panda260/silo-plugin-upgrade-guard/internal/instances"
	"github.com/Panda260/silo-plugin-upgrade-guard/internal/settings"
)

const (
	// interval is how often sessions and queues are compared. Playback events
	// start a run at once.
	interval = 15 * time.Second
	// runTimeout bounds one run, so a hanging service cannot stop the guard.
	runTimeout = 2 * time.Minute
	stateKey   = "guard"
)

var version string

//go:embed manifest.json
var manifestJSON []byte

var errStarting = errors.New("Silo is still starting the plugin, try again in a moment")

func siloURL(ctx context.Context) (string, error) {
	host := runtime.Host()
	if host == nil {
		return "", errStarting
	}
	info, err := host.GetHostInfo(ctx)
	if err != nil {
		return "", err
	}
	if info.InternalBaseURL == "" {
		return "", errors.New("Silo did not report its address")
	}
	return info.InternalBaseURL, nil
}

// hostStore is Silo's encrypted storage for this plugin.
type hostStore struct{}

func (hostStore) Read(ctx context.Context, key string) ([]byte, error) {
	host := runtime.Host()
	if host == nil {
		return nil, errStarting
	}
	data, _, err := host.ReadInstanceState(ctx, key)
	return data, err
}

func (hostStore) Update(ctx context.Context, key string, change func([]byte) ([]byte, error)) error {
	host := runtime.Host()
	if host == nil {
		return errStarting
	}
	return host.UpdateInstanceState(ctx, key, func(current []byte, _ bool) ([]byte, error) { return change(current) })
}

// guardStore keeps the guard's state there.
type guardStore struct{ hostStore }

func (s guardStore) Load(ctx context.Context) ([]byte, error) { return s.Read(ctx, stateKey) }

func (guardStore) Save(ctx context.Context, data []byte) error {
	host := runtime.Host()
	if host == nil {
		return errStarting
	}
	return host.WriteInstanceState(ctx, stateKey, data)
}

// app runs the guard. It also receives the playback events and the scheduled
// task, which both only ask for a run: the live sessions decide, so a lost or
// late event does no harm.
type app struct {
	pluginv1.UnimplementedEventConsumerServer
	pluginv1.UnimplementedScheduledTaskServer

	wake      chan struct{}
	log       *slog.Logger
	instances *instances.Server
	guard     *guard.Guard

	mu       sync.Mutex
	settings settings.Settings // nil until Silo sent the configuration
	changed  bool
}

func (a *app) poke() {
	select {
	case a.wake <- struct{}{}:
	default:
	}
}

func (a *app) HandleEvent(context.Context, *pluginv1.HandleEventRequest) (*pluginv1.HandleEventResponse, error) {
	a.poke()
	return &pluginv1.HandleEventResponse{}, nil
}

// Run exists so Silo starts the plugin after a restart even when nobody is
// watching; otherwise downloads held before the restart would stay paused.
func (a *app) Run(context.Context, *pluginv1.RunScheduledTaskRequest) (*pluginv1.RunScheduledTaskResponse, error) {
	a.poke()
	return &pluginv1.RunScheduledTaskResponse{}, nil
}

func (a *app) configure(_ context.Context, entries []*pluginv1.ConfigEntry) error {
	a.mu.Lock()
	a.settings = settings.From(entries)
	a.mu.Unlock()
	a.reload()
	return nil
}

// reload makes the next run read the settings and instances again.
func (a *app) reload() {
	a.mu.Lock()
	a.changed = true
	a.mu.Unlock()
	a.poke()
}

func (a *app) loop() {
	g := a.guard
	var (
		cfg       guard.Config
		ready     bool
		lastError string
	)
	run := func() error {
		ctx, cancel := context.WithTimeout(context.Background(), runTimeout)
		defer cancel()
		a.mu.Lock()
		current, changed := a.settings, a.changed
		a.changed = false
		a.mu.Unlock()
		if current == nil {
			return nil
		}
		if changed || !ready {
			ready = false
			address, err := siloURL(ctx)
			if err != nil {
				return err
			}
			list, err := a.instances.List(ctx)
			if err != nil {
				return err
			}
			var problems []settings.Problem
			cfg, problems = current.Build(address)
			for _, p := range problems {
				a.log.Warn("setting ignored", "section", p.Section, "field", p.Field, "problem", p.Message)
			}
			for _, i := range list {
				cfg.Arrs = append(cfg.Arrs, i.Client())
			}
			if cfg.Enabled && len(list) == 0 {
				a.log.Warn(settings.NoInstances)
			}
			ready = true
			g.Forget()
		}
		return g.Reconcile(ctx, cfg)
	}
	for {
		select {
		case <-a.wake:
		case <-time.After(interval):
		}
		// An outage repeats the same error every run; log it once.
		text := ""
		if err := run(); err != nil {
			text = err.Error()
		}
		if text != lastError && text != "" {
			a.log.Warn("upgrade guard run had problems", "error", text)
		} else if text == "" && lastError != "" {
			a.log.Info("upgrade guard works again")
		}
		lastError = text
	}
}

func main() {
	a := &app{wake: make(chan struct{}, 1), log: slog.New(slog.NewTextHandler(os.Stderr, nil))}
	a.guard = guard.New(guardStore{}, a.log)
	a.instances = instances.New(hostStore{}, a.reload, a.guard.Held,
		func(ctx context.Context, key string) error { return a.guard.Resume(ctx, key, a.poke) })
	count := func(ctx context.Context) (int, error) {
		list, err := a.instances.List(ctx)
		return len(list), err
	}
	go a.loop()
	runtime.ServeManifestWithOptions(manifestJSON, version,
		runtime.CapabilityServers{EventConsumer: a, ScheduledTask: a, HttpRoutes: a.instances},
		runtime.WithConfigure(a.configure),
		runtime.WithConfigurationChecks(settings.Checker{SiloURL: siloURL, Instances: count}))
}
