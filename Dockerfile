# syntax=docker/dockerfile:1

# ---- build stage ----
FROM golang:1.23-alpine AS build
WORKDIR /src

COPY . .
ARG VERSION=dev
# `go mod tidy` resolves/records dependency checksums when go.sum is absent.
# Commit the go.sum it produces (run `go mod tidy` locally) for reproducible builds.
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    go mod tidy \
 && CGO_ENABLED=0 GOOS=linux go build -trimpath \
      -ldflags="-s -w -X main.version=${VERSION}" \
      -o /out/poller ./cmd/poller \
 && mkdir -p /out/data

# ---- runtime stage: tiny, no shell, CA certs included, non-root ----
FROM gcr.io/distroless/static-debian12:nonroot

COPY --from=build /out/poller /poller
# Pre-create /data owned by the nonroot user so a named volume is writable.
COPY --from=build --chown=65532:65532 /out/data /data

ENV DB_PATH=/data/poller.db
VOLUME ["/data"]
USER 65532:65532
ENTRYPOINT ["/poller"]
