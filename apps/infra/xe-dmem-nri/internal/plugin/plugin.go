// Package plugin implements the NRI CreateContainer handler that injects a
// per-container dmem.max for annotated Intel xe GPU workloads.
//
// SAFETY CONTRACT: this code runs inside containerd's container-creation path
// for every container on the node. Verified against nri v0.11.0 (the version
// containerd 2.2.6 vendors): a non-nil error returned from this handler is
// propagated by Adaptation.CreateContainer and FAILS container creation. So
// CreateContainer here must never return an error — every failure mode
// degrades to "container created unmodified".
package plugin

import (
	"context"
	"log/slog"
	"strconv"

	"github.com/containerd/nri/pkg/api"

	"github.com/tekmora/xevisor/apps/infra/xe-dmem-nri/device"
	"github.com/tekmora/xevisor/apps/infra/xe-dmem-nri/internal/policy"
)

// UnifiedKey is the cgroup-v2 key runc writes verbatim from OCI unified.
const UnifiedKey = "dmem.max"

// RegionResolver maps a render node's device numbers to its dmem region.
type RegionResolver interface {
	Resolve(major, minor int64) (device.Region, error)
}

// Plugin is the NRI plugin implementation.
type Plugin struct {
	Annotation string
	Resolver   RegionResolver
	Metrics    *Metrics
	Log        *slog.Logger
}

// New builds a plugin with the default annotation key.
func New(r RegionResolver, m *Metrics, log *slog.Logger) *Plugin {
	return &Plugin{Annotation: policy.Annotation, Resolver: r, Metrics: m, Log: log}
}

// CreateContainer is the NRI hook. It returns a nil error unconditionally.
func (p *Plugin) CreateContainer(
	_ context.Context, pod *api.PodSandbox, ctr *api.Container,
) (adjust *api.ContainerAdjustment, updates []*api.ContainerUpdate, err error) {
	defer func() {
		// A panic here would otherwise take down the plugin process mid-request.
		if r := recover(); r != nil {
			adjust, updates, err = nil, nil, nil
			p.Metrics.Outcome(ResultIgnored, ReasonPanic)
			p.Log.Error("recovered panic in CreateContainer; container left unmodified",
				"panic", r, "pod", podName(pod), "container", ctrName(ctr))
		}
	}()

	adj, result, reason := p.decide(pod, ctr)
	p.Metrics.Outcome(result, reason)
	if result != ResultApplied {
		if reason != ReasonNoAnnotation && reason != ReasonNotSelected {
			p.Log.Warn("leaving container unmodified",
				"reason", reason, "pod", podName(pod), "container", ctrName(ctr))
		}
		return nil, nil, nil
	}
	return adj, nil, nil
}

// RemoveContainer drops the per-container gauge. Errors are never returned.
func (p *Plugin) RemoveContainer(_ context.Context, _ *api.PodSandbox, ctr *api.Container) error {
	if ctr != nil {
		p.Metrics.Forget(ctr.GetId())
	}
	return nil
}

// decide is the pure decision function; it never mutates anything.
func (p *Plugin) decide(pod *api.PodSandbox, ctr *api.Container) (*api.ContainerAdjustment, string, string) {
	if pod == nil || ctr == nil {
		return nil, ResultIgnored, ReasonNoAnnotation
	}

	raw, ok := pod.GetAnnotations()[p.Annotation]
	if !ok {
		return nil, ResultIgnored, ReasonNoAnnotation
	}
	pol, err := policy.Parse(raw)
	if err != nil {
		p.Log.Warn("malformed xe-dmem annotation", "err", err, "pod", podName(pod))
		return nil, ResultIgnored, ReasonMalformed
	}
	maxBytes, ok := pol.Lookup(ctr.GetName())
	if !ok {
		return nil, ResultIgnored, ReasonNotSelected
	}

	// The only runtime-visible proof that this container won a
	// gpu.intel.com/xe device: the Intel device plugin injected a DRM render
	// node into it. Containers without one are never touched.
	renders := renderNodes(ctr)
	switch len(renders) {
	case 1:
	case 0:
		return nil, ResultIgnored, ReasonNoGPUDevice
	default:
		return nil, ResultIgnored, ReasonMultipleGPUDevices
	}

	region, err := p.Resolver.Resolve(renders[0].GetMajor(), renders[0].GetMinor())
	if err != nil {
		p.Log.Warn("dmem region resolution failed", "err", err, "pod", podName(pod))
		return nil, ResultIgnored, ReasonResolveFailed
	}

	// Refuse rather than clamp: a silently lowered cap is a cap the operator
	// never benchmarked, and the eviction cliff it causes is invisible.
	if maxBytes > region.Capacity {
		p.Log.Error("declared maxBytes exceeds region capacity; container left unmodified",
			"pod", podName(pod), "container", ctr.GetName(),
			"maxBytes", maxBytes, "capacity", region.Capacity, "region", region.Key)
		return nil, ResultRejected, ReasonExceedsCapacity
	}

	adj := &api.ContainerAdjustment{}
	adj.AddLinuxUnified(UnifiedKey, region.Key+" "+strconv.FormatUint(maxBytes, 10))

	p.Metrics.Applied(ctr.GetId(), pod.GetNamespace(), pod.GetName(), ctr.GetName(),
		region.Key, maxBytes, region.Capacity)
	p.Log.Info("injected dmem.max",
		"pod", podName(pod), "container", ctr.GetName(),
		"region", region.Key, "maxBytes", maxBytes)

	return adj, ResultApplied, ReasonOK
}

// renderNodes returns the DRM render nodes assigned to the container.
func renderNodes(ctr *api.Container) []*api.LinuxDevice {
	var out []*api.LinuxDevice
	for _, d := range ctr.GetLinux().GetDevices() {
		if device.IsRenderNode(d.GetMajor(), d.GetMinor()) {
			out = append(out, d)
		}
	}
	return out
}

func podName(pod *api.PodSandbox) string {
	if pod == nil {
		return "<nil>"
	}
	return pod.GetNamespace() + "/" + pod.GetName()
}

func ctrName(ctr *api.Container) string {
	if ctr == nil {
		return "<nil>"
	}
	return ctr.GetName()
}
