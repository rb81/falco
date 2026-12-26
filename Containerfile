# Container image for Falco: a multi-stage build of the static binary into a
# minimal Alpine runtime. Safe by default: Falco keeps its own loopback-only
# listen address, runs as an unprivileged user, and keeps all data in the
# /data volume — nothing is reachable from outside the container unless the
# deployment explicitly says so. The release workflow builds and pushes this
# image to ghcr.io on every version tag. Reference deployment (Podman
# Quadlet, proxy sidecar in the same pod): docs/containers.md.
FROM docker.io/library/golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -ldflags "-X main.version=${VERSION}" -o /falco ./cmd/falco

FROM docker.io/library/alpine:3.21
# ca-certificates for outbound HTTPS (provider APIs, plugin egress);
# tzdata so local-time zone handling works inside the container.
RUN apk add --no-cache ca-certificates tzdata \
    && adduser -D -u 1000 falco \
    && mkdir -p /data \
    && chown falco:falco /data
COPY --from=build /falco /usr/local/bin/falco
USER falco
VOLUME /data
EXPOSE 8484
ENTRYPOINT ["/usr/local/bin/falco", "-data", "/data"]
