#!/bin/sh
# Falco install script: detect this computer's platform, download the
# matching binary from the latest GitHub Release, verify its sha256 checksum
# against the release's checksums file, and install it to ~/.local/bin/falco.
#
# Usage:
#   curl -fsSL https://raw.githubusercontent.com/rb81/falco/main/install.sh | sh
#   curl -fsSL .../install.sh | sh -s -- --upgrade    # replace an existing install
#   curl -fsSL .../install.sh | sh -s -- --systemd    # also enable auto-start (Linux)
#
# Environment overrides (used by tests and mirrors):
#   FALCO_RELEASES_URL  base URL serving the release assets and checksums.txt
#   FALCO_INSTALL_DIR   installation directory (default: ~/.local/bin)
set -eu

REPO="rb81/falco"
BASE_URL="${FALCO_RELEASES_URL:-https://github.com/${REPO}/releases/latest/download}"
INSTALL_DIR="${FALCO_INSTALL_DIR:-${HOME}/.local/bin}"

usage() {
  echo "usage: install.sh [--upgrade] [--systemd]"
  echo "  --upgrade   replace an existing falco installation"
  echo "  --systemd   also install and enable a systemd user unit (Linux only)"
}

UPGRADE=0
SYSTEMD=0
while [ $# -gt 0 ]; do
  case "$1" in
    --upgrade) UPGRADE=1 ;;
    --systemd) SYSTEMD=1 ;;
    -h|--help) usage; exit 0 ;;
    *) echo "install.sh: unknown option: $1" >&2; usage >&2; exit 2 ;;
  esac
  shift
done

# Detect the platform. Windows is refused here; the README documents the
# PowerShell one-liner for it.
case "$(uname -s)" in
  Linux)  os="linux" ;;
  Darwin) os="darwin" ;;
  *) echo "install.sh: unsupported operating system: $(uname -s)" >&2
     echo "Windows users: see the PowerShell one-liner in the README." >&2
     exit 1 ;;
esac
case "$(uname -m)" in
  x86_64|amd64)   arch="amd64" ;;
  arm64|aarch64) arch="arm64" ;;
  *) echo "install.sh: unsupported architecture: $(uname -m)" >&2; exit 1 ;;
esac
asset="falco-${os}-${arch}"
target="${INSTALL_DIR}/falco"
if [ -e "$target" ] && [ "$UPGRADE" -eq 0 ]; then
  echo "install.sh: falco is already installed at ${target}" >&2
  echo "Re-run with --upgrade to replace it." >&2
  exit 1
fi

command -v curl >/dev/null 2>&1 || { echo "install.sh: curl is required" >&2; exit 1; }

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

echo "Downloading ${asset} from the latest Falco release..."
curl -fsSL "${BASE_URL}/${asset}" -o "${tmp}/${asset}"
curl -fsSL "${BASE_URL}/checksums.txt" -o "${tmp}/checksums.txt"

# Verify the download against the release's checksums file before anything
# is installed. The checksums file lists every platform's binary; only this
# computer's line is checked.
if ! grep " ${asset}\$" "${tmp}/checksums.txt" > "${tmp}/check.txt"; then
  echo "install.sh: the release carries no checksum for ${asset}" >&2
  exit 1
fi
if command -v sha256sum >/dev/null 2>&1; then
  (cd "$tmp" && sha256sum -c check.txt) || {
    echo "install.sh: checksum verification FAILED; nothing was installed" >&2
    exit 1
  }
elif command -v shasum >/dev/null 2>&1; then
  (cd "$tmp" && shasum -a 256 -c check.txt) || {
    echo "install.sh: checksum verification FAILED; nothing was installed" >&2
    exit 1
  }
else
  echo "install.sh: no sha256 tool found (need sha256sum or shasum)" >&2
  exit 1
fi

mkdir -p "$INSTALL_DIR"
cp "${tmp}/${asset}" "$target"
chmod 755 "$target"
echo "Installed falco to ${target}"

if [ "$SYSTEMD" -eq 1 ]; then
  if [ "$os" != "linux" ] || ! command -v systemctl >/dev/null 2>&1; then
    echo "install.sh: --systemd is only supported on Linux with systemd; skipping" >&2
  else
    unit_dir="${HOME}/.config/systemd/user"
    mkdir -p "$unit_dir"
    cat > "${unit_dir}/falco.service" <<EOF
[Unit]
Description=Falco personal AI agent

[Service]
ExecStart=${target}
Restart=on-failure

[Install]
WantedBy=default.target
EOF
    systemctl --user daemon-reload 2>/dev/null && systemctl --user enable falco.service 2>/dev/null \
      && echo "Installed and enabled the systemd user unit falco.service" \
      && echo "Start Falco with: systemctl --user start falco" \
      || {
        echo "install.sh: wrote ${unit_dir}/falco.service but could not enable it" >&2
        echo "Enable it yourself: systemctl --user daemon-reload && systemctl --user enable --now falco" >&2
      }
  fi
fi

echo "Run falco to start; then open http://127.0.0.1:8484 in your browser."
