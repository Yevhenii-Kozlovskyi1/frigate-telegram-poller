# syntax=docker/dockerfile:1

# ---- build stage ----
FROM golang:1.23-alpine AS build
WORKDIR /src

COPY go.mod ./
RUN go mod download

COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath \
      -ldflags="-s -w -X main.version=${VERSION}" \
      -o /out/poller ./cmd/poller \
 && mkdir -p /out/data

# ---- runtime stage: tiny, no shell, CA certs included, non-root ----
FROM gcr.io/distroless/static-debian12:nonroot

COPY --from=build /out/poller /poller
# Pre-create /data owned by the nonroot user so a named volume is writable.
COPY --from=build --chown=65532:65532 /out/data /data

ENV STATE_FILE=/data/poller_state.json
VOLUME ["/data"]
USER 65532:65532
ENTRYPOINT ["/poller"]
