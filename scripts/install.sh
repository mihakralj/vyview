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
#   sudo bash scripts/install.sh --speedtest             # enable the hourly bandwidth tests
#   sudo bash scripts/install.sh --reset-data            # clear history: start over with an empty vyview.ring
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
UPDATE_CHECK=1
UNINSTALL=0
RESET_DATA=0
SPEEDTEST="${VYVIEW_SPEEDTEST:-0}"
SPEEDTEST_PROVIDERS="${VYVIEW_SPEEDTEST_PROVIDERS:-}"
SPEEDTEST_INTERVAL="${VYVIEW_SPEEDTEST_INTERVAL:-}"
# Bandwidth tests asked for by option rather than by default: a binary without them is then an error.
SPEEDTEST_EXPLICIT=0
if [[ "${VYVIEW_SPEEDTEST:-}" = 1 ]]; then SPEEDTEST_EXPLICIT=1; fi
# Set by check_speedtest_support when the binary has built-in bandwidth tests (-speedtest).
SPEEDTEST_BUILTIN=0

BIN_PATH="/usr/local/bin/vyview"
# Releases v0.1.5 to v0.1.8 ran an external netspeed binary from here; the providers are now built in.
LEGACY_NETSPEED_PATH="/usr/local/lib/vyview/netspeed"
PROBE_UNIT="/etc/systemd/system/vyview-probe.service"
PROBE_EGRESS_NFT="/etc/vyview/probe-egress.nft"
PODMAN_UNIT="/etc/systemd/system/vyview-podman.service"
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
  --no-speedtest      Keep scheduled bandwidth tests off (the default)
  --speedtest         Enable scheduled bandwidth tests once an internet connection
                      is detected (each full run moves several GB); fails if the
                      selected vyview release has none
  --speedtest-providers <list>
                      Comma-separated providers: ookla, fast, fastly, apple,
                      mlab, cloudflare, waveform (default: all but waveform)
  --speedtest-interval <dur>
                      Bandwidth test interval, e.g. 1h or 6h (default: 1h)
  --no-update-check   Do not poll GitHub for newer vyview releases
  --no-persist        Do not install /config/user-data upgrade survival hook
  --skip-nginx        Do not modify VyOS service https Nginx configuration
  --reset-data        Clear retained history and install nothing: stop vyview, move
                      vyview.ring aside as vyview.ring.<UTC time>.bak, and restart
                      with an empty ring (pass the same --data-dir as at install)
  --uninstall         Remove vyview services, binary, Nginx snippet, and boot hook
  -h, --help          Show this help
EOF
}

log()  { printf '[vyview] %s\n' "$*" >&2; }
warn() { printf '[vyview] WARN: %s\n' "$*" >&2; }
die()  { printf '[vyview] ERROR: %s\n' "$*" >&2; exit 1; }

while [[ $# -gt 0 ]]; do
  case "$1" in
    --version)    VERSION="${2:-}"; shift 2 ;;
    --repo)       REPO="${2:-}"; shift 2 ;;
    --token)      TOKEN="${2:-}"; shift 2 ;;
    --local)      LOCAL_BIN="${2:-}"; shift 2 ;;
    --auth)       AUTH_MODE="${2:-}"; shift 2 ;;
    --interval)   INTERVAL="${2:-}"; shift 2 ;;
    --data-dir)   DATA_DIR="${2:-}"; shift 2 ;;
    --speedtest)  SPEEDTEST=1; SPEEDTEST_EXPLICIT=1; shift ;;
    --no-speedtest) SPEEDTEST=0; SPEEDTEST_EXPLICIT=0; shift ;;
    --netspeed)
      warn "--netspeed is deprecated and its path is ignored: the bandwidth providers are built into vyview and run by default."
      SPEEDTEST=1; SPEEDTEST_EXPLICIT=1
      if [[ $# -ge 2 ]] && [[ "$2" != -* ]]; then shift 2; else shift; fi ;;
    --speedtest-providers) SPEEDTEST_PROVIDERS="${2:-}"; shift 2 ;;
    --speedtest-interval)  SPEEDTEST_INTERVAL="${2:-}"; shift 2 ;;
    --no-update-check) UPDATE_CHECK=0; shift ;;
    --no-persist) PERSIST_UPGRADE=0; shift ;;
    --skip-nginx) SKIP_NGINX=1; shift ;;
    --uninstall)  UNINSTALL=1; shift ;;
    --reset-data) RESET_DATA=1; shift ;;
    -h|--help)    usage; exit 0 ;;
    *)            die "Unknown option: $1 (use --help)" ;;
  esac
done

if [[ "$UNINSTALL" -eq 1 ]] && [[ "$RESET_DATA" -eq 1 ]]; then
  die "--reset-data cannot be combined with --uninstall"
fi

[[ "$INTERVAL" =~ ^([0-9]+(\.[0-9]+)?(ms|s|m|h))+$ ]] ||
  die "Invalid --interval: $INTERVAL (expected a Go duration such as 1s or 500ms)"

if [[ -n "$DATA_DIR" ]]; then
  [[ "$DATA_DIR" =~ ^/[A-Za-z0-9._/-]+$ ]] && [[ "$DATA_DIR" != *..* ]] ||
    die "Invalid --data-dir: $DATA_DIR (expected an absolute path without spaces or metacharacters)"
fi

if [[ "$UNINSTALL" -eq 0 ]] && [[ "$RESET_DATA" -eq 0 ]]; then
  if [[ -n "${VYVIEW_NETSPEED:-}" ]]; then
    warn "VYVIEW_NETSPEED is deprecated and ignored: the bandwidth tests are built into vyview and run by default."
  fi
  [[ "$SPEEDTEST" =~ ^[01]$ ]] || die "Invalid VYVIEW_SPEEDTEST: $SPEEDTEST (expected 0 or 1)"
  if [[ -n "$SPEEDTEST_PROVIDERS" ]] || [[ -n "$SPEEDTEST_INTERVAL" ]]; then
    [[ "$SPEEDTEST" -eq 1 ]] || die "--speedtest-providers and --speedtest-interval cannot be combined with --no-speedtest (VYVIEW_SPEEDTEST=0)"
    SPEEDTEST_EXPLICIT=1
  fi
  if [[ -n "$SPEEDTEST_PROVIDERS" ]]; then
    IFS=, read -ra _providers <<<"${SPEEDTEST_PROVIDERS},"
    for _p in "${_providers[@]}"; do
      case "$_p" in
        ookla|fast|fastly|cloudflare|mlab|apple|waveform) ;;
        *) die "Invalid --speedtest-providers: $SPEEDTEST_PROVIDERS (unknown provider '${_p}'; expected ookla, fast, fastly, apple, mlab, cloudflare, waveform)" ;;
      esac
    done
  fi
  [[ -z "$SPEEDTEST_INTERVAL" || "$SPEEDTEST_INTERVAL" =~ ^([0-9]+(\.[0-9]+)?(ms|s|m|h))+$ ]] ||
    die "Invalid --speedtest-interval: $SPEEDTEST_INTERVAL (expected a Go duration such as 1h or 90m)"
fi

[[ "$(id -u)" -eq 0 ]] || die "Please run as root (e.g., sudo bash ...)."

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
  if [[ -n "$DATA_DIR" ]]; then
    echo "$DATA_DIR"
    return
  fi
  if [[ -d /usr/lib/live/mount/persistence ]]; then
    echo "/usr/lib/live/mount/persistence/vyview"
  elif [[ -d /lib/live/mount/persistence ]]; then
    echo "/lib/live/mount/persistence/vyview"
  else
    echo "/var/lib/vyview"
  fi
}

nginx_bin() {
  if [[ -x /usr/sbin/nginx ]]; then
    echo /usr/sbin/nginx
  elif command -v nginx >/dev/null 2>&1; then
    command -v nginx
  else
    echo ""
  fi
}

remove_bootup_hook() {
  [[ -f "$BOOTUP_SCRIPT" ]] || return 0
  if grep -q '# BEGIN VYVIEW' "$BOOTUP_SCRIPT"; then
    sed -i '/# BEGIN VYVIEW/,/# END VYVIEW/d' "$BOOTUP_SCRIPT"
    log "Removed vyview boot hook from $BOOTUP_SCRIPT"
  fi
}

remove_legacy_netspeed() {
  rm -f "$LEGACY_NETSPEED_PATH"
  rmdir "$(dirname "$LEGACY_NETSPEED_PATH")" 2>/dev/null || true
}

do_uninstall() {
  log "Uninstalling vyview..."
  systemctl stop vyview.service vyview-probe.service vyview-podman.service 2>/dev/null || true
  systemctl disable vyview.service vyview-probe.service vyview-podman.service 2>/dev/null || true
  rm -f "$WEB_UNIT" "$PROBE_UNIT" "$PODMAN_UNIT" "$BIN_PATH" "$PROBE_EGRESS_NFT"
  rmdir "$(dirname "$PROBE_EGRESS_NFT")" 2>/dev/null || true
  nft delete table inet vyview_probe_egress 2>/dev/null || true
  remove_legacy_netspeed
  systemctl daemon-reload 2>/dev/null || true

  if [[ "$SKIP_NGINX" -eq 0 ]]; then
    rm -f "$NGINX_SNIPPET"
    for f in "$NGINX_SITE" "$VYOS_NGINX_TMPL"; do
      if [[ -f "$f" ]] && grep -q 'include snippets/vyview.conf;' "$f"; then
        sed -i '/include snippets\/vyview\.conf;/d' "$f"
      fi
    done
    local ng
    ng="$(nginx_bin)"
    if [[ -n "$ng" ]] && "$ng" -t >/dev/null 2>&1; then
      systemctl is-active --quiet nginx && systemctl reload nginx || true
    fi
  fi

  remove_bootup_hook
  rm -rf "$CONFIG_PERSIST_DIR"
  rm -f /etc/sysctl.d/90-vyview.conf

  local ddir
  ddir="$(detect_data_dir)"
  log "vyview removed."
  if [[ -d "$ddir" ]]; then
    log "Historical datastore preserved at $ddir (delete manually if no longer needed)."
  fi
  exit 0
}

if [[ "$UNINSTALL" -eq 1 ]]; then
  do_uninstall
fi

# The ring is moved aside rather than deleted so the old history stays recoverable.
# A process that still holds it open would keep writing to the moved file, so the
# reset refuses while any does.
ring_holders() {
  local fd pids=""
  for fd in /proc/[0-9]*/fd/*; do
    if [[ "$fd" -ef "$1" ]]; then
      fd="${fd#/proc/}"
      pids="${pids:+$pids }${fd%%/*}"
    fi
  done
  printf '%s' "$pids"
}

do_reset_data() {
  local ddir ring backup
  local was_active=0
  ddir="$(detect_data_dir)"
  ring="$ddir/vyview.ring"
  [[ -f "$ring" ]] || die "No datastore at $ring (pass the same --data-dir as at install)."
  backup="$ring.$(date -u +%Y%m%dT%H%M%SZ).bak"
  [[ ! -e "$backup" ]] || die "Backup $backup already exists; try again in a second."
  if systemctl is-active --quiet vyview.service; then
    was_active=1
    systemctl stop vyview.service
  fi
  local holders
  holders="$(ring_holders "$ring")"
  if [[ -n "$holders" ]]; then
    [[ "$was_active" -eq 0 ]] || systemctl start vyview.service
    die "$ring is still open by PID(s) $holders, which vyview.service does not manage. Stop the service that runs them and try again."
  fi
  mv -- "$ring" "$backup"
  log "Moved $ring to $backup. Delete it when no longer needed."
  if [[ "$was_active" -eq 1 ]]; then
    systemctl start vyview.service
    log "vyview restarted with an empty datastore: all retained metrics are cleared."
  else
    log "vyview.service is not running; it creates an empty datastore on its next start."
  fi
  exit 0
}

if [[ "$RESET_DATA" -eq 1 ]]; then
  do_reset_data
fi

TMPDIR="$(mktemp -d)"
trap 'rm -rf "$TMPDIR"' EXIT

verify_elf() {
  local f="$1"
  [[ -s "$f" ]] || die "Downloaded binary is empty: $f"
  local magic
  magic="$(od -An -tx1 -N4 "$f" | tr -d ' \n')"
  [[ "$magic" = "7f454c46" ]] || die "File is not a valid Linux ELF binary: $f (check release asset or token)"
}

verify_elf_arch() {
  local f="$1" arch="$2" want machine
  case "$arch" in
    arm64) want=183 ;;
    amd64) want=62 ;;
  esac
  machine="$(od -An -tu2 -j18 -N2 "$f" | tr -d ' \n')"
  [[ "$machine" = "$want" ]] || die "$f is not a linux/${arch} binary (ELF machine ${machine})"
}

download_release_binary() {
  local arch="$1"
  local asset="vyview-linux-${arch}"
  local out="$TMPDIR/$asset"
  command -v curl >/dev/null 2>&1 || die "curl is required to download release binaries."

  if [[ -n "$TOKEN" ]]; then
    # Authenticated GitHub API download (works for both private and public repos).
    local api_url
    if [[ "$VERSION" = "latest" ]]; then
      api_url="https://api.github.com/repos/${REPO}/releases/latest"
    else
      api_url="https://api.github.com/repos/${REPO}/releases/tags/${VERSION}"
    fi
    log "Querying GitHub release metadata (${REPO} @ ${VERSION})..."
    local meta="$TMPDIR/release.json"
    local curl_cfg="$TMPDIR/curl.cfg"
    (umask 077 && printf 'header = "Authorization: Bearer %s"\n' "$TOKEN" > "$curl_cfg")
    curl --proto '=https' --tlsv1.2 -fsSL \
      -K "$curl_cfg" \
      -H "Accept: application/vnd.github+json" \
      "$api_url" -o "$meta" || die "Failed to fetch release metadata from $api_url"

    local asset_url sums_url
    if command -v python3 >/dev/null 2>&1; then
      asset_url="$(python3 -c 'import json,sys; r=json.load(open(sys.argv[1])); a=[x["url"] for x in r.get("assets",[]) if x["name"]==sys.argv[2]]; print(a[0] if a else "")' "$meta" "$asset")"
      sums_url="$(python3 -c 'import json,sys; r=json.load(open(sys.argv[1])); a=[x["url"] for x in r.get("assets",[]) if x["name"]=="SHA256SUMS"]; print(a[0] if a else "")' "$meta")"
    else
      die "python3 is required to parse GitHub API metadata when using --token"
    fi
    [[ -n "$asset_url" ]] || die "Release ${VERSION} in ${REPO} has no asset named ${asset}"

    log "Downloading ${asset}..."
    curl --proto '=https' --tlsv1.2 -fsSL \
      -K "$curl_cfg" \
      -H "Accept: application/octet-stream" \
      "$asset_url" -o "$out" || die "Failed to download ${asset}"

    [[ -n "$sums_url" ]] || die "Release ${VERSION} in ${REPO} has no SHA256SUMS asset; refusing unverified binary."
    command -v sha256sum >/dev/null 2>&1 || die "sha256sum is required to verify downloaded binaries."
    curl --proto '=https' --tlsv1.2 -fsSL -K "$curl_cfg" -H "Accept: application/octet-stream" "$sums_url" -o "$TMPDIR/SHA256SUMS" ||
      die "Failed to download SHA256SUMS; refusing unverified binary."
    verify_checksum "$out" "$asset" "$TMPDIR/SHA256SUMS"
  else
    # Public GitHub Release direct download.
    local base_url
    if [[ "$VERSION" = "latest" ]]; then
      base_url="https://github.com/${REPO}/releases/latest/download"
    else
      base_url="https://github.com/${REPO}/releases/download/${VERSION}"
    fi
    log "Downloading ${base_url}/${asset}..."
    curl --proto '=https' --tlsv1.2 -fsSL "${base_url}/${asset}" -o "$out" || die "Failed to download ${base_url}/${asset} (if repo is private, pass --token or set GITHUB_TOKEN)"

    command -v sha256sum >/dev/null 2>&1 || die "sha256sum is required to verify downloaded binaries."
    curl --proto '=https' --tlsv1.2 -fsSL "${base_url}/SHA256SUMS" -o "$TMPDIR/SHA256SUMS" ||
      die "Failed to download SHA256SUMS; refusing unverified binary."
    verify_checksum "$out" "$asset" "$TMPDIR/SHA256SUMS"
  fi

  verify_elf "$out"
  echo "$out"
}

verify_checksum() {
  local file="$1" asset="$2" sums="$3"
  local expected actual
  expected="$(awk -v name="$asset" '$2 == name || $2 == "dist/" name || $2 == "*" name { print $1; exit }' "$sums")"
  if [[ -z "$expected" ]]; then
    die "Asset ${asset} not listed in SHA256SUMS; refusing unverified binary."
  fi
  actual="$(sha256sum "$file" | awk '{print $1}')"
  if [[ "$actual" != "$expected" ]]; then
    die "SHA-256 mismatch for ${asset}: got ${actual}, expected ${expected}"
  fi
  log "SHA-256 verified (${actual:0:12}…)"
}

install_binary() {
  local src="$1"
  systemctl stop vyview.service vyview-probe.service vyview-podman.service 2>/dev/null || true
  if [[ "$(realpath "$src")" != "$(realpath -m "$BIN_PATH")" ]]; then
    install -m 0755 "$src" "$BIN_PATH"
  fi
  log "Installed binary at $BIN_PATH"
}

# check_speedtest_support sets SPEEDTEST_BUILTIN when the binary has built-in bandwidth tests.
# Releases up to v0.1.8 have none and would reject the -speedtest options: they are installed
# without bandwidth tests, unless the tests were asked for by option, which fails before any change.
check_speedtest_support() {
  local flags
  flags="$("$1" -h 2>&1 || true)"
  if grep -qE '^[[:space:]]+-speedtest$' <<<"$flags"; then
    SPEEDTEST_BUILTIN=1
    return 0
  fi
  [[ "$SPEEDTEST" -eq 1 ]] || return 0
  [[ "$SPEEDTEST_EXPLICIT" -eq 0 ]] ||
    die "$1 has no -speedtest flag; built-in bandwidth tests need a newer vyview release than the one selected."
  warn "$1 has no built-in bandwidth tests (releases up to v0.1.8); installing it without them."
}

# speedtest_flags <prefix> prints the provider and interval options for vyview ("-") or this installer ("--").
speedtest_flags() {
  local p="$1" out=""
  if [[ -n "$SPEEDTEST_PROVIDERS" ]]; then
    out="${out} ${p}speedtest-providers ${SPEEDTEST_PROVIDERS}"
  fi
  if [[ -n "$SPEEDTEST_INTERVAL" ]]; then
    out="${out} ${p}speedtest-interval ${SPEEDTEST_INTERVAL}"
  fi
  printf '%s' "$out"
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
  if [[ -d /etc/sysctl.d ]]; then
    cat > /etc/sysctl.d/90-vyview.conf <<'EOF'
# vyview telemetry prerequisite (read-only conntrack byte accounting)
net.netfilter.nf_conntrack_acct = 1
EOF
  fi
  if [[ -w /proc/sys/net/netfilter/nf_conntrack_acct ]]; then
    printf '1\n' > /proc/sys/net/netfilter/nf_conntrack_acct 2>/dev/null || true
  fi
  log "Enabled nf_conntrack_acct=1."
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

  # Only vyview-podman opens the Podman API socket, which grants full control of
  # Podman. It takes no requests: it polls fixed read-only GETs and writes a
  # snapshot that the probe reads, so nothing reachable from vyview can reach it.
  cat > "$PODMAN_UNIT" <<EOF
[Unit]
Description=vyview read-only Podman snapshot writer for vyview-probe
After=podman.socket
Before=vyview-probe.service

[Service]
Type=simple
User=root
Group=root
RuntimeDirectory=vyview-podman
RuntimeDirectoryMode=0750
ExecStart=${BIN_PATH} -mode podman-export -podman-state /run/vyview-podman/state.json
SyslogIdentifier=vyview
Restart=on-failure
RestartSec=2s
IPAddressDeny=any
RestrictAddressFamilies=AF_UNIX
AmbientCapabilities=
CapabilityBoundingSet=
NoNewPrivileges=yes
PrivateTmp=yes
ProtectHome=yes
ProtectSystem=strict
MemoryMax=32M

[Install]
WantedBy=multi-user.target
EOF

  # The probe reads that snapshot and cannot reach the Podman socket itself.
  # Ordering after podman.socket makes /run/podman exist before it is masked.
  # CAP_NET_RAW lets it echo-probe the gateway for vyview without a sysctl
  # change. IPAddressDeny=any would also drop those raw echoes, so egress is
  # limited instead by an nftables output rule matched on the unit's own cgroup:
  # the probe may send only rate-limited ICMP/ICMPv6 echo requests, nothing else.
  # The table is reloaded on every start because a restart creates a new cgroup,
  # and a failed load stops the unit rather than running it unguarded.
  # /v1/ping additionally refuses every target except the default gateways and
  # the upstream anchor.
  mkdir -p "$(dirname "$PROBE_EGRESS_NFT")"
  cat > "$PROBE_EGRESS_NFT" <<'EOF'
table inet vyview_probe_egress
delete table inet vyview_probe_egress
table inet vyview_probe_egress {
	chain output {
		type filter hook output priority filter; policy accept;
		socket cgroupv2 level 2 "system.slice/vyview-probe.service" jump probe
	}
	chain probe {
		icmp type echo-request limit rate 20/second burst 20 packets accept
		icmpv6 type echo-request limit rate 20/second burst 20 packets accept
		counter drop
	}
}
EOF
  chmod 0644 "$PROBE_EGRESS_NFT"

  cat > "$PROBE_UNIT" <<EOF
[Unit]
Description=vyview privileged read-only probe helper
After=podman.socket vyview-podman.service
Wants=vyview-podman.service
Before=vyview.service

[Service]
Type=simple
User=root
Group=${run_group}
RuntimeDirectory=vyview
RuntimeDirectoryMode=0750
ExecStartPre=+/usr/sbin/nft -f ${PROBE_EGRESS_NFT}
ExecStart=${BIN_PATH} -mode probe -probe-sock /run/vyview/probe.sock
ExecStopPost=+-/usr/sbin/nft delete table inet vyview_probe_egress
SyslogIdentifier=vyview
Restart=on-failure
RestartSec=2s
RestrictAddressFamilies=AF_UNIX AF_NETLINK AF_INET AF_INET6
CapabilityBoundingSet=CAP_NET_ADMIN CAP_DAC_READ_SEARCH CAP_NET_RAW
NoNewPrivileges=yes
PrivateTmp=yes
ProtectHome=yes
ProtectSystem=strict
InaccessiblePaths=-/run/podman
MemoryMax=32M

[Install]
WantedBy=multi-user.target
EOF

  # Bandwidth tests run inside the vyview process unless -speedtest=false. vyview then sets a 96 MiB
  # Go soft memory limit (unless GOMEMLIMIT is set), so the GC holds the providers' transfer buffers
  # near it. Full six-provider runs peaked at about 110 MiB (arm64, 1 Gb/s) and 169-180 MiB (amd64,
  # about 5 Gb/s) of cgroup memory; MemoryMax=256M leaves headroom above that. OOMPolicy=continue
  # keeps the dashboard up if a short-lived read-only helper (journalctl, vtysh, nft) is OOM-killed.
  local speed_flags="" memory_max="64M" update_flags=""
  [[ "$UPDATE_CHECK" -eq 1 ]] || update_flags=" -update-url none"
  if [[ "$SPEEDTEST_BUILTIN" -eq 1 ]]; then
    if [[ "$SPEEDTEST" -eq 1 ]]; then
      speed_flags=" -speedtest=true$(speedtest_flags -)"
      memory_max="256M"
    else
      speed_flags=" -speedtest=false"
    fi
  fi

  local web_group="$run_group"
  if getent group www-data >/dev/null 2>&1; then
    web_group="www-data"
    if [[ "$run_group" != "www-data" ]]; then
      supp_groups="${run_group}${supp_groups:+ $supp_groups}"
    fi
  fi

  cat > "$WEB_UNIT" <<EOF
[Unit]
Description=vyview read-only VyOS telemetry dashboard
After=network-online.target vyview-probe.service
Wants=network-online.target vyview-probe.service

[Service]
Type=simple
User=${run_user}
Group=${web_group}
${supp_groups:+SupplementaryGroups=${supp_groups}}
RuntimeDirectory=vyview-web
RuntimeDirectoryMode=0750
ExecStart=${BIN_PATH} -mode live -unix /run/vyview-web/web.sock -interval "${INTERVAL}" -auth "${AUTH_MODE}" -data-path "${ddir}/vyview.ring"${speed_flags}${update_flags}
SyslogIdentifier=vyview
Restart=on-failure
RestartSec=3s
AmbientCapabilities=
CapabilityBoundingSet=
RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6 AF_NETLINK
NoNewPrivileges=yes
PrivateTmp=yes
ProtectHome=yes
ProtectSystem=strict
ReadWritePaths="${ddir}"
MemoryMax=${memory_max}
OOMPolicy=continue

[Install]
WantedBy=multi-user.target
EOF

  systemctl daemon-reload
  systemctl enable --now vyview-podman.service vyview-probe.service vyview.service
  log "Enabled and started vyview-podman.service, vyview-probe.service and vyview.service"
}

patch_nginx_file() {
  local f="$1"
  local use_http2_directive="$2"
  [[ -f "$f" ]] || return 0

  if ! grep -q 'include snippets/vyview.conf;' "$f"; then
    if grep -q 'error_page 497' "$f"; then
      sed -i '/error_page 497/i\    include snippets/vyview.conf;' "$f"
    else
      # Insert before the last closing brace in the file.
      sed -i '$i\    include snippets/vyview.conf;' "$f"
    fi
  fi

  if [[ "$use_http2_directive" = "1" ]]; then
    grep -q 'http2 on;' "$f" || sed -i '/include snippets\/vyview\.conf;/i\    http2 on;' "$f"
  else
    sed -i -E 's/^([[:space:]]*listen[[:space:]].*ssl);$/\1 http2;/' "$f"
  fi
}

configure_nginx() {
  local ng
  ng="$(nginx_bin)"
  if [[ -z "$ng" ]]; then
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
        proxy_set_header Host $http_host;
        proxy_set_header X-Forwarded-For $remote_addr;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_set_header X-Client-Verify $ssl_client_verify;
        proxy_set_header X-Client-DN $ssl_client_s_dn;
        gzip off;
        proxy_buffering off;
        proxy_cache off;
        proxy_read_timeout 3600s;
    }

    # AI review completions can run up to 120s upstream
    location = /api/ai/review {
        proxy_pass http://unix:/run/vyview-web/web.sock;
        proxy_http_version 1.1;
        proxy_set_header Connection "";
        proxy_set_header Host $http_host;
        proxy_set_header X-Forwarded-For $remote_addr;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_set_header X-Client-Verify $ssl_client_verify;
        proxy_set_header X-Client-DN $ssl_client_s_dn;
        proxy_buffering off;
        proxy_read_timeout 150s;
    }

    # HTML, JSON API, and immutable static assets (gzip-enabled over HTTP/2)
    location / {
        proxy_pass http://unix:/run/vyview-web/web.sock;
        proxy_http_version 1.1;
        proxy_set_header Connection "";
        proxy_set_header Host $http_host;
        proxy_set_header X-Forwarded-For $remote_addr;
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
  if [[ -n "$ng_ver" ]]; then
    local maj min pat
    IFS=. read -r maj min pat <<< "$ng_ver"
    if [[ "$maj" -gt 1 ]] || { [[ "$maj" -eq 1 ]] && [[ "$min" -gt 25 ]]; } || { [[ "$maj" -eq 1 ]] && [[ "$min" -eq 25 ]] && [[ "${pat:-0}" -ge 1 ]]; }; then
      use_http2_dir=1
    fi
  fi

  # Backup before editing so we can roll back if nginx -t fails.
  local site_bak="" tmpl_bak=""
  if [[ -f "$NGINX_SITE" ]]; then
    site_bak="$TMPDIR/default.bak"
    cp "$NGINX_SITE" "$site_bak"
    patch_nginx_file "$NGINX_SITE" "$use_http2_dir"
  fi
  if [[ -f "$VYOS_NGINX_TMPL" ]]; then
    [[ -f "${VYOS_NGINX_TMPL}.orig" ]] || cp "$VYOS_NGINX_TMPL" "${VYOS_NGINX_TMPL}.orig"
    tmpl_bak="$TMPDIR/nginx.default.j2.bak"
    cp "$VYOS_NGINX_TMPL" "$tmpl_bak"
    patch_nginx_file "$VYOS_NGINX_TMPL" "$use_http2_dir"
  fi

  if ! "$ng" -t >/dev/null 2>&1; then
    warn "nginx config test failed; rolling back Nginx changes."
    [[ -n "$site_bak" ]] && cp "$site_bak" "$NGINX_SITE"
    [[ -n "$tmpl_bak" ]] && cp "$tmpl_bak" "$VYOS_NGINX_TMPL"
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

# installer_accepts_hook_options <script> checks that a saved installer copy knows the
# options the boot hook passes to it.
installer_accepts_hook_options() {
  local help
  help="$(bash "$1" --help 2>/dev/null)" || return 1
  # The hook passes --no-speedtest or relies on bandwidth tests being on by default. An installer
  # without --no-speedtest predates that default and would give vyview too little memory for them.
  grep -qE '^[[:space:]]+--no-speedtest([[:space:]]|$)' <<<"$help" || return 1
  if [[ "$UPDATE_CHECK" -eq 0 ]]; then
    grep -qE '^[[:space:]]+--no-update-check([[:space:]]|$)' <<<"$help" || return 1
  fi
}

install_upgrade_persistence() {
  [[ -d /config/user-data ]] || return 0
  mkdir -p "$CONFIG_PERSIST_DIR" /config/scripts

  # Avoid copying over ourselves when invoked from the bootup hook.
  if [[ "$BIN_PATH" != "${CONFIG_PERSIST_DIR}/vyview" ]]; then
    install -m 0755 "$BIN_PATH" "${CONFIG_PERSIST_DIR}/vyview"
  fi
  if [[ -f "${BASH_SOURCE[0]:-}" ]]; then
    if [[ "$(realpath "${BASH_SOURCE[0]}")" != "$(realpath -m "${CONFIG_PERSIST_DIR}/install.sh")" ]]; then
      install -m 0755 "${BASH_SOURCE[0]}" "${CONFIG_PERSIST_DIR}/install.sh"
    fi
  else
    # Piped via `curl ... | sudo bash`, so there is no local script file to copy.
    # Never fetch and execute an unpinned branch as root; keep a verified existing
    # persisted copy or ask the operator to re-run from a local verified install.sh.
    if [[ -x "${CONFIG_PERSIST_DIR}/install.sh" ]] && installer_accepts_hook_options "${CONFIG_PERSIST_DIR}/install.sh"; then
      warn "Running from stdin; keeping existing ${CONFIG_PERSIST_DIR}/install.sh for upgrade persistence."
    else
      warn "Could not save install.sh in ${CONFIG_PERSIST_DIR} when piped via stdin; re-run from a local verified copy of install.sh to enable automatic post-upgrade reinstall."
    fi
  fi

  local speed_args=" --no-speedtest" update_args=""
  [[ "$UPDATE_CHECK" -eq 1 ]] || update_args=" --no-update-check"
  if [[ "$SPEEDTEST" -eq 1 ]]; then
    speed_args=" --speedtest$(speedtest_flags --)"
  fi
  rm -f "${CONFIG_PERSIST_DIR}/netspeed"

  if [[ ! -f "$BOOTUP_SCRIPT" ]]; then
    printf '#!/bin/sh\n' > "$BOOTUP_SCRIPT"
    chmod 0755 "$BOOTUP_SCRIPT"
  fi

  remove_bootup_hook
  cat >> "$BOOTUP_SCRIPT" <<EOF
# BEGIN VYVIEW
if [ ! -x "${BIN_PATH}" ] && [ -x "${CONFIG_PERSIST_DIR}/install.sh" ] && [ -x "${CONFIG_PERSIST_DIR}/vyview" ]; then
  "${CONFIG_PERSIST_DIR}/install.sh" --local "${CONFIG_PERSIST_DIR}/vyview" --auth "${AUTH_MODE}" --interval "${INTERVAL}"${speed_args}${update_args} --no-persist >/var/log/vyview-boot-install.log 2>&1 || true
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
  if ! id -u "$run_user" >/dev/null 2>&1; then
    run_user="vyview"
    if ! id -u "$run_user" >/dev/null 2>&1; then
      if command -v useradd >/dev/null 2>&1; then
        useradd --system --no-create-home --shell /usr/sbin/nologin "$run_user" ||
          die "Failed to create unprivileged system user '${run_user}'; refusing to run vyview.service as root."
      else
        die "Unprivileged user 'vyos' not found and useradd is unavailable; refusing to run vyview.service as root."
      fi
    fi
  fi
  run_group="vyattacfg"
  getent group "$run_group" >/dev/null 2>&1 || run_group="$(id -gn "$run_user")"

  if [[ -n "$LOCAL_BIN" ]]; then
    [[ -f "$LOCAL_BIN" ]] || die "Local binary not found: $LOCAL_BIN"
    verify_elf "$LOCAL_BIN"
    src_bin="$LOCAL_BIN"
    log "Installing vyview from local binary: $LOCAL_BIN (${arch})"
  else
    log "Installing vyview (${arch}, release=${VERSION}, repo=${REPO})..."
    src_bin="$(download_release_binary "$arch")"
  fi
  verify_elf_arch "$src_bin" "$arch"
  # The checks below run the binary before it is installed; curl saves downloads as 0644.
  if [[ ! -x "$src_bin" ]]; then
    install -m 0755 "$src_bin" "$TMPDIR/vyview-candidate"
    src_bin="$TMPDIR/vyview-candidate"
  fi

  if [[ "$UPDATE_CHECK" -eq 0 ]]; then
    # Releases before the update check reject -update-url and would leave the unit failing.
    "$src_bin" -version >/dev/null 2>&1 ||
      die "--no-update-check needs a vyview build that has the update check (\`vyview -version\` must run)"
  fi

  check_speedtest_support "$src_bin"

  setup_storage "$ddir" "$run_user" "$run_group"
  configure_sysctl
  install_binary "$src_bin"
  remove_legacy_netspeed
  install_systemd_units "$ddir" "$run_user" "$run_group"

  if [[ "$SKIP_NGINX" -eq 0 ]]; then
    configure_nginx
  fi

  if [[ "$PERSIST_UPGRADE" -eq 1 ]]; then
    install_upgrade_persistence
  fi

  sleep 1
  if systemctl is-active --quiet vyview.service && systemctl is-active --quiet vyview-probe.service && systemctl is-active --quiet vyview-podman.service; then
    log "Installation complete! vyview-podman.service, vyview-probe.service and vyview.service are active."
    log "Open https://<router-ip>/ and sign in with your VyOS credentials."
    if [[ "$SPEEDTEST_BUILTIN" -eq 1 ]] && [[ "$SPEEDTEST" -eq 1 ]]; then
      log "Bandwidth tests: ${SPEEDTEST_PROVIDERS:-ookla,fast,fastly,apple,mlab,cloudflare}; empty history starts an immediate sweep with 2m cooldowns, then one provider every ${SPEEDTEST_INTERVAL:-1h} on the hour, once an internet connection is detected; each full run moves several GB. Re-run the installer with --no-speedtest to turn them off."
    fi
  else
    warn "One or more services failed to start. Check: sudo journalctl -u vyview -u vyview-probe -u vyview-podman -n 30"
    exit 1
  fi
}

main
