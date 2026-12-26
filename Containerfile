# Container image for Falco: a multi-stage build of the static binary into a
# minimal Debian runtime. Safe by default: Falco keeps its own loopback-only
# listen address, runs as an unprivileged user, and keeps all data in the
# /data volume — nothing is reachable from outside the container unless the
# deployment explicitly says so. The release workflow builds and pushes this
# image to ghcr.io on every version tag. Reference deployment (Podman
# Quadlet, proxy sidecar in the same pod): docs/containers.md.
#
# The runtime is Debian (glibc), NOT Alpine: the local embedding engine Falco
# downloads is a glibc program and needs libgomp, libstdc++, OpenSSL and zlib —
# musl-based images cannot run it (docs/embeddings.md).
FROM docker.io/library/golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -ldflags "-X main.version=${VERSION}" -o /falco ./cmd/falco

FROM docker.io/library/debian:bookworm-slim
# ca-certificates for outbound HTTPS (provider APIs, plugin egress); tzdata
# for local-time zone handling; libgomp1/libstdc++6/libssl3/zlib1g for the
# downloaded embedding engine (docs/embeddings.md).
RUN apt-get update \
 && apt-get install -y --no-install-recommends \
      ca-certificates tzdata libgomp1 libstdc++6 libssl3 zlib1g \
 && rm -rf /var/lib/apt/lists/* \
 && mkdir -p /data \
 && chown 1000:1000 /data
COPY --from=build /falco /usr/local/bin/falco
USER 1000:1000
VOLUME /data
EXPOSE 8484
ENTRYPOINT ["/usr/local/bin/falco", "-data", "/data"]
