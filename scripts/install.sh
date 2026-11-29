#!/usr/bin/env bash
# vyview installer for VyOS routers (Mono Gateway ARM64 & x86_64)
#
# Pulls the latest release binary from GitHub Releases (or installs a local
# binary via --local), configures hardened vyview-probe + vyview systemd units,
# wires VyOS `service https` (Nginx) with HTTP/2 + gzip + unbuffered SSE, and
# registers an upgrade-safe boot hook in /config/scripts/vyos-postconfig-bootup.script.
#
# Usage:
#   curl -fsSL https://raw.githubusercontent.com/mihakralj/vyview/main/scripts/install.sh | sudo bash
#   curl -fsSL https://raw.githubusercontent.com/mihakralj/vyview/main/scripts/install.sh | sudo bash -s -- --version v0.1.0
#   sudo bash scripts/install.sh --local ./dist/vyview-linux-arm64
#   sudo bash scripts/install.sh --uninstall

set -euo pipefail

REPO="${VYVIEW_REPO:-mihakralj/vyview}"
VERSION="${VYVIEW_VERSION:-latest}"
TOKEN="${GITHUB_TOKEN:-}"
LOCAL_BIN=""
AUTH_MODE="${VYVIEW_AUTH:-vyos}"
INTERVAL="${VYVIEW_INTERVAL:-500ms}"
DATA_DIR=""
PERSIST_UPGRADE=1
SKIP_NGINX=0
UNINSTALL=0

BIN_PATH="/usr/local/bin/vyview"
PROBE_UNIT="/etc/systemd/system/vyview-probe.service"
WEB_UNIT="/etc/systemd/system/vyview.service"
NGINX_SNIPPET="/etc/nginx/snippets/vyview.conf"
NGINX_SITE="/etc/nginx/sites-available/default"
VYOS_NGINX_TMPL="/usr/share/vyos/templates/https/nginx.default.j2"
BOOTUP_SCRIPT="/config/scripts/vyos-postconfig-bootup.script"
CONFIG_PERSIST_DIR="/config/user-data/vyview"

usage() {
  cat <<'EOF'
vyview installer for VyOS (Mono Gateway ARM64 & x86_64)

Options:
  --version <tag>     Release tag to install (default: latest)
  --repo <owner/name> GitHub repository (default: mihakralj/vyview)
  --token <token>     GitHub token for private releases (or set GITHUB_TOKEN)
  --local <path>      Install from a local binary instead of downloading
  --auth <mode>       Auth mode: vyos (default), mtls, or off
  --interval <dur>    Telemetry sample interval (default: 500ms)
  --data-dir <path>   Override persistent vyview.ring directory
  --no-persist        Do not install /config/user-data upgrade survival hook
  --skip-nginx        Do not modify VyOS service https Nginx configuration
  --uninstall         Remove vyview services, binary, Nginx snippet, and boot hook
  -h, --help          Show this help
EOF
}

log()  { printf '[vyview] %s\n' "$*"; }
warn() { printf '[vyview] WARN: %s\n' "$*" >&2; }
die()  { printf '[vyview] ERROR: %s\n' "$*" >&2; exit 1; }

while [ $# -gt 0 ]; do
  case "$1" in
    --version)    VERSION="${2:-}"; shift 2 ;;
    --repo)       REPO="${2:-}"; shift 2 ;;
    --token)      TOKEN="${2:-}"; shift 2 ;;
    --local)      LOCAL_BIN="${2:-}"; shift 2 ;;
    --auth)       AUTH_MODE="${2:-}"; shift 2 ;;
    --interval)   INTERVAL="${2:-}"; shift 2 ;;
    --data-dir)   DATA_DIR="${2:-}"; shift 2 ;;
    --no-persist) PERSIST_UPGRADE=0; shift ;;
    --skip-nginx) SKIP_NGINX=1; shift ;;
    --uninstall)  UNINSTALL=1; shift ;;
    -h|--help)    usage; exit 0 ;;
    *)            die "Unknown option: $1 (use --help)" ;;
  esac
done

[ "$(id -u)" -eq 0 ] || die "Please run as root (e.g., sudo bash ...)."

case "$AUTH_MODE" in
  vyos|mtls|off) ;;
  *) die "Invalid --auth mode: $AUTH_MODE (expected 'vyos', 'mtls', or 'off')" ;;
esac

detect_arch() {
  case "$(uname -m)" in
    aarch64|arm64) echo "arm64" ;;
    x86_64|amd64)  echo "amd64" ;;
    *) die "Unsupported architecture: $(uname -m) (supported: arm64, amd64)" ;;
  esac
}

detect_data_dir() {
  if [ -n "$DATA_DIR" ]; then
    echo "$DATA_DIR"
    return
  fi
  if [ -d /usr/lib/live/mount/persistence ]; then
    echo "/usr/lib/live/mount/persistence/vyview"
  elif [ -d /lib/live/mount/persistence ]; then
    echo "/lib/live/mount/persistence/vyview"
  else
    echo "/var/lib/vyview"
  fi
}

nginx_bin() {
  if [ -x /usr/sbin/nginx ]; then
    echo /usr/sbin/nginx
  elif command -v nginx >/dev/null 2>&1; then
    command -v nginx
  else
    echo ""
  fi
}

remove_bootup_hook() {
  [ -f "$BOOTUP_SCRIPT" ] || return 0
  if grep -q '# BEGIN VYVIEW' "$BOOTUP_SCRIPT"; then
    sed -i '/# BEGIN VYVIEW/,/# END VYVIEW/d' "$BOOTUP_SCRIPT"
    log "Removed vyview boot hook from $BOOTUP_SCRIPT"
  fi
}

do_uninstall() {
  log "Uninstalling vyview..."
  systemctl stop vyview.service vyview-probe.service 2>/dev/null || true
  systemctl disable vyview.service vyview-probe.service 2>/dev/null || true
  rm -f "$WEB_UNIT" "$PROBE_UNIT" "$BIN_PATH"
  systemctl daemon-reload 2>/dev/null || true

  if [ "$SKIP_NGINX" -eq 0 ]; then
    rm -f "$NGINX_SNIPPET"
    for f in "$NGINX_SITE" "$VYOS_NGINX_TMPL"; do
      if [ -f "$f" ] && grep -q 'include snippets/vyview.conf;' "$f"; then
        sed -i '/include snippets\/vyview\.conf;/d' "$f"
      fi
    done
    local ng
    ng="$(nginx_bin)"
    if [ -n "$ng" ] && "$ng" -t >/dev/null 2>&1; then
      systemctl is-active --quiet nginx && systemctl reload nginx || true
    fi
  fi

  remove_bootup_hook
  rm -rf "$CONFIG_PERSIST_DIR"
  rm -f /etc/sysctl.d/90-vyview.conf

  local ddir
  ddir="$(detect_data_dir)"
  log "vyview removed."
  if [ -d "$ddir" ]; then
    log "Historical datastore preserved at $ddir (delete manually if no longer needed)."
  fi
  exit 0
}

if [ "$UNINSTALL" -eq 1 ]; then
  do_uninstall
fi

TMPDIR="$(mktemp -d)"
trap 'rm -rf "$TMPDIR"' EXIT

verify_elf() {
  local f="$1"
  [ -s "$f" ] || die "Downloaded binary is empty: $f"
  local magic
  magic="$(od -An -tx1 -N4 "$f" | tr -d ' \n')"
  [ "$magic" = "7f454c46" ] || die "File is not a valid Linux ELF binary: $f (check release asset or token)"
}

download_release_binary() {
  local arch="$1"
  local asset="vyview-linux-${arch}"
  local out="$TMPDIR/$asset"
  command -v curl >/dev/null 2>&1 || die "curl is required to download release binaries."

  if [ -n "$TOKEN" ]; then
    # Authenticated GitHub API download (works for both private and public repos).
    local api_url
    if [ "$VERSION" = "latest" ]; then
      api_url="https://api.github.com/repos/${REPO}/releases/latest"
    else
      api_url="https://api.github.com/repos/${REPO}/releases/tags/${VERSION}"
    fi
    log "Querying GitHub release metadata (${REPO} @ ${VERSION})..."
    local meta="$TMPDIR/release.json"
    curl -fsSL \
      -H "Authorization: Bearer ${TOKEN}" \
      -H "Accept: application/vnd.github+json" \
      "$api_url" -o "$meta" || die "Failed to fetch release metadata from $api_url"

    local asset_url sums_url
    if command -v python3 >/dev/null 2>&1; then
      asset_url="$(python3 -c 'import json,sys; r=json.load(open(sys.argv[1])); a=[x["url"] for x in r.get("assets",[]) if x["name"]==sys.argv[2]]; print(a[0] if a else "")' "$meta" "$asset")"
      sums_url="$(python3 -c 'import json,sys; r=json.load(open(sys.argv[1])); a=[x["url"] for x in r.get("assets",[]) if x["name"]=="SHA256SUMS"]; print(a[0] if a else "")' "$meta")"
    else
      die "python3 is required to parse GitHub API metadata when using --token"
    fi
    [ -n "$asset_url" ] || die "Release ${VERSION} in ${REPO} has no asset named ${asset}"

    log "Downloading ${asset}..."
    curl -fsSL \
      -H "Authorization: Bearer ${TOKEN}" \
      -H "Accept: application/octet-stream" \
      "$asset_url" -o "$out" || die "Failed to download ${asset}"

    if [ -n "$sums_url" ] && command -v sha256sum >/dev/null 2>&1; then
      if curl -fsSL -H "Authorization: Bearer ${TOKEN}" -H "Accept: application/octet-stream" "$sums_url" -o "$TMPDIR/SHA256SUMS" 2>/dev/null; then
        verify_checksum "$out" "$asset" "$TMPDIR/SHA256SUMS"
      fi
    fi
  else
    # Public GitHub Release direct download.
    local base_url
    if [ "$VERSION" = "latest" ]; then
      base_url="https://github.com/${REPO}/releases/latest/download"
    else
      base_url="https://github.com/${REPO}/releases/download/${VERSION}"
    fi
    log "Downloading ${base_url}/${asset}..."
    curl -fsSL "${base_url}/${asset}" -o "$out" || die "Failed to download ${base_url}/${asset} (if repo is private, pass --token or set GITHUB_TOKEN)"

    if command -v sha256sum >/dev/null 2>&1; then
      if curl -fsSL "${base_url}/SHA256SUMS" -o "$TMPDIR/SHA256SUMS" 2>/dev/null; then
        verify_checksum "$out" "$asset" "$TMPDIR/SHA256SUMS"
      else
        warn "No SHA256SUMS asset found in release; skipping checksum check."
      fi
    fi
  fi

  verify_elf "$out"
  echo "$out"
}

verify_checksum() {
  local file="$1" asset="$2" sums="$3"
  local expected actual
  expected="$(awk -v name="$asset" '$2 == name || $2 == "dist/" name || $2 == "*" name { print $1; exit }' "$sums")"
  if [ -z "$expected" ]; then
    warn "Asset ${asset} not listed in SHA256SUMS; skipping checksum verification."
    return 0
  fi
  actual="$(sha256sum "$file" | awk '{print $1}')"
  if [ "$actual" != "$expected" ]; then
    die "SHA-256 mismatch for ${asset}: got ${actual}, expected ${expected}"
  fi
  log "SHA-256 verified (${actual:0:12}…)"
}

install_binary() {
  local src="$1"
  systemctl stop vyview.service vyview-probe.service 2>/dev/null || true
  if [ "$(realpath "$src")" != "$(realpath -m "$BIN_PATH")" ]; then
    install -m 0755 "$src" "$BIN_PATH"
  fi
  log "Installed binary at $BIN_PATH"
}

setup_storage() {
  local ddir="$1"
  local run_user="$2"
  local run_group="$3"
  mkdir -p "$ddir"
  chown "${run_user}:${run_group}" "$ddir"
  chmod 0750 "$ddir"
  log "Persistent ring directory ready: $ddir"
}

configure_sysctl() {
  if [ -d /etc/sysctl.d ]; then
    cat > /etc/sysctl.d/90-vyview.conf <<'EOF'
# vyview telemetry prerequisites (read-only conntrack byte accounting + unprivileged ICMP probes)
net.netfilter.nf_conntrack_acct = 1
net.ipv4.ping_group_range = 0 2147483647
EOF
  fi
  if [ -w /proc/sys/net/netfilter/nf_conntrack_acct ]; then
    printf '1\n' > /proc/sys/net/netfilter/nf_conntrack_acct 2>/dev/null || true
  fi
  if [ -w /proc/sys/net/ipv4/ping_group_range ]; then
    printf '0 2147483647\n' > /proc/sys/net/ipv4/ping_group_range 2>/dev/null || true
  fi
  log "Enabled nf_conntrack_acct=1 and unprivileged ICMP ping_group_range."
}

install_systemd_units() {
  local ddir="$1"
  local run_user="$2"
  local run_group="$3"

  local supp_groups=""
  for g in adm frrvty systemd-journal; do
    if getent group "$g" >/dev/null 2>&1; then
      supp_groups="${supp_groups:+$supp_groups }$g"
    fi
  done

  cat > "$PROBE_UNIT" <<EOF
[Unit]
Description=vyview privileged read-only CAP_NET_ADMIN probe helper
Before=vyview.service

[Service]
Type=simple
User=root
Group=${run_group}
RuntimeDirectory=vyview
RuntimeDirectoryMode=0750
ExecStart=${BIN_PATH} -mode probe -probe-sock /run/vyview/probe.sock
Restart=on-failure
RestartSec=2s
IPAddressDeny=any
RestrictAddressFamilies=AF_UNIX AF_NETLINK
CapabilityBoundingSet=CAP_NET_ADMIN CAP_DAC_READ_SEARCH
NoNewPrivileges=yes
PrivateTmp=yes
ProtectHome=yes
ProtectSystem=strict
MemoryMax=32M

[Install]
WantedBy=multi-user.target
EOF

  cat > "$WEB_UNIT" <<EOF
[Unit]
Description=vyview read-only VyOS telemetry dashboard
After=network-online.target vyview-probe.service
Wants=network-online.target vyview-probe.service

[Service]
Type=simple
User=${run_user}
Group=${run_group}
${supp_groups:+SupplementaryGroups=${supp_groups}}
RuntimeDirectory=vyview-web
RuntimeDirectoryMode=0755
ExecStart=${BIN_PATH} -mode live -unix /run/vyview-web/web.sock -interval ${INTERVAL} -auth ${AUTH_MODE} -data-path ${ddir}/vyview.ring
Restart=on-failure
RestartSec=3s
AmbientCapabilities=
CapabilityBoundingSet=
RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6 AF_NETLINK
NoNewPrivileges=yes
PrivateTmp=yes
ProtectHome=yes
ProtectSystem=strict
ReadWritePaths=${ddir}
MemoryMax=64M

[Install]
WantedBy=multi-user.target
EOF

  systemctl daemon-reload
  systemctl enable --now vyview-probe.service vyview.service
  log "Enabled and started vyview-probe.service and vyview.service"
}

patch_nginx_file() {
  local f="$1"
  local use_http2_directive="$2"
  [ -f "$f" ] || return 0

  if ! grep -q 'include snippets/vyview.conf;' "$f"; then
    if grep -q 'error_page 497' "$f"; then
      sed -i '/error_page 497/i\    include snippets/vyview.conf;' "$f"
    else
      # Insert before the last closing brace in the file.
      sed -i '$i\    include snippets/vyview.conf;' "$f"
    fi
  fi

  if [ "$use_http2_directive" = "1" ]; then
    grep -q 'http2 on;' "$f" || sed -i '/include snippets\/vyview\.conf;/i\    http2 on;' "$f"
  else
    sed -i -E 's/^([[:space:]]*listen[[:space:]].*ssl);$/\1 http2;/' "$f"
  fi
}

configure_nginx() {
  local ng
  ng="$(nginx_bin)"
  if [ -z "$ng" ]; then
    warn "nginx not found; skipping VyOS service https integration."
    return 0
  fi

  mkdir -p /etc/nginx/snippets
  cat > "$NGINX_SNIPPET" <<'EOF'
    # Reverse-proxy vyview read-only dashboard over local UNIX socket

    # Dedicated unbuffered, uncompressed location for Server-Sent Events (/events)
    location = /events {
        proxy_pass http://unix:/run/vyview-web/web.sock;
        proxy_http_version 1.1;
        proxy_set_header Connection "";
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_set_header X-Client-Verify $ssl_client_verify;
        proxy_set_header X-Client-DN $ssl_client_s_dn;
        gzip off;
        proxy_buffering off;
        proxy_cache off;
        proxy_read_timeout 3600s;
    }

    # HTML, JSON API, and immutable static assets (gzip-enabled over HTTP/2)
    location / {
        proxy_pass http://unix:/run/vyview-web/web.sock;
        proxy_http_version 1.1;
        proxy_set_header Connection "";
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_set_header X-Client-Verify $ssl_client_verify;
        proxy_set_header X-Client-DN $ssl_client_s_dn;
        gzip on;
        gzip_vary on;
        gzip_proxied any;
        gzip_comp_level 5;
        gzip_min_length 256;
        gzip_types text/plain text/css application/json application/javascript text/javascript image/svg+xml;
        proxy_buffering on;
        proxy_read_timeout 60s;
    }
EOF

  # Detect Nginx >= 1.25.1 (uses `http2 on;`) vs older (`listen ... ssl http2;`).
  local use_http2_dir=0
  local ng_ver
  ng_ver="$("$ng" -v 2>&1 | sed -nE 's/.*nginx\/([0-9]+\.[0-9]+\.[0-9]+).*/\1/p')"
  if [ -n "$ng_ver" ]; then
    local maj min pat
    IFS=. read -r maj min pat <<< "$ng_ver"
    if [ "$maj" -gt 1 ] || { [ "$maj" -eq 1 ] && [ "$min" -gt 25 ]; } || { [ "$maj" -eq 1 ] && [ "$min" -eq 25 ] && [ "${pat:-0}" -ge 1 ]; }; then
      use_http2_dir=1
    fi
  fi

  # Backup before editing so we can roll back if nginx -t fails.
  local site_bak="" tmpl_bak=""
  if [ -f "$NGINX_SITE" ]; then
    site_bak="$TMPDIR/default.bak"
    cp "$NGINX_SITE" "$site_bak"
    patch_nginx_file "$NGINX_SITE" "$use_http2_dir"
  fi
  if [ -f "$VYOS_NGINX_TMPL" ]; then
    [ -f "${VYOS_NGINX_TMPL}.orig" ] || cp "$VYOS_NGINX_TMPL" "${VYOS_NGINX_TMPL}.orig"
    tmpl_bak="$TMPDIR/nginx.default.j2.bak"
    cp "$VYOS_NGINX_TMPL" "$tmpl_bak"
    patch_nginx_file "$VYOS_NGINX_TMPL" "$use_http2_dir"
  fi

  if ! "$ng" -t >/dev/null 2>&1; then
    warn "nginx config test failed; rolling back Nginx changes."
    [ -n "$site_bak" ] && cp "$site_bak" "$NGINX_SITE"
    [ -n "$tmpl_bak" ] && cp "$tmpl_bak" "$VYOS_NGINX_TMPL"
    rm -f "$NGINX_SNIPPET"
    "$ng" -t || true
    die "Aborted Nginx integration to keep existing HTTPS service intact."
  fi

  if systemctl is-active --quiet nginx; then
    systemctl reload nginx
    log "Configured and reloaded VyOS service https (Nginx with HTTP/2 + gzip + SSE)."
  else
    warn "Nginx configured, but nginx.service is not active. Enable in VyOS with: configure; set service https; commit; save"
  fi
}

install_upgrade_persistence() {
  [ -d /config/user-data ] || return 0
  mkdir -p "$CONFIG_PERSIST_DIR" /config/scripts

  # Avoid copying over ourselves when invoked from the bootup hook.
  if [ "$BIN_PATH" != "${CONFIG_PERSIST_DIR}/vyview" ]; then
    install -m 0755 "$BIN_PATH" "${CONFIG_PERSIST_DIR}/vyview"
  fi
  if [ -f "${BASH_SOURCE[0]:-}" ] && [ "$(realpath "${BASH_SOURCE[0]}")" != "$(realpath -m "${CONFIG_PERSIST_DIR}/install.sh")" ]; then
    install -m 0755 "${BASH_SOURCE[0]}" "${CONFIG_PERSIST_DIR}/install.sh"
  elif [ ! -x "${CONFIG_PERSIST_DIR}/install.sh" ]; then
    # Script was piped via `curl ... | sudo bash`; fetch a copy for offline upgrade re-install.
    curl -fsSL "https://raw.githubusercontent.com/${REPO}/main/scripts/install.sh" -o "${CONFIG_PERSIST_DIR}/install.sh" 2>/dev/null && chmod 0755 "${CONFIG_PERSIST_DIR}/install.sh" || true
  fi

  if [ ! -f "$BOOTUP_SCRIPT" ]; then
    printf '#!/bin/sh\n' > "$BOOTUP_SCRIPT"
    chmod 0755 "$BOOTUP_SCRIPT"
  fi

  remove_bootup_hook
  cat >> "$BOOTUP_SCRIPT" <<EOF
# BEGIN VYVIEW
if [ ! -x ${BIN_PATH} ] && [ -x ${CONFIG_PERSIST_DIR}/install.sh ] && [ -x ${CONFIG_PERSIST_DIR}/vyview ]; then
  ${CONFIG_PERSIST_DIR}/install.sh --local ${CONFIG_PERSIST_DIR}/vyview --auth ${AUTH_MODE} --interval ${INTERVAL} --no-persist >/var/log/vyview-boot-install.log 2>&1 || true
fi
# END VYVIEW
EOF
  log "Installed VyOS image-upgrade persistence hook in $BOOTUP_SCRIPT"
}

main() {
  local arch ddir run_user run_group src_bin
  arch="$(detect_arch)"
  ddir="$(detect_data_dir)"

  run_user="vyos"
  id -u "$run_user" >/dev/null 2>&1 || run_user="root"
  run_group="vyattacfg"
  getent group "$run_group" >/dev/null 2>&1 || run_group="$(id -gn "$run_user")"

  if [ -n "$LOCAL_BIN" ]; then
    [ -f "$LOCAL_BIN" ] || die "Local binary not found: $LOCAL_BIN"
    verify_elf "$LOCAL_BIN"
    src_bin="$LOCAL_BIN"
    log "Installing vyview from local binary: $LOCAL_BIN (${arch})"
  else
    log "Installing vyview (${arch}, release=${VERSION}, repo=${REPO})..."
    src_bin="$(download_release_binary "$arch")"
  fi

  setup_storage "$ddir" "$run_user" "$run_group"
  configure_sysctl
  install_binary "$src_bin"
  install_systemd_units "$ddir" "$run_user" "$run_group"

  if [ "$SKIP_NGINX" -eq 0 ]; then
    configure_nginx
  fi

  if [ "$PERSIST_UPGRADE" -eq 1 ]; then
    install_upgrade_persistence
  fi

  sleep 1
  if systemctl is-active --quiet vyview.service && systemctl is-active --quiet vyview-probe.service; then
    log "Installation complete! Both vyview-probe.service and vyview.service are active."
    log "Open https://<router-ip>/ and sign in with your VyOS credentials."
  else
    warn "One or more services failed to start. Check: sudo journalctl -u vyview -u vyview-probe -n 30"
    exit 1
  fi
}

main
