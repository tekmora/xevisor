# syntax=docker/dockerfile:1.29@sha256:572cebbc2b15e6f84c077742952674889cb63cd5e9b80abdffcbe587b6f19183
# xe-dmem-nri — containerd NRI plugin injecting per-container cgroup dmem.max.
# Build context: apps/infra/xe-dmem-nri/.

FROM golang:1.27-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY device ./device
COPY internal ./internal
RUN --mount=type=cache,target=/root/.cache/go-build \
    --mount=type=cache,target=/go/pkg/mod \
    CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
    go build -trimpath -ldflags='-s -w' \
      -o /out/xe-dmem-nri ./cmd/xe-dmem-nri

FROM gcr.io/distroless/static-debian12@sha256:d75cdd72874d4790092fcb1b058493ecf6bb5bf2b2b897045b00ff01d91843f2
# Root user — containerd's NRI socket (/var/run/nri/nri.sock) is root-owned
# 0600 and its mode is not configurable, so a non-root uid cannot register.
# Everything else is dropped: no capabilities, read-only rootfs, no service
# account, no /dev/dri, read-only sysfs. See the securityContext in
# templates/daemonset.yaml.
COPY --from=builder /out/xe-dmem-nri /usr/local/bin/xe-dmem-nri
ENTRYPOINT ["/usr/local/bin/xe-dmem-nri"]
