# XeVisor roadmap

These are planned milestones. Each includes the result needed to close it.

## 1. Verify the exporter

Run the collector fixtures and compare capacity and usage on a supported Intel GPU. Document the kernel, driver and observed units.

## 2. Validate the optional plugin

Exercise opt-in, unannotated and malformed requests. On a disposable node, confirm how the driver behaves when a workload reaches its limit.

## 3. Publish reproducible images

Build signed images from a tagged commit. Verify chart rendering with the published digests and compare a read-only deployment with the prior exporter before switching.

[Project home](README.md)
