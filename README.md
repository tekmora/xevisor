# XeVisor

XeVisor exposes Intel Xe GPU memory usage to Prometheus and includes an optional containerd plugin for per-container memory limits.

[![Source preview](https://img.shields.io/badge/status-Source%20preview-24334a?style=for-the-badge)](ROADMAP.md)
[![Guide](https://img.shields.io/badge/guide-read-155e75?style=for-the-badge)](https://tekmora.github.io/xevisor/)
[![EUPL 1.2](https://img.shields.io/badge/license-EUPL%201.2-485475?style=for-the-badge)](LICENSE)

<picture>
  <source media="(max-width: 600px)" srcset="docs/assets/readme-phone.png">
  <img src="docs/assets/readme.png" width="100%" alt="xevisor — Intel Xe memory use. A curved lens reflects turquoise memory gauges.">
</picture>

**[Run the local checks](GUIDE.md)** · [Roadmap](ROADMAP.md) · [Contribute](CONTRIBUTING.md)

## Start here

Run from the root of a source checkout with Go 1.27 or newer.

```sh
cd apps/infra/xe-vram-exporter
go test -p 2 ./...
```

## Example

Start with the collector tests. They read fixture data without a GPU. On a compatible Linux node, compare xe_vram_used_total_bytes with xe_vram_capacity_bytes for the same card before deciding whether to configure limits.

## Related projects

[Prometheus](https://prometheus.io/) · [containerd NRI](https://github.com/containerd/nri) · [Linux cgroup v2](https://docs.kernel.org/admin-guide/cgroup-v2.html)

## Name

XeVisor (zee-VY-zor) pairs the Intel Xe driver name with a visor, a way to see device memory use.

## License

[European Union Public Licence 1.2](LICENSE)

The four illustrations in `docs/assets/` come from [Lineamentum](https://github.com/plurano/lineamentum) and use [EUPL-1.2](LICENSES/EUPL-1.2.txt). The licence excludes project names and logos.
