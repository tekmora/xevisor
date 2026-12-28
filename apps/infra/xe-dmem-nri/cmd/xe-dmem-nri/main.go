// Command xe-dmem-nri is a containerd NRI plugin that injects a per-container
// cgroup-v2 dmem.max for annotated Intel Arc (xe) GPU workloads.
package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/containerd/nri/pkg/stub"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/tekmora/xevisor/apps/infra/xe-dmem-nri/device"
	"github.com/tekmora/xevisor/apps/infra/xe-dmem-nri/internal/plugin"
	"github.com/tekmora/xevisor/apps/infra/xe-dmem-nri/internal/policy"
)

func main() {
	var (
		socket      = flag.String("nri-socket", "/var/run/nri/nri.sock", "containerd NRI socket")
		pluginName  = flag.String("plugin-name", "xe-dmem", "NRI plugin name")
		pluginIdx   = flag.String("plugin-index", "20", "NRI plugin invocation index")
		annotation  = flag.String("annotation", policy.Annotation, "pod annotation carrying the budget")
		metricsAddr = flag.String("metrics-address", ":8080", "metrics/health listen address")
		sysRoot     = flag.String("sys-root", "/host-sys", "read-only host /sys mount")
		cgroupRoot  = flag.String("cgroup-root", "/host-cgroup", "read-only host cgroup2 mount")
		retryDelay  = flag.Duration("reconnect-delay", 5*time.Second, "delay between NRI reconnect attempts")
	)
	flag.Parse()

	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))

	reg := prometheus.NewRegistry()
	metrics := plugin.NewMetrics(reg)
	metrics.SetReady(false)

	resolver := &device.Resolver{SysRoot: *sysRoot, CgroupRoot: *cgroupRoot}
	p := plugin.New(resolver, metrics, log)
	p.Annotation = *annotation

	var live atomic.Bool
	live.Store(true)

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	srv := metricsServer(*metricsAddr, reg, &live, metrics)
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("metrics server stopped", "err", err)
		}
	}()
	defer func() {
		shutdown, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		_ = srv.Shutdown(shutdown)
	}()

	// Report the capacities we can see at startup so a bad sysfs mount is
	// visible in metrics before any workload is annotated.
	if regions, err := resolver.Capacities(); err != nil {
		log.Warn("cannot read dmem.capacity", "err", err, "cgroupRoot", *cgroupRoot)
	} else {
		for _, r := range regions {
			log.Info("observed dmem region", "region", r.Key, "capacity", r.Capacity)
		}
	}

	run(ctx, log, metrics, p, *socket, *pluginName, *pluginIdx, *retryDelay)
}

// run keeps the NRI connection up. A dropped connection is not fatal: while
// the plugin is away containerd creates containers unmodified.
func run(
	ctx context.Context, log *slog.Logger, metrics *plugin.Metrics, p *plugin.Plugin,
	socket, name, idx string, retryDelay time.Duration,
) {
	for ctx.Err() == nil {
		s, err := stub.New(p,
			stub.WithSocketPath(socket),
			stub.WithPluginName(name),
			stub.WithPluginIdx(idx),
			stub.WithOnClose(func() { metrics.Disconnected() }),
		)
		if err != nil {
			log.Error("cannot create NRI stub", "err", err)
			if !sleep(ctx, retryDelay) {
				return
			}
			continue
		}

		metrics.SetReady(true)
		log.Info("connecting to NRI", "socket", socket, "name", name, "index", idx)
		err = s.Run(ctx)
		metrics.SetReady(false)
		if err != nil && ctx.Err() == nil {
			log.Error("NRI connection lost; containers are created unmodified until it returns", "err", err)
		}
		if !sleep(ctx, retryDelay) {
			return
		}
	}
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// metricsServer exposes /metrics plus liveness and readiness. Liveness is
// deliberately independent of the NRI connection: a containerd restart must
// not turn into a plugin CrashLoopBackOff.
func metricsServer(addr string, reg *prometheus.Registry, live *atomic.Bool, m *plugin.Metrics) *http.Server {
	mux := http.NewServeMux()
	mux.Handle("/metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{}))
	mux.HandleFunc("/livez", func(w http.ResponseWriter, _ *http.Request) {
		if !live.Load() {
			http.Error(w, "dead", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, _ *http.Request) {
		if !m.Ready() {
			http.Error(w, "not registered with NRI", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok"))
	})
	return &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
}
