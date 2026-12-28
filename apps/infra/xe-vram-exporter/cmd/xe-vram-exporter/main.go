// Command xe-vram-exporter is a read-only Prometheus exporter for Intel Arc/xe
// GPU VRAM, sourced from the kernel cgroup-v2 dmem controller. One DaemonSet pod
// per GPU node reads the host cgroup mount; it never mutates anything.
package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/tekmora/xevisor/apps/infra/xe-vram-exporter/internal/collector"
	"github.com/tekmora/xevisor/apps/infra/xe-vram-exporter/internal/podmap"
)

func main() {
	var (
		metricsAddr = flag.String("metrics-address", ":9102", "metrics/health listen address")
		cgroupRoot  = flag.String("cgroup-root", "/host-cgroup", "read-only host cgroup2 mount")
		podMapping  = flag.Bool("pod-mapping", true, "resolve pod UID->namespace/pod via a node-scoped pod informer")
		syncTimeout = flag.Duration("informer-sync-timeout", 30*time.Second, "max wait for the pod informer cache to sync")
	)
	flag.Parse()

	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	node := os.Getenv("NODE_NAME")
	if node == "" {
		log.Warn("NODE_NAME is empty; the node label will be blank (set it via the downward API)")
	}

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	// Card totals never depend on pod mapping; the informer only enriches the
	// per-pod series and is a bonus. Any failure degrades to raw-UID labels.
	var resolver collector.PodResolver = podmap.Noop{}
	if *podMapping {
		resolver = startPodInformer(ctx, node, *syncTimeout, log)
	}

	reg := prometheus.NewRegistry()
	reg.MustRegister(collector.New(node, *cgroupRoot, resolver, log))

	srv := metricsServer(*metricsAddr, reg)
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("metrics server stopped", "err", err)
		}
	}()
	log.Info("xe-vram-exporter started", "node", node, "cgroupRoot", *cgroupRoot, "metricsAddr", *metricsAddr, "podMapping", *podMapping)

	<-ctx.Done()
	shutdown, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	_ = srv.Shutdown(shutdown)
}

// startPodInformer returns a resolver backed by a node-scoped pod informer, or a
// Noop resolver if the in-cluster client cannot be built (per-pod labels then
// fall back to the raw UID; card totals are unaffected).
func startPodInformer(ctx context.Context, node string, timeout time.Duration, log *slog.Logger) collector.PodResolver {
	cfg, err := rest.InClusterConfig()
	if err != nil {
		log.Warn("no in-cluster config; per-pod labels degrade to UID", "err", err)
		return podmap.Noop{}
	}
	client, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		log.Warn("cannot build kube client; per-pod labels degrade to UID", "err", err)
		return podmap.Noop{}
	}
	inf, err := podmap.NewInformer(client, node)
	if err != nil {
		log.Warn("cannot build pod informer; per-pod labels degrade to UID", "err", err)
		return podmap.Noop{}
	}
	// syncCtx bounds ONLY the initial cache sync; the watch itself must run for
	// the process lifetime (ctx), or `defer cancel()` stops it the moment this
	// function returns and the UID index never sees another pod.
	syncCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := inf.Start(ctx, syncCtx); err != nil {
		log.Warn("pod informer cache did not sync in time; per-pod labels degrade to UID until it catches up", "err", err)
	}
	return inf
}

// metricsServer exposes /metrics plus process liveness/readiness. Health is
// deliberately independent of dmem state: a transient cgroup read error must not
// turn into a CrashLoopBackOff.
func metricsServer(addr string, reg *prometheus.Registry) *http.Server {
	mux := http.NewServeMux()
	mux.Handle("/metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{}))
	ok := func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }
	mux.HandleFunc("/livez", ok)
	mux.HandleFunc("/readyz", ok)
	return &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
}
