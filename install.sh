#!/usr/bin/env bash
set -euo pipefail

REPO="JJFLYCLOUD/GoogleNotCN"
INSTALL_PATH="/usr/sbin/GoogleNotCN"
DOWNLOAD_BASE="https://github.com/${REPO}/releases/latest/download"

log() {
    printf '%s\n' "$*"
}

die() {
    printf 'error: %s\n' "$*" >&2
    exit 1
}

[ "$(id -u)" -eq 0 ] || die "please run this script as root (for example: sudo bash install.sh)"

case "$(uname -m)" in
    x86_64|amd64)
        arch="amd64"
        ;;
    aarch64|arm64)
        arch="arm64"
        ;;
    *)
        die "unsupported architecture: $(uname -m)"
        ;;
esac

if command -v curl >/dev/null 2>&1; then
    download() {
        curl -fL --retry 3 --retry-delay 2 --connect-timeout 15 -o "$2" "$1"
    }
elif command -v wget >/dev/null 2>&1; then
    download() {
        wget -O "$2" "$1"
    }
else
    die "curl or wget is required"
fi

init_system=""
if [ -d /run/systemd/system ] && command -v systemctl >/dev/null 2>&1; then
    init_system="systemd"
elif command -v rc-service >/dev/null 2>&1 || [ -d /run/openrc ]; then
    init_system="openrc"
else
    die "unsupported init system: neither systemd nor OpenRC detected"
fi

tmpdir="$(mktemp -d)"
trap 'rm -rf "$tmpdir"' EXIT
tmpbin="${tmpdir}/GoogleNotCN"

log "Downloading GoogleNotCN (linux-${arch}) from latest GitHub release..."
download "${DOWNLOAD_BASE}/GoogleNotCN-linux-${arch}" "$tmpbin" || die "failed to download GoogleNotCN-linux-${arch}"
[ -s "$tmpbin" ] || die "downloaded binary is empty"
chmod 0755 "$tmpbin"
install -Dm755 "$tmpbin" "$INSTALL_PATH"
log "Installed binary: ${INSTALL_PATH}"

if [ "$init_system" = "systemd" ]; then
    unit_path="/etc/systemd/system/GoogleNotCN.service"
    was_active=0
    if systemctl is-active --quiet GoogleNotCN 2>/dev/null; then
        was_active=1
    fi
    cat >"$unit_path" <<'EOF'
[Unit]
After=rc-local.service
[Service]
Type=simple
ExecStart=/usr/sbin/GoogleNotCN  run
Restart=always
LimitNOFILE=51200
StartLimitBurst=0
RestartSec=10
[Install]
WantedBy=multi-user.target
EOF
    log "Wrote systemd unit: ${unit_path}"
    systemctl daemon-reload
    systemctl enable GoogleNotCN --now
    if [ "$was_active" -eq 1 ]; then
        systemctl restart GoogleNotCN
    fi
    log "GoogleNotCN enabled and started via systemd"
else
    init_path="/etc/init.d/GoogleNotCN"
    if command -v rc-service >/dev/null 2>&1; then
        rc-service GoogleNotCN stop >/dev/null 2>&1 || true
    fi
    cat >"$init_path" <<'EOF'
#!/sbin/openrc-run

name="GoogleNotCN"
command="/usr/sbin/GoogleNotCN"
command_args="run"

command_user="root:root"
supervisor="supervise-daemon"
rc_ulimit="-n 65535"
retry="SIGTERM/5/SIGKILL/5"
respawn_delay="5"
respawn_max="0"

depend() {
    after net dns
    use net
}

start_pre() {
    pkill -9 -f "${command}.*${command_args}" >/dev/null 2>&1 || true
}

stop_post() {
    pkill -9 -f "${command}.*${command_args}" >/dev/null 2>&1 || true
}
EOF
    chmod 0755 "$init_path"
    log "Wrote OpenRC service: ${init_path}"
    rc-update add GoogleNotCN default
    rc-service GoogleNotCN start
    log "GoogleNotCN enabled and started via OpenRC"
fi
