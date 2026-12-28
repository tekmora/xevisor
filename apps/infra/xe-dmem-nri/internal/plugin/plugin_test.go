package plugin_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/containerd/nri/pkg/api"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	"github.com/tekmora/xevisor/apps/infra/xe-dmem-nri/device"
	"github.com/tekmora/xevisor/apps/infra/xe-dmem-nri/internal/plugin"
)

const (
	region   = "drm/0000:03:00.0/vram0"
	capacity = uint64(12809404416)
	budget   = uint64(8589934592)
	annOK    = `{"version":1,"containers":{"inference":{"maxBytes":8589934592}}}`
)

type okResolver struct{}

func (okResolver) Resolve(int64, int64) (device.Region, error) {
	return device.Region{Key: region, Capacity: capacity}, nil
}

type errResolver struct{}

func (errResolver) Resolve(int64, int64) (device.Region, error) {
	return device.Region{}, errors.New("open /host-cgroup/dmem.capacity: no such file or directory")
}

type panicResolver struct{}

func (panicResolver) Resolve(int64, int64) (device.Region, error) {
	panic("synthetic resolver panic")
}

func newPlugin(t *testing.T, r plugin.RegionResolver) (*plugin.Plugin, *prometheus.Registry) {
	t.Helper()
	reg := prometheus.NewRegistry()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	return plugin.New(r, plugin.NewMetrics(reg), log), reg
}

func pod(ann map[string]string) *api.PodSandbox {
	return &api.PodSandbox{Name: "p", Namespace: "ai", Annotations: ann}
}

func gpuCtr(name string, devices ...*api.LinuxDevice) *api.Container {
	return &api.Container{
		Id:    "ctr-" + name,
		Name:  name,
		Linux: &api.LinuxContainer{Devices: devices},
	}
}

func renderD(minor int64) *api.LinuxDevice {
	return &api.LinuxDevice{Path: "/dev/dri/renderD128", Type: "c", Major: 226, Minor: minor}
}

// --- the safety contract -------------------------------------------------
//
// Every one of these must produce (nil adjustment, nil error): the container
// is created, unmodified. A non-nil error here fails container creation.

func TestFailOpen(t *testing.T) {
	cases := []struct {
		name     string
		resolver plugin.RegionResolver
		pod      *api.PodSandbox
		ctr      *api.Container
	}{
		{"no annotation at all", okResolver{}, pod(nil), gpuCtr("inference", renderD(128))},
		{"other annotations only", okResolver{}, pod(map[string]string{"foo": "bar"}), gpuCtr("inference", renderD(128))},
		{"malformed annotation", okResolver{},
			pod(map[string]string{"gpu.example.invalid/xe-dmem": "{not json"}), gpuCtr("inference", renderD(128))},
		{"wrong version", okResolver{},
			pod(map[string]string{"gpu.example.invalid/xe-dmem": `{"version":9,"containers":{"inference":{"maxBytes":8589934592}}}`}),
			gpuCtr("inference", renderD(128))},
		{"budget below floor", okResolver{},
			pod(map[string]string{"gpu.example.invalid/xe-dmem": `{"version":1,"containers":{"inference":{"maxBytes":1024}}}`}),
			gpuCtr("inference", renderD(128))},
		{"annotation names another container", okResolver{},
			pod(map[string]string{"gpu.example.invalid/xe-dmem": annOK}), gpuCtr("sidecar", renderD(128))},
		{"annotated but no GPU device", okResolver{},
			pod(map[string]string{"gpu.example.invalid/xe-dmem": annOK}), gpuCtr("inference")},
		{"annotated with a non-render DRM node", okResolver{},
			pod(map[string]string{"gpu.example.invalid/xe-dmem": annOK}),
			gpuCtr("inference", &api.LinuxDevice{Path: "/dev/dri/card0", Type: "c", Major: 226, Minor: 0})},
		{"two render nodes", okResolver{},
			pod(map[string]string{"gpu.example.invalid/xe-dmem": annOK}),
			gpuCtr("inference", renderD(128), renderD(129))},
		{"absent cgroup / unresolvable device", errResolver{},
			pod(map[string]string{"gpu.example.invalid/xe-dmem": annOK}), gpuCtr("inference", renderD(128))},
		{"budget larger than card capacity", okResolver{},
			pod(map[string]string{"gpu.example.invalid/xe-dmem": `{"version":1,"containers":{"inference":{"maxBytes":99999999999}}}`}),
			gpuCtr("inference", renderD(128))},
		{"panic inside the handler", panicResolver{},
			pod(map[string]string{"gpu.example.invalid/xe-dmem": annOK}), gpuCtr("inference", renderD(128))},
		{"nil pod", okResolver{}, nil, gpuCtr("inference", renderD(128))},
		{"nil container", okResolver{}, pod(map[string]string{"gpu.example.invalid/xe-dmem": annOK}), nil},
		{"nil linux section", okResolver{},
			pod(map[string]string{"gpu.example.invalid/xe-dmem": annOK}), &api.Container{Id: "x", Name: "inference"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, _ := newPlugin(t, tc.resolver)
			adj, upd, err := p.CreateContainer(context.Background(), tc.pod, tc.ctr)
			if err != nil {
				t.Fatalf("returned error %v — this would BLOCK container creation", err)
			}
			if adj != nil {
				t.Fatalf("returned adjustment %+v, want nil (container unmodified)", adj)
			}
			if upd != nil {
				t.Fatalf("returned updates %+v, want nil", upd)
			}
		})
	}
}

// The panic must be counted, not swallowed silently.
func TestPanicIsRecordedAsIgnored(t *testing.T) {
	p, reg := newPlugin(t, panicResolver{})
	if _, _, err := p.CreateContainer(context.Background(),
		pod(map[string]string{"gpu.example.invalid/xe-dmem": annOK}), gpuCtr("inference", renderD(128))); err != nil {
		t.Fatalf("panic must not surface as an error: %v", err)
	}
	if got := counter(t, reg, "ignored", "panic"); got != 1 {
		t.Fatalf("panic counter = %v, want 1", got)
	}
}

func TestOversizedBudgetIsRejectedNotClamped(t *testing.T) {
	p, reg := newPlugin(t, okResolver{})
	adj, _, err := p.CreateContainer(context.Background(),
		pod(map[string]string{"gpu.example.invalid/xe-dmem": `{"version":1,"containers":{"inference":{"maxBytes":99999999999}}}`}),
		gpuCtr("inference", renderD(128)))
	if err != nil || adj != nil {
		t.Fatalf("adj=%v err=%v; want no adjustment and no error", adj, err)
	}
	if got := counter(t, reg, "rejected", "exceeds_capacity"); got != 1 {
		t.Fatalf("rejected counter = %v, want 1", got)
	}
}

// --- the happy path ------------------------------------------------------

func TestApplyInjectsOnlyDmemMax(t *testing.T) {
	p, reg := newPlugin(t, okResolver{})
	adj, upd, err := p.CreateContainer(context.Background(),
		pod(map[string]string{"gpu.example.invalid/xe-dmem": annOK}), gpuCtr("inference", renderD(128)))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if adj == nil {
		t.Fatal("want an adjustment")
	}
	if upd != nil {
		t.Fatalf("must never update other containers, got %+v", upd)
	}

	unified := adj.GetLinux().GetResources().GetUnified()
	if len(unified) != 1 {
		t.Fatalf("unified = %v, want exactly one key", unified)
	}
	want := region + " 8589934592"
	if got := unified["dmem.max"]; got != want {
		t.Fatalf("dmem.max = %q, want %q", got, want)
	}

	assertNothingElseTouched(t, adj)

	if got := counter(t, reg, "applied", "ok"); got != 1 {
		t.Fatalf("applied counter = %v, want 1", got)
	}
}

// The adjustment is transactional: anything else set here would be applied to
// the container too. Nothing but the one unified key may be populated.
func assertNothingElseTouched(t *testing.T, adj *api.ContainerAdjustment) {
	t.Helper()
	if adj.GetAnnotations() != nil || adj.GetMounts() != nil || adj.GetEnv() != nil ||
		adj.GetHooks() != nil || adj.GetRlimits() != nil || adj.GetCDIDevices() != nil ||
		adj.GetArgs() != nil {
		t.Fatalf("adjustment touches non-resource fields: %+v", adj)
	}
	lx := adj.GetLinux()
	if lx.GetDevices() != nil || lx.GetCgroupsPath() != "" || lx.GetOomScoreAdj() != nil ||
		lx.GetIoPriority() != nil || lx.GetSeccompPolicy() != nil || lx.GetNamespaces() != nil ||
		lx.GetSysctl() != nil || lx.GetNetDevices() != nil || lx.GetScheduler() != nil ||
		lx.GetRdt() != nil {
		t.Fatalf("adjustment touches non-resource linux fields: %+v", lx)
	}
	res := lx.GetResources()
	if res.GetMemory() != nil || res.GetCpu() != nil || res.GetHugepageLimits() != nil ||
		res.GetBlockioClass() != nil || res.GetRdtClass() != nil || res.GetDevices() != nil ||
		res.GetPids() != nil {
		t.Fatalf("adjustment touches resources other than unified: %+v", res)
	}
}

func TestBudgetEqualToCapacityIsAccepted(t *testing.T) {
	p, _ := newPlugin(t, okResolver{})
	adj, _, err := p.CreateContainer(context.Background(),
		pod(map[string]string{"gpu.example.invalid/xe-dmem": `{"version":1,"containers":{"inference":{"maxBytes":12809404416}}}`}),
		gpuCtr("inference", renderD(128)))
	if err != nil || adj == nil {
		t.Fatalf("adj=%v err=%v; a budget equal to capacity is valid", adj, err)
	}
}

func TestRemoveContainerDropsSeries(t *testing.T) {
	p, reg := newPlugin(t, okResolver{})
	ctr := gpuCtr("inference", renderD(128))
	sandbox := pod(map[string]string{"gpu.example.invalid/xe-dmem": annOK})

	if _, _, err := p.CreateContainer(context.Background(), sandbox, ctr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !hasMetric(t, reg, "xe_dmem_nri_configured_max_bytes") {
		t.Fatal("configured gauge missing after apply")
	}
	if err := p.RemoveContainer(context.Background(), sandbox, ctr); err != nil {
		t.Fatalf("RemoveContainer: %v", err)
	}
	if hasMetric(t, reg, "xe_dmem_nri_configured_max_bytes") {
		t.Fatal("configured gauge should be dropped on RemoveContainer")
	}
}

// The handler is called concurrently by containerd; run under -race.
func TestConcurrentCreateAndRemove(t *testing.T) {
	p, _ := newPlugin(t, okResolver{})
	sandbox := pod(map[string]string{"gpu.example.invalid/xe-dmem": annOK})

	var wg sync.WaitGroup
	for i := 0; i < 64; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctr := gpuCtr("inference", renderD(128))
			if _, _, err := p.CreateContainer(context.Background(), sandbox, ctr); err != nil {
				t.Error(err)
			}
			if err := p.RemoveContainer(context.Background(), sandbox, ctr); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
}

// --- metric helpers ------------------------------------------------------

func counter(t *testing.T, reg *prometheus.Registry, result, reason string) float64 {
	t.Helper()
	for _, mf := range gather(t, reg) {
		if mf.GetName() != "xe_dmem_nri_adjustments_total" {
			continue
		}
		for _, m := range mf.GetMetric() {
			if labelsMatch(m, map[string]string{"result": result, "reason": reason}) {
				return m.GetCounter().GetValue()
			}
		}
	}
	return 0
}

func hasMetric(t *testing.T, reg *prometheus.Registry, name string) bool {
	t.Helper()
	for _, mf := range gather(t, reg) {
		if mf.GetName() == name && len(mf.GetMetric()) > 0 {
			return true
		}
	}
	return false
}

func gather(t *testing.T, reg *prometheus.Registry) []*dto.MetricFamily {
	t.Helper()
	mfs, err := reg.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	return mfs
}

func labelsMatch(m *dto.Metric, want map[string]string) bool {
	got := map[string]string{}
	for _, lp := range m.GetLabel() {
		got[lp.GetName()] = lp.GetValue()
	}
	for k, v := range want {
		if got[k] != v {
			return false
		}
	}
	return true
}

// Sanity: the annotation key the tests use is the shipped one.
func TestAnnotationKeyIsStable(t *testing.T) {
	p, _ := newPlugin(t, okResolver{})
	if !strings.EqualFold(p.Annotation, "gpu.example.invalid/xe-dmem") {
		t.Fatalf("annotation = %q", p.Annotation)
	}
}
