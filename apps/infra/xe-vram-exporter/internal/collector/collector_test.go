package collector_test

import (
	"os"
	"path/filepath"
	"testing"

	dto "github.com/prometheus/client_model/go"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/tekmora/xevisor/apps/infra/xe-vram-exporter/internal/collector"
	"github.com/tekmora/xevisor/apps/infra/xe-vram-exporter/internal/podmap"
)

const (
	bdf    = "0000:01:00.0"
	region = "vram0"
	key    = "drm/" + bdf + "/" + region
	// systemd besteffort slice; UID uses underscores in the cgroup name.
	podUID  = "3f4a1b2c-0011-2233-4455-66778899aabb"
	podSarg = "kubepods-besteffort-pod3f4a1b2c_0011_2233_4455_66778899aabb.slice"
)

// writeCgroupTree lays out a fake host cgroup mount with a root dmem accounting
// set and one besteffort pod slice with a container scope underneath.
func writeCgroupTree(t *testing.T) string {
	t.Helper()
	root := t.TempDir()

	write := func(dir, file, content string) {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
		if err := os.WriteFile(filepath.Join(dir, file), []byte(content), 0o600); err != nil {
			t.Fatalf("write %s/%s: %v", dir, file, err)
		}
	}

	// The card includes 1 GiB outside the pod. Reading pod usage as the
	// card total must fail even when there is only one busy pod.
	write(root, "dmem.capacity", "drm/"+bdf+"/stolen0 268435456\n"+key+" 25757220864\n")
	write(root, "dmem.current", "drm/"+bdf+"/stolen0 1024\n"+key+" 21240590336\n")

	// One capped, in-use pod slice.
	podDir := filepath.Join(root, "kubepods.slice", "kubepods-besteffort.slice", podSarg)
	write(podDir, "dmem.current", key+" 20166848512\n")
	write(podDir, "dmem.max", key+" 21474836480\n")
	// Its container scope carries the same accounting; it must NOT double-count.
	ctrDir := filepath.Join(podDir, "cri-containerd-abc123.scope")
	write(ctrDir, "dmem.current", key+" 20166848512\n")
	write(ctrDir, "dmem.max", key+" 21474836480\n")

	// A second pod with zero usage and an uncapped dmem.max: no used/max series.
	idleUID := "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	idleDir := filepath.Join(root, "kubepods.slice", "kubepods-besteffort.slice",
		"kubepods-besteffort-pod"+underscore(idleUID)+".slice")
	write(idleDir, "dmem.current", key+" 0\n")
	write(idleDir, "dmem.max", key+" max\n")

	return root
}

func underscore(uid string) string {
	out := []rune(uid)
	for i, r := range out {
		if r == '-' {
			out[i] = '_'
		}
	}
	return string(out)
}

func gather(t *testing.T, c prometheus.Collector) map[string][]*dto.Metric {
	t.Helper()
	reg := prometheus.NewPedanticRegistry()
	reg.MustRegister(c)
	mfs, err := reg.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	out := map[string][]*dto.Metric{}
	for _, mf := range mfs {
		out[mf.GetName()] = mf.GetMetric()
	}
	return out
}

func find(metrics []*dto.Metric, want map[string]string) *dto.Metric {
	for _, m := range metrics {
		labels := map[string]string{}
		for _, l := range m.GetLabel() {
			labels[l.GetName()] = l.GetValue()
		}
		match := true
		for k, v := range want {
			if labels[k] != v {
				match = false
				break
			}
		}
		if match {
			return m
		}
	}
	return nil
}

func TestCollectResolvedPod(t *testing.T) {
	root := writeCgroupTree(t)
	pods := podmap.Static{podUID: {"ai", "llama-swap-0"}}
	c := collector.New("example-gpu-node-2", root, pods, nil)
	got := gather(t, c)

	// Capacity: stolen skipped, vram0 present.
	if m := find(got["xe_vram_capacity_bytes"], map[string]string{"card": region, "bdf": bdf, "node": "example-gpu-node-2"}); m == nil {
		t.Fatal("missing xe_vram_capacity_bytes for vram0")
	} else if v := m.GetGauge().GetValue(); v != 25757220864 {
		t.Fatalf("capacity = %v", v)
	}
	if find(got["xe_vram_capacity_bytes"], map[string]string{"card": "stolen0"}) != nil {
		t.Fatal("stolen region must not be emitted")
	}

	// Card total used from the root cgroup.
	if m := find(got["xe_vram_used_total_bytes"], map[string]string{"card": region, "bdf": bdf}); m == nil {
		t.Fatal("missing xe_vram_used_total_bytes")
	} else if v := m.GetGauge().GetValue(); v != 21240590336 {
		t.Fatalf("used_total = %v", v)
	}

	// Per-pod used, resolved to ns/pod, counted once (not doubled by the scope).
	used := got["xe_vram_used_bytes"]
	if len(used) != 1 {
		t.Fatalf("want exactly one used series, got %d", len(used))
	}
	if m := find(used, map[string]string{"namespace": "ai", "pod": "llama-swap-0", "card": region}); m == nil {
		t.Fatal("missing resolved per-pod used series")
	} else if v := m.GetGauge().GetValue(); v != 20166848512 {
		t.Fatalf("used = %v", v)
	}

	// Per-pod max only for the capped pod; the uncapped 'max' pod emits none.
	mx := got["xe_vram_max_bytes"]
	if len(mx) != 1 {
		t.Fatalf("want exactly one max series, got %d", len(mx))
	}
	if m := find(mx, map[string]string{"namespace": "ai", "pod": "llama-swap-0"}); m == nil || m.GetGauge().GetValue() != 21474836480 {
		t.Fatalf("max series wrong: %+v", m)
	}

	// up=1, no scrape errors.
	if v := got["xe_vram_exporter_up"][0].GetGauge().GetValue(); v != 1 {
		t.Fatalf("up = %v", v)
	}
	if v := got["xe_vram_exporter_scrape_errors_total"][0].GetCounter().GetValue(); v != 0 {
		t.Fatalf("scrape_errors = %v", v)
	}
}

// With no resolver match the per-pod series carries the raw UID as the pod label.
func TestCollectUnresolvedPodUsesUID(t *testing.T) {
	root := writeCgroupTree(t)
	c := collector.New("n1", root, podmap.Noop{}, nil)
	got := gather(t, c)
	if m := find(got["xe_vram_used_bytes"], map[string]string{"pod": podUID, "namespace": ""}); m == nil {
		t.Fatalf("expected raw-UID fallback label, series: %+v", got["xe_vram_used_bytes"])
	}
}

// A broken/missing cgroup mount marks the exporter down and counts one error,
// but never panics or aborts.
func TestCollectMissingCapacity(t *testing.T) {
	c := collector.New("n1", t.TempDir(), podmap.Noop{}, nil)
	got := gather(t, c)
	if v := got["xe_vram_exporter_up"][0].GetGauge().GetValue(); v != 0 {
		t.Fatalf("up = %v want 0", v)
	}
	if v := got["xe_vram_exporter_scrape_errors_total"][0].GetCounter().GetValue(); v < 1 {
		t.Fatalf("scrape_errors = %v want >=1", v)
	}
	if len(got["xe_vram_capacity_bytes"]) != 0 {
		t.Fatal("no capacity series expected on a broken mount")
	}
}
