# The connector proxy's image for Coolify (DECISIONS I-1836): the
# `connector-proxy` resource on the control VM, ops/coolify/README.md
# "connector-proxy". Build from the repository root:
#   docker build -f cmd/connector-proxy/Dockerfile -t repose-connector-proxy .
# A static binary on distroless, nonroot: no shell, no package manager,
# nothing in the image but the proxy.

FROM golang:1.26.11 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
COPY proto ./proto
ARG VERSION=dev
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/connector-proxy ./cmd/connector-proxy

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/connector-proxy /usr/local/bin/connector-proxy
USER nonroot:nonroot
EXPOSE 8446 9105
# Distroless has no curl; `connector-proxy -healthcheck` probes the
# loopback health listener (CONNECTOR_PROXY_HEALTH_LISTEN, 127.0.0.1:8447),
# which answers once the key is unwrapped and the listener is up.
HEALTHCHECK --interval=10s --timeout=5s --start-period=30s --retries=3 \
  CMD ["/usr/local/bin/connector-proxy", "-healthcheck"]
ENTRYPOINT ["/usr/local/bin/connector-proxy"]
