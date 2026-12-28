# Running Falco in a container

`Containerfile` (repository root) builds a minimal image that the release
workflow (`.github/workflows/release.yml`) publishes to
`ghcr.io/rb81/falco` on every version tag. Podman and Docker both run it.
This page gives the registry facts and a reference Podman Quadlet
deployment that keeps Falco reachable only from your own machine.

Every push to `main` and every pull request also runs the CI workflow
(`.github/workflows/ci.yml`). It checks Go formatting, excluding vendored
code, checks the generated project index, and builds, vets and tests the
code. The browser tests use the exact Node version in the workflow and
install jsdom and its locked dependencies with `npm ci` from the manifests
in `.github/browser-tests`. CI installs into the ignored `.local` directory
and sets `FALCO_JSDOM` so a skipped browser test fails the run.

Verification status: the image build has not been run in the development
environment (no container runtime there). The Go build inside it is the same
command the release workflow runs and is tested; the container run itself is
verified on the owner's machine.

## The image

- Tags: `vX.Y.Z` for each release and `latest`; linux/amd64 and linux/arm64
  (the workflow builds each on a native runner and merges them into one
  multi-arch manifest, so a plain pull picks the right architecture).
- The runtime is Debian (glibc), not Alpine: the local embedding engine Falco
  downloads is a glibc program needing libgomp, libstdc++, OpenSSL and zlib,
  and musl-based images cannot run it — local embeddings would fail inside a
  musl image (see [embeddings](embeddings.md)).
- Safe defaults: Falco keeps its own loopback-only listen address
  (`127.0.0.1:8484`), runs as an unprivileged user (uid 1000, not root), and
  keeps every byte of data in the `/data` volume. Nothing is reachable from
  outside the container unless the deployment explicitly arranges it.
- `.dockerignore` keeps `.local/`, `.git/`, build output and local databases
  out of the build context, so private files never enter an image build.

## Registry: no Docker Hub account needed

ghcr.io is GitHub's own container registry — the workflow pushes with the
automatic `GITHUB_TOKEN`, so there is nothing to register and no credentials
to store. One one-time step after the first publish: packages pushed by
Actions start **private**, so anonymous pulls fail until you flip the
package to public once: repository → **Packages** → `falco` → **Package
settings** → **Danger Zone** → **Change visibility** → **Public**. After
that, `podman pull ghcr.io/rb81/falco:latest` works without logging in.

## Reference deployment: local-only Podman pod (Quadlet)

Goal: Falco runs on your machine as a systemd service, reachable only from
your machine's browser, and Falco itself never listens beyond loopback. A
small proxy container in the same pod owns the published port; Falco stays
on pod loopback, so the proxy-mode peer rules are never even needed.

Port layout (all traffic stays on the host):

```
browser → http://127.0.0.1:8484 (host loopback only)
        → pod port 8080 (proxy, Caddy)
        → 127.0.0.1:8484 inside the pod (Falco, loopback only)
```

Falco derives its origin from its listen address (`http://127.0.0.1:8484`),
which is exactly the address the browser uses, so the Host and Origin checks
pass unchanged. Caddy passes the client's `Host` header through unchanged
for HTTP upstreams, and Falco ignores the `X-Forwarded-*` headers Caddy
adds (it checks the TCP peer, not headers).

Quadlet files in `~/.config/containers/systemd/` (rootless):

`falco.pod` — the pod; publishes the proxy port on host loopback only:

```ini
[Unit]
Description=Falco pod

[Pod]
PublishPort=127.0.0.1:8484:8080
```

`falco.container` — Falco itself, on pod loopback, data in a named volume:

```ini
[Unit]
Description=Falco personal AI agent

[Container]
Image=ghcr.io/rb81/falco:latest
Pod=falco.pod
Volume=falco-data.volume:/data

[Service]
Restart=always

[Install]
WantedBy=default.target
```

`falco-data.volume`:

```ini
[Volume]
```

`proxy.container` — Caddy in front, the only container with a published port:

```ini
[Unit]
Description=Local proxy in front of Falco

[Container]
Image=docker.io/library/caddy:2-alpine
Pod=falco.pod
Volume=%h/.config/falco/Caddyfile:/etc/caddy/Caddyfile:ro,Z

[Service]
Restart=always

[Install]
WantedBy=default.target
```

`~/.config/falco/Caddyfile` — forwards to Falco on pod loopback:

```
http://:8080 {
    reverse_proxy 127.0.0.1:8484
}
```

Then:

```sh
systemctl --user daemon-reload
systemctl --user start falco-pod.service falco.service proxy.service
# open http://127.0.0.1:8484 in your browser
```

Do **not** run `systemctl --user enable` on these units: Quadlet generates
them in a transient directory, and enable refuses with "transient or
generated". Auto-start at login comes from the `[Install] WantedBy=
default.target` sections above — the generator links the units into
`default.target` at every `daemon-reload`. Re-run `daemon-reload` after any
edit to a Quadlet file, and check generated unit names with
`systemctl --user list-unit-files | grep falco`.

### Why this is secure

- Nothing listens on a non-loopback address on the host: the only published
  port is bound to `127.0.0.1`, so other machines cannot reach Falco or the
  proxy at all.
- Falco never listens beyond pod loopback; only the proxy is exposed, and
  only on the host's loopback.
- No TLS is needed while everything stays on this machine — no traffic ever
  leaves the host.
- Falco runs as uid 1000, not root; its data lives in a named volume it owns.

### Reaching Falco from other machines later

Give the proxy a DNS name and let Caddy terminate TLS automatically, publish
port 443 on the LAN instead of loopback, and start Falco with proxy mode so
it accepts the plain-HTTP backend hop: in `falco.container` add

```ini
Exec=/usr/local/bin/falco -data /data -behind-proxy -origin https://falco.example.com
```

The proxy still connects over pod loopback, so the default peer policy
(loopback peers only) accepts it — no `-proxy-ip` needed. Keep the backend
hop on the pod's private network, as docs/web.md requires.

### Simpler alternative for local-only use

`Network=host` in `falco.container` (no pod, no proxy): Falco listens on the
host's loopback directly, exactly like the plain binary install. Same
inbound exposure as running the binary; less network isolation for the
container itself. Host networking also means a model provider running on the
host's localhost is reachable as `127.0.0.1` from inside the container.

### Migrating from an ad-hoc `podman run`

If you ran Falco in a container before this guide (your own image, `--rm`, a
named volume): keep the volume — it holds your data. The published image runs
as uid 1000, so a volume written by an image running as a different uid may
not be writable by it. The clean path is Falco's own backup and restore:
take a backup in the old setup (Settings → Backup), deploy fresh, restore it.
Alternatively `podman unshare chown -R 1000:1000` on the volume's `_data`
directory. Drop `--userns=keep-id` (it is for bind-mounting host files, not
named volumes) and `--rm`/`-it` (Quadlet manages the lifecycle with
`Restart=always`).
