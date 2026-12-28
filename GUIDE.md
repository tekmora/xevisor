# XeVisor · Run the local checks

Run from the root of a source checkout with Go 1.27 or newer.

```sh
cd apps/infra/xe-vram-exporter
go test -p 2 ./...
```

## How it works

### Read

The exporter reads the Linux cgroup v2 dmem controller. It reports capacity and usage by card.

### Attribute

Pod mapping connects cgroup measurements to Kubernetes workloads. Without that mapping, inspect the raw identifiers.

### Limit

The optional NRI plugin applies dmem.max to annotated containers. Both charts start disabled. Inspect the rendered resources before enabling either one.

## Example

Start with the collector tests. They read fixture data without a GPU. On a compatible Linux node, compare xe_vram_used_total_bytes with xe_vram_capacity_bytes for the same card before deciding whether to configure limits.

## Design references

[Prometheus](https://prometheus.io/) · [containerd NRI](https://github.com/containerd/nri) · [Linux cgroup v2](https://docs.kernel.org/admin-guide/cgroup-v2.html)

[Roadmap](ROADMAP.md) · [Project home](README.md)

## Check both components

Run `make verify-all` at the repository root with Go 1.27, Python 3 and Helm 4. It tests both Go modules and renders both charts with synthetic settings. No Kubernetes credentials or GPU are needed.

## Build the images

The exporter imports the NRI module's device parser. Give it the parent directory as its build context so the local Go replacement resolves.

```sh
docker build -t xe-vram-exporter:local -f apps/infra/xe-vram-exporter/Dockerfile apps/infra
docker build -t xe-dmem-nri:local apps/infra/xe-dmem-nri
```

The example registry does not serve images. Before enabling a chart, supply your own image repository, tag and digest. The NRI plugin also needs a target hostname. Review the generated DaemonSet and host mounts before installation.

## Read the metrics

For percentage used, match the same node, card and PCI address in Prometheus.

```promql
100 * xe_vram_used_total_bytes / on(node, card, bdf) (xe_vram_capacity_bytes > 0)
```

For individual workloads, inspect `xe_vram_used_bytes` by namespace and pod. A missing pod series can mean zero usage. Check `xe_vram_exporter_up` before treating an empty graph as an idle card.
