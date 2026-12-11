# Deployment, Packaging & Operations

> Covers packaging paths onto VyOS routers, the proposed native VyOS CLI config tree, RBAC alignment, hardened systemd units, storage path configuration, and boot sequencing.

> **Status:** Deployment guidance and target configuration. The installer exists, but the proposed upstream `service dashboard` node is illustrative and not an accepted VyOS interface. Validate platform-specific paths, permissions, and service behavior against each supported image before release.

---

## 1. Packaging Sequence

| Option | Approach | Trade-Offs & Rollout Stage |
| --- | --- | --- |
| **(a) Custom `.deb` in VyOS image** | Ship `/usr/local/bin/vyview`, systemd units (`vyview.service`, `vyview-probe.service`), and default config inside custom LS1046A / x86 VyOS images, **disabled by default**. | **Start here (v0.1–v0.2).** Cleanest host integration, zero container socket friction, survives image builds natively. |
| **(b) VyOS Podman container** | Run vyview inside `set container` with read-only host mounts and separate probe privileges. | Complicates direct netlink, D-Bus, and control-socket access; secondary option only. |
| **(c) Upstream `service dashboard` config node** | Native VyOS XML interface definition + conf-mode script generating `/run/vyview/vyview.toml` and managing systemd units. | **Propose upstream after v0.2 stabilizes** and real-world LS1046A/x86 deployments prove the contract. |

*Boot persistence before Option (c) lands:* Persist the binary and units via custom `.deb` packaging in the image build (`vyos-ls1046a-build`) or via `/config/user-data/` + `/config/scripts/vyos-postconfig-bootup.script`.

---

## 2. VyOS `service https` Integration (Reverse Proxy over UNIX Socket)

vyview integrates directly behind VyOS's built-in `service https` (Nginx) over a local UNIX domain socket (`/run/vyview-web/web.sock`), eliminating port conflicts and duplicate TLS/ACL management:

- **Zero capabilities on `vyview-web`:** `vyview` listens only on `/run/vyview-web/web.sock` (`-unix /run/vyview-web/web.sock`), needing neither `CAP_NET_BIND_SERVICE` nor its own TLS listener.
- **Inherited VyOS security controls:** Nginx terminates TLS (VyOS PKI certs), optional mTLS (`X-Client-Verify` / `X-Client-DN`), `allow-client` IP ACLs, VRF binding, and `enable-http-redirect` (`80 → 443`).
- **Zero conflict with `vyos-http-api`:** VyOS's existing `location ~ ^/(mcp|retrieve|configure|show|graphql|docs|...)` continues routing to `http://unix:/run/api.sock`; `location /` proxies all vyview UI, `/api/series`, and SSE `/events` traffic to `http://unix:/run/vyview-web/web.sock` with `proxy_buffering off` and HTTP/1.1 keepalive.

```nginx
    location / {
        proxy_pass http://unix:/run/vyview-web/web.sock;
        proxy_http_version 1.1;
        proxy_set_header Connection "";
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_buffering off;
        proxy_cache off;
        proxy_read_timeout 3600s;
    }
```

### Proposed VyOS CLI & RBAC Sketch (Option c)

Illustrative configuration tree (not yet an accepted upstream VyOS interface):

```text
set service dashboard listen-address 192.168.10.1
set service dashboard listen-address fd00:10::1
set service dashboard port 8443
set service dashboard vrf mgmt
set service dashboard certificate vyview-cert
set service dashboard authentication mode pam
set service dashboard authentication allow-group vyattaop
set service dashboard retention profile lean
set service dashboard retention max-age 90d
set service dashboard retention path /usr/lib/live/mount/persistence/vyview
set service dashboard retention snapshot-path /mnt/usb/vyview-backup.ring
set service dashboard startup-delay 5s
set service dashboard privacy per-client aggregate
set service dashboard modules ask2
```

### VyOS RBAC Alignment (`operator-group`)
When defining a read-only operator account for vyview (especially for remote/off-router polling):

```text
set system login operator-group vyview-ro command-policy allow 'show'
```

Remote installs pair this operator group with a dedicated **SSH public-key-only** `vyview` user (keys generated and verified on first run; no password auth). See [System Architecture §8](system-architecture.md#8-local-on-router-vs-remote-off-router-deployment-differences) for full Local vs. Remote differences.

---

## 3. Router OS Prerequisites

1. **Conntrack accounting:** `sysctl net.netfilter.nf_conntrack_acct=1` (needed for per-client byte/packet rollups).
2. **Unprivileged ICMP probes:** `sysctl net.ipv4.ping_group_range` covering the `vyview` GID (enables latency probes without `CAP_NET_RAW`).
3. **Service identities & supplementary groups:** The current installer runs the web service as `vyos` (falling back to `root`) and the probe helper as `root`; it adds `adm`, `frrvty`, and `systemd-journal` only when those groups exist. The probe unit is bounded to `CAP_NET_ADMIN` and `CAP_DAC_READ_SEARCH`. These defaults do not guarantee access to every target source: validate each socket and file permission on supported images, and report unavailable data rather than broadening privileges or invoking VyOS op-mode wrappers.
4. **Persistent storage target:** Store `vyview.ring` directly on VyOS's underlying physical persistence mount at `/usr/lib/live/mount/persistence/vyview/vyview.ring` (auto-detecting `/lib/live/mount/persistence/vyview/` on older VyOS layouts) — outside both the per-image OverlayFS and `/config` — so history survives every `add system image` upgrade with zero extra partitioning and without bloating `/config` backups. External USB drives are supported via `--data-path /mnt/usb/vyview.ring`. If `/config/user-data/vyview` is chosen instead, restrict to the `compact` profile because VyOS copies `/config` on every upgrade and includes it in backups.
5. **Boot ordering:** The current installer orders `vyview.service` after `network-online.target` and `vyview-probe.service`; it does not add `vyos-router.service` ordering or a startup delay. Validate startup on supported images before adding further dependencies.

---

## 4. Hardened systemd Units

The installer-generated units are authoritative. This abbreviated example matches their service names, commands, and privilege split; the live account/group and data directory vary by host.

```ini
# /etc/systemd/system/vyview.service
[Unit]
Description=vyview read-only VyOS telemetry dashboard
After=network-online.target vyview-probe.service
Wants=network-online.target vyview-probe.service

[Service]
User=vyos
Group=vyattacfg
RuntimeDirectory=vyview-web
RuntimeDirectoryMode=0755
ExecStart=/usr/local/bin/vyview -mode live -unix /run/vyview-web/web.sock -interval 500ms -auth vyos -data-path /usr/lib/live/mount/persistence/vyview/vyview.ring
Restart=on-failure
RestartSec=3s
AmbientCapabilities=
CapabilityBoundingSet=
RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6 AF_NETLINK
NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
ReadWritePaths=/usr/lib/live/mount/persistence/vyview
MemoryMax=64M

# /etc/systemd/system/vyview-probe.service
[Unit]
Description=vyview privileged read-only CAP_NET_ADMIN probe helper
Before=vyview.service

[Service]
User=root
Group=vyattacfg
RuntimeDirectory=vyview
RuntimeDirectoryMode=0750
ExecStart=/usr/local/bin/vyview -mode probe -probe-sock /run/vyview/probe.sock
Restart=on-failure
RestartSec=2s
IPAddressDeny=any
RestrictAddressFamilies=AF_UNIX AF_NETLINK
CapabilityBoundingSet=CAP_NET_ADMIN CAP_DAC_READ_SEARCH
NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
MemoryMax=32M
```

---

## 5. Build, Release & Upgrade Hygiene

- **Cross-compilation:** `CGO_ENABLED=0 GOOS=linux GOARCH=arm64` (and `amd64`) `go build -trimpath -ldflags='-s -w'`.
- **Reproducible supply chain:** Pin Go and Node versions in `mise.toml`, lock dependencies in `go.sum` and `package-lock.json`, publish SHA-256 checksums (`SHA256SUMS.txt`) and CycloneDX SBOMs (`dist/`).
- **Schema upgrades:** Ring headers carry `format_version`. On a version bump, vyview initializes `vyview.vN.ring` and mounts the previous file read-only until expiry.
- **Quick evaluation on a router (demo binary):** Copy `vyview-linux-arm64` to `/tmp/vyview` and launch a transient unit without modifying persistent router state:
  ```sh
  sudo systemd-run --unit=vyview-demo /tmp/vyview -addr 127.0.0.1:8080
  ```
