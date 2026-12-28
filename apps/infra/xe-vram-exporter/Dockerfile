# syntax=docker/dockerfile:1.29@sha256:572cebbc2b15e6f84c077742952674889cb63cd5e9b80abdffcbe587b6f19183
# xe-vram-exporter — read-only Prometheus exporter for Intel Arc/xe GPU VRAM
# (cgroup-v2 dmem). Build context: apps/infra/ (NOT this directory) — the module
# has a `replace` onto the sibling xe-dmem-nri for the shared dmem parser, so its
# source must be in the build context. See GUIDE.md for both build contexts.

FROM golang:1.27-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS builder
WORKDIR /src/xe-vram-exporter
# The sibling module referenced by the replace directive.
COPY xe-dmem-nri /src/xe-dmem-nri
COPY xe-vram-exporter/go.mod xe-vram-exporter/go.sum ./
RUN go mod download
COPY xe-vram-exporter/cmd ./cmd
COPY xe-vram-exporter/internal ./internal
RUN --mount=type=cache,target=/root/.cache/go-build \
    --mount=type=cache,target=/go/pkg/mod \
    CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
    go build -trimpath -ldflags='-s -w' \
      -o /out/xe-vram-exporter ./cmd/xe-vram-exporter

FROM gcr.io/distroless/static-debian12@sha256:d75cdd72874d4790092fcb1b058493ecf6bb5bf2b2b897045b00ff01d91843f2
# nonroot uid: the exporter only reads the host cgroup mount and talks to the
# API server; it needs no privileges. Everything else is dropped in the
# DaemonSet securityContext (read-only rootfs, drop ALL caps, no privilege).
USER 65532:65532
COPY --from=builder /out/xe-vram-exporter /usr/local/bin/xe-vram-exporter
ENTRYPOINT ["/usr/local/bin/xe-vram-exporter"]
