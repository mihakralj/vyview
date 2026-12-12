# Delivery Roadmap, Decisions & Risks

> Release plan for the target product. This document distinguishes code present in the repository from features that are specified, validated on hardware, or accepted for release.

## 1. Status Vocabulary

| Status | Meaning |
| --- | --- |
| **Implemented** | Code and focused tests exist in this repository. This does not imply router-image or production validation. |
| **In progress** | Some code or design exists, but the stated release gate is incomplete. |
| **Planned** | Required behavior is specified but not yet implemented. |
| **Verified** | The release gate passed in the documented target environment, with reproducible evidence. |

Milestone checkboxes below are **release acceptance gates**, not a feature-by-feature inventory. An unchecked item can have prototype code; check it only when its full acceptance criterion is met.

## 2. Current Implementation Baseline

| Area | Current repository evidence | Delivery status |
| --- | --- | --- |
| Run modes | [`cmd/vyview/main.go`](../cmd/vyview/main.go) provides fixture-backed `demo`, local telemetry `live`, and the separate `probe` helper modes. | **Implemented** as prototype modes. |
| Live web adapter | [`internal/live`](../internal/live) adapts collected snapshots for pages and SSE; focused provider tests cover live rendering and streaming. | **In progress**; this is not full coverage of the target page specifications. |
| Collection and storage | [`internal/collect`](../internal/collect), [`internal/system`](../internal/system), [`internal/probe`](../internal/probe), [`internal/ring`](../internal/ring), and [`internal/storage`](../internal/storage) contain implementation and tests. | **In progress**; target hardware, load, recovery, and endurance gates remain. |
| Authentication and metrics | [`internal/auth`](../internal/auth) and [`internal/metrics`](../internal/metrics) provide prototype mechanisms; the installer configures the live and probe services. | **In progress**; verify identity, permissions, TLS/reverse-proxy assumptions, and supported VyOS releases before production use. |
| Frontend transport | The current UI uses Go `html/template`, custom fragment updates over `/events`, and `frontend/` chart code. | **Implemented**; Datastar is not a current dependency. |
| AI Diagnostics | [`internal/aidiag`](../internal/aidiag) and [`AI Diagnostics`](ui/pages/19-ai-diagnostics.md) provide transient credentials, model discovery, preset/custom reviews and optional exact-context preview. | **Implemented** in the prototype with local mock-provider tests; paid-provider compatibility and router resource validation remain. |
| MCP | No MCP server or configuration-write handler is present in the Go application. | **Planned**; target behavior is described in [Security & MCP](architecture/security-and-mcp.md), not available in the binary. |
| VyOS deployment | [`scripts/install.sh`](../scripts/install.sh) and the systemd units it writes are present. The upstream `service dashboard` configuration node remains illustrative. | **In progress**; image-specific deployment and hardware validation remain. |

## 3. Release Milestones

### `v0.1` — Read-Only Foundation & Core Visibility

- [ ] **Runtime and safety:** Keep demo/live/probe modes explicit; enforce read-only HTTP routes, typed/allowlisted process execution, probe RPC allowlists, and safe auth defaults.
- [ ] **Core live pages:** Overview, Interfaces, System, Configuration, and Logs render real collected data with explicit source health and last-good behavior.
- [ ] **VyOS-native navigation:** Implement the four cross-tree lenses and capability-aware configuration tree in the [Information Architecture](ui/information-architecture.md); read installed metadata without executing commands, preserve existing HTTP routes, and keep Configure read-only. Validate the tree and CLI parity on every supported image.
- [ ] **Collection and history:** Validate counter delta/reset handling, ring-store geometry and recovery, bounded memory, and SSE backpressure.
- [ ] **Release gates:** Parser fixtures cover supported VyOS versions; `go test ./...`, browser/accessibility checks, cross-builds, installer checks, and LS1046A resource measurements pass.

### `v0.2` — Traffic, Firewall, VPN & Retention

- [ ] **Traffic and firewall:** Bounded per-client accounting, firewall/NAT counters, and on-demand conntrack inspection with source limitations explained.
- [ ] **Clients and Internet:** Merged device index (leases, reservations, ARP/NDP), top talkers as `%` of WAN with live and per-period totals, multi-target reachability with ISP/upstream/local attribution, outage history, and public-IP change log, with `A72` cost measured for each.
- [ ] **VPN and services:** WireGuard and supported IPsec/service sources show freshness, unavailable states, and secrets are removed at collection boundaries.
- [ ] **Persistent history:** Validate full/lean/compact retention, USB data paths, crash recovery, upgrades, and actual host flash writes against the budget.
- [ ] **Release gates:** Exercise 50k-flow behavior and a seven-day hardware write measurement; export and metrics behavior is bounded and documented.

### `v0.3` — Routing, QoS, Health & Redundancy

- [ ] **Routing and QoS:** Per-VRF RIB/FIB, neighbor health, shaping, ECN/drop distinction, and offload bypass share reconcile with their source pages.
- [ ] **Health and diagnostics:** Operational checks have traceable evidence and distinguish failure, stale, unavailable, unsupported, and unconfigured.
- [ ] **Verdict and scheduled checks:** The Overview verdict leaves `Healthy` on symptoms only and names the top suspected cause; speedtest, DNSSEC, RBL, and external exposure checks run on schedule, never on page load, and show *not run* until they have.
- [ ] **Topology and redundancy:** Capability-gated topology, VRRP/state-sync/WAN failover, and MRP are implemented only where the platform exposes reliable sources.
- [ ] **Release gates:** Validate route/neighbor behavior, ring transition capture, accessibility, and alert history on representative configurations.

### `v0.4` — Acceleration, Integrations & Product Polish

- [ ] **Acceleration:** Establish tested capability contracts for ASK2 and any supported VPP, Flowtable, AF_XDP, CAAM, or QAT source; never infer offload from kernel counters alone.
- [ ] **Optional integrations:** Define separate security and operational gates before implementing MCP, remote polling, external export, PWA, or on-demand diagnostics.
- [ ] **Release gates:** Pass target-hardware performance and forwarding no-harm tests, full browser journeys, upgrade/recovery checks, and documentation review.

### Post-`v0.4`

Fleet management, remote-write TSDB export, packet capture, and other features that add remote control or collection scope require a separate threat model and explicit product decision.

## 4. Decision Register

| Decision | Current position | Status / next evidence |
| --- | --- | --- |
| **Template engine** | The prototype uses Go `html/template`; keep it unless a demonstrated need justifies replacement. | **Resolved for current implementation.** |
| **SSE / Datastar** | The prototype uses a custom `/events` SSE protocol and strict CSP. Datastar appears in target architecture docs but is not a dependency. | **Open for target architecture.** Compare required behavior and payload before adopting; do not add `unsafe-eval` without a pinned-version security review. |
| **Authentication on VyOS** | The prototype has `vyos` and `mtls` modes and delegates OS verification through the probe helper; it avoids linking PAM into the static binary. | **Implemented, platform validation open.** Verify operator-group semantics, reverse-proxy identity, socket permissions, and behavior on supported images. |
| **ASK2 data contract** | Prefer a supported Generic Netlink ABI; legacy debugfs must remain an explicitly guarded fallback. | **Open.** Confirm family/attribute semantics and reset behavior on the target hardware before treating offload ratios as authoritative. |
| **VyOS source compatibility** | The [Collector Source Map](architecture/collector-source-map.md) maps current upstream source paths but flags image-specific details that still need confirmation. | **Open release gate.** Capture and test supported-version fixtures on actual VyOS images. |
| **Native `service dashboard` node** | The installer and systemd path are the current deployment mechanism; the CLI tree in [Deployment](architecture/deployment-and-packaging.md) is illustrative. | **Deferred.** Revisit only after the package and supported-image contract is stable. |
| **Navigation taxonomy** | Target is four cross-tree lenses (`overview`, `wan`, `hosts`, `log`) above the installed, configured VyOS tree; Operate and read-only Configure share selection. Existing HTTP routes remain stable until an implementation migrates them. | **Target spec updated; implementation open.** The prototype still uses the earlier eight-section rail. Validate metadata loading, supported leaves, root ordering, CLI output, and usability across supported images. See [VyOS-Native IA Research](reviews/vyos-native-ia-research.md); the earlier scenario research remains useful but its rail is superseded. |
| **Merged Clients index** | One device record from Kea leases and reservations, ARP/NDP, local DNS names, and OUI vendors, shared by the Clients pages, search, and the Overview. | **Open.** Define the merge key and conflict rules; fixture-test DHCP-only, ARP-only, and static hosts. |
| **Scheduled checks and outbound traffic** | Speedtest (one provider), public-IP echo, DNSSEC, RBL, and an off-box exposure scan run on schedule, are configured outside the GUI, shown read-only in Settings › Checks, and never run on page load. | **Open.** Needs a decision on which checks are on by default, which leave the router, and how results are retained. On-box speedtests read low; prefer a LAN runner. |
| **Reachability probe scope and cadence** | Probe the ISP first hop plus at least two anycast targets per family; the research suggests `1 s` per target while Diagnostics specifies `10 s` and `≤ 8` targets. | **Open.** Measure `A72` cost and flash/CPU impact before choosing; start with pfSense `dpinger` thresholds. |
| **Top-talker accounting cost** | ctnetlink with `nf_conntrack_acct=1` (or per-host nftables counters) at `1–2 s`. | **Open.** Profile on LS1046A with 50k flows; the Space-Saving sketch bounds memory, not CPU. |
| **New persisted stores** | Outage intervals, public-IP changes, first-seen MACs, and per-host daily byte totals. | **Open.** Size against the `vyview.ring` retention budget and the flash-write measurement. |
| **MCP configuration writes** | Target design requires native `set → commit-confirm → save`, rollback protection, and complete audit logging. | **Not implemented.** Requires a dedicated threat model and write-safety test suite before enabling. |

## 5. Risk Register

| Risk | Mitigation | Owner |
| --- | --- | --- |
| VyOS op-mode / FRR JSON drift across releases | Prefer kernel netlink, `/proc`, `/sys`, and local sockets; versioned tolerant parsers with golden captures for supported releases. | Dev |
| Datastar CSP surface if adopted | Keep current strict CSP unless adoption is approved; review the pinned SDK and statically validate expressions before changing policy. | Dev / Sec |
| eMMC flash wear on embedded routers | Keep hot data in RAM, batch persistent writes, measure host writes on hardware, and support Compact profile / external `--data-path`. | Arch |
| `CAP_NET_ADMIN` privilege surface | Isolate `vyview-probe`, constrain the RPC and netlink message allowlists, and fuzz decoders. | Arch / Sec |
| ASK2 ABI churn or misleading counters | Prefer stable Generic Netlink; guard legacy debugfs; report unknown/unavailable rather than a fabricated percentage. | Arch / ASK2 |
| BMan buffer-pool exhaustion | Surface measured free capacity and correlate source-split drops; validate thresholds on the target platform. | ASK2 |
| Household / OT client privacy | Default to top-N plus `other`, zero DNS query logging, bounded retention, and explicit `privacy.per_client` modes. | Owner |
| Unverified hardware and deployment assumptions | Treat source maps, estimates, and illustrative unit/config examples as unverified until tested on each supported VyOS image. | Dev / Arch |

See [Performance & Testing](architecture/performance-and-testing.md) for quantitative budgets and their required measurement methods. Budgets remain targets until measured.
