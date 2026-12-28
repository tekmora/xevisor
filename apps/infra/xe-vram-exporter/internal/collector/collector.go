// Package collector reads Intel Arc/xe GPU VRAM accounting from the read-only
// cgroup-v2 dmem controller and exposes it as Prometheus gauges. It reuses the
// tested region parser from xe-dmem-nri (drm/<BDF>/<region> <value>, stolen-skip
// and the dmem.max "max" sentinel) rather than reimplementing it.
package collector

import (
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/tekmora/xevisor/apps/infra/xe-dmem-nri/device"
)

// PodResolver maps a pod UID (canonical dashed form) to its namespace and name.
type PodResolver interface {
	Lookup(uid string) (namespace, name string, ok bool)
}

// podUIDRe extracts the pod UID from a cgroup directory basename in either the
// systemd form (kubepods-besteffort-pod<uid>.slice, underscores) or the cgroupfs
// form (pod<uid>, dashes).
var podUIDRe = regexp.MustCompile(
	`pod([0-9a-fA-F]{8}[-_][0-9a-fA-F]{4}[-_][0-9a-fA-F]{4}[-_][0-9a-fA-F]{4}[-_][0-9a-fA-F]{12})`,
)

// Collector builds fresh const metrics each scrape, so per-pod series for pods
// that have terminated drop automatically — a churning GPU node cannot grow
// unbounded cardinality.
type Collector struct {
	node       string
	cgroupRoot string
	kubepods   []string
	pods       PodResolver
	log        *slog.Logger

	up         prometheus.Gauge
	scrapeErrs prometheus.Counter

	capacityDesc  *prometheus.Desc
	usedDesc      *prometheus.Desc
	usedTotalDesc *prometheus.Desc
	maxDesc       *prometheus.Desc
}

// New builds a Collector rooted at a read-only host cgroup-v2 mount. A nil pods
// resolver is tolerated (per-pod series then carry the raw UID as the pod label).
func New(node, cgroupRoot string, pods PodResolver, log *slog.Logger) *Collector {
	return &Collector{
		node:       node,
		cgroupRoot: cgroupRoot,
		// systemd (kubepods.slice) and cgroupfs (kubepods) driver layouts.
		kubepods: []string{"kubepods.slice", "kubepods"},
		pods:     pods,
		log:      log,
		up: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "xe_vram_exporter_up",
			Help: "1 when the last scrape read the root cgroup dmem.capacity (dmem controller present and mounted).",
		}),
		scrapeErrs: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "xe_vram_exporter_scrape_errors_total",
			Help: "Count of per-file dmem read errors; one bad cgroup never aborts the scrape.",
		}),
		capacityDesc: prometheus.NewDesc(
			"xe_vram_capacity_bytes",
			"Total VRAM capacity of a card region from the root cgroup dmem.capacity.",
			[]string{"node", "card", "bdf"}, nil,
		),
		usedDesc: prometheus.NewDesc(
			"xe_vram_used_bytes",
			"VRAM bytes charged to a pod's cgroup (dmem.current); only pods with nonzero usage are emitted.",
			[]string{"node", "card", "bdf", "namespace", "pod"}, nil,
		),
		usedTotalDesc: prometheus.NewDesc(
			"xe_vram_used_total_bytes",
			"Total VRAM bytes in use on a card region from the root cgroup dmem.current (all cgroups).",
			[]string{"node", "card", "bdf"}, nil,
		),
		maxDesc: prometheus.NewDesc(
			"xe_vram_max_bytes",
			"VRAM ceiling (dmem.max) on a pod's cgroup; uncapped cgroups (value 'max') emit no series.",
			[]string{"node", "card", "bdf", "namespace", "pod"}, nil,
		),
	}
}

// Describe implements prometheus.Collector.
func (c *Collector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.capacityDesc
	ch <- c.usedDesc
	ch <- c.usedTotalDesc
	ch <- c.maxDesc
	c.up.Describe(ch)
	c.scrapeErrs.Describe(ch)
}

// Collect implements prometheus.Collector.
func (c *Collector) Collect(ch chan<- prometheus.Metric) {
	c.collectVRAM(ch)
	c.up.Collect(ch)
	c.scrapeErrs.Collect(ch)
}

func (c *Collector) collectVRAM(ch chan<- prometheus.Metric) {
	// Per-card capacity from the root cgroup dmem.capacity. If this fails the
	// dmem controller or the mount is broken: mark down and stop.
	caps, err := device.ParseRegionFile(filepath.Join(c.cgroupRoot, "dmem.capacity"))
	if err != nil {
		c.scrapeErr("dmem.capacity", err)
		c.up.Set(0)
		return
	}
	c.up.Set(1)
	for _, v := range caps {
		if bdf, card, ok := splitRegion(v.Key); ok && !v.Unlimited {
			ch <- prometheus.MustNewConstMetric(c.capacityDesc, prometheus.GaugeValue, float64(v.Bytes), c.node, card, bdf)
		}
	}

	// Per-card total used from the root cgroup dmem.current — the hierarchical
	// sum across every cgroup. This needs no pod mapping and is the load-bearing
	// signal for co-residency/swap arbitration; it is emitted independently of
	// per-pod resolution below.
	if cur, err := device.ParseRegionFile(filepath.Join(c.cgroupRoot, "dmem.current")); err != nil {
		c.scrapeErr("dmem.current", err)
	} else {
		for _, v := range cur {
			if bdf, card, ok := splitRegion(v.Key); ok && !v.Unlimited {
				ch <- prometheus.MustNewConstMetric(c.usedTotalDesc, prometheus.GaugeValue, float64(v.Bytes), c.node, card, bdf)
			}
		}
	}

	c.collectPods(ch)
}

// collectPods walks the kubepods cgroup subtree and emits per-pod used/max.
func (c *Collector) collectPods(ch chan<- prometheus.Metric) {
	for _, root := range c.kubepods {
		base := filepath.Join(c.cgroupRoot, root)
		if _, err := os.Stat(base); err != nil {
			continue
		}
		_ = filepath.WalkDir(base, func(path string, d fs.DirEntry, err error) error {
			if err != nil || !d.IsDir() {
				return nil //nolint:nilerr // an unreadable dir is skipped, never fatal
			}
			uid, ok := podUID(d.Name())
			if !ok {
				return nil
			}
			c.collectPodDir(ch, path, uid)
			// Pod usage is hierarchical; the container scopes below are already
			// summed into the pod slice, so skip them.
			return filepath.SkipDir
		})
	}
}

func (c *Collector) collectPodDir(ch chan<- prometheus.Metric, dir, uid string) {
	ns, pod := "", uid
	if c.pods != nil {
		if n, p, ok := c.pods.Lookup(uid); ok {
			ns, pod = n, p
		}
	}

	// Zero-usage cgroups are skipped: once dmem is enabled down to pods every
	// non-GPU pod would otherwise emit a 0-byte series.
	if cur, err := device.ParseRegionFile(filepath.Join(dir, "dmem.current")); err == nil {
		for _, v := range cur {
			if bdf, card, ok := splitRegion(v.Key); ok && !v.Unlimited && v.Bytes > 0 {
				ch <- prometheus.MustNewConstMetric(c.usedDesc, prometheus.GaugeValue, float64(v.Bytes), c.node, card, bdf, ns, pod)
			}
		}
	}

	if mx, err := device.ParseRegionFile(filepath.Join(dir, "dmem.max")); err == nil {
		for _, v := range mx {
			if bdf, card, ok := splitRegion(v.Key); ok && !v.Unlimited {
				ch <- prometheus.MustNewConstMetric(c.maxDesc, prometheus.GaugeValue, float64(v.Bytes), c.node, card, bdf, ns, pod)
			}
		}
	}
}

func (c *Collector) scrapeErr(file string, err error) {
	c.scrapeErrs.Inc()
	if c.log != nil {
		c.log.Warn("dmem scrape error", "file", file, "err", err)
	}
}

// splitRegion decomposes a "drm/<bdf>/<region>" key into its BDF and region.
func splitRegion(key string) (bdf, region string, ok bool) {
	parts := strings.Split(key, "/")
	if len(parts) != 3 || parts[0] != "drm" {
		return "", "", false
	}
	return parts[1], parts[2], true
}

// podUID returns the canonical dashed pod UID embedded in a cgroup basename.
func podUID(name string) (string, bool) {
	m := podUIDRe.FindStringSubmatch(name)
	if m == nil {
		return "", false
	}
	return strings.ReplaceAll(m[1], "_", "-"), true
}
