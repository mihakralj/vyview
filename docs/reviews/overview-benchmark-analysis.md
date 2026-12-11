# Overview Benchmark Analysis

> Source: external brief "vyview Home Dashboard: Benchmark Against Router, Firewall, Traffic and Infra UIs, With Prioritized Improvements", supplied 2026-12-11 and stored verbatim in [`../reference/overview-benchmark-brief.txt`](../reference/overview-benchmark-brief.txt). This note compares it with the current [Overview spec](../ui/pages/01-overview.md) and condenses what is actionable. The brief's author could not read `docs/ui/pages/`, so its "documented Overview" column was reconstructed; the comparison below uses the real spec.

> **Disposition:** This is review evidence, not the authority for page behavior. Accepted Overview items are incorporated into the canonical page spec; suggestions to expand the landing-page widget set remain deferred to preserve its hierarchy and performance budget.

## 1. Brief in one paragraph

Landing pages that operators trust (pfSense, OPNsense, UniFi, FortiGate, PAN-OS) lead with a health verdict, WAN quality, HA role, session count and a short event feed; top-N analytics (FortiView, ACC, ntopng) sit on a second screen. The brief recommends a one-screen USE / golden-signals Overview at 1 Hz with eight must-have cards (M1–M8), seven should-have (S1–S7), and six nice-to-have (N1–N6), plus a cadence policy and anti-patterns.

## 2. Coverage against the current Overview spec

| Brief item | Current spec (`01-overview.md`) | Verdict |
| --- | --- | --- |
| M1 Verdict strip with up to 3 reasons | Health pill and sentence with up to three linked reasons | Covered |
| M2 WAN quality (addresses, gateway, RTT/loss/jitter, failover) | WAN card with addresses, gateway, RTT/loss/jitter trend, lease, failover, diagnosis entry | Covered |
| M3 VRRP / HA role, VIP, priority, last transition | Conditional compact role/VIP/peer-health summary and last transition | Covered when configured and supported |
| M4 USE row: per-core CPU with softirq, load, PSI, MemAvailable, storage and eMMC wear, temperature | Seven KPI cards with softirq/PSI context and a secondary storage/wear summary | Partially covered; resource details stay secondary and link to System |
| M5 Conntrack gauge with drop/early_drop/insert_failed deltas | Conntrack KPI with occupancy and nonzero `early_drop` / `insert_failed` deltas | Covered |
| M6 Interface table with utilization %, error/drop deltas, 60 s sparkline | Not on Overview (lives in Interfaces list) | **Gap** (optional compact table) |
| M7 Events feed (10–20) | 10 most recent events with full timestamps and links | Covered |
| M8 Config state: unsaved flag, last commit, commit-confirm countdown | Conditional running-vs-saved state and last commit; countdown only from a reliable source | Covered with source/availability caveat |
| S1 Routing summary (BGP/OSPF neighbors, route count) | Not on Overview | Gap (should-have) |
| S2 VPN peers up/total, stale handshake | Not on Overview | Gap (should-have) |
| S3 Top talkers | Top 5 clients + `other` | Covered |
| S4 New devices last 24 h | Clients KPI only | Minor gap |
| S5 Firewall drops/s and top blocking rules | Not on Overview | Gap (should-have) |
| S6 Services row (DNS, chrony, failed units, Kea) | Not on Overview | Gap (should-have) |
| S7 Version, uptime, update available | Not on Overview | Gap (should-have) |
| Cadence: 1 Hz Overview, 5 Hz only on diagnostic pages | Hero chart at `200 ms` (5 Hz) on Overview and kiosk | Resolved: 5 Hz hero chart and per-core CPU only; other cards 1 Hz (see §4) |
| Max/p95 context behind sparklines | Peak and p95 context where the stored rollup supports it | Covered where data is available |
| Explicit "unavailable: reason" per card | Covered by page-wide stale/error rules and demo `unavailable` scenario | Covered; confirm per card |

## 3. Adopt, defer, reject

**Adopted in the Overview spec:**
1. Show an HA/VRRP summary only when configured and supported; use passive state sources and link to Redundancy.
2. Show configuration drift/last-commit context, label heuristic drift explicitly, and show a confirm countdown only when a reliable source exists.
3. Keep softirq/PSI and storage/eMMC context secondary to the seven KPI cards and link to System.
4. Use nonzero conntrack pressure deltas and max/p95 sparkline context where the source rollup supports them.
5. Keep up to three linked reasons in the health summary, and add WAN jitter/trend context without displacing the primary hierarchy.

**Defer (should-have, after the above):** routing and VPN summary tiles, firewall drops sparkline, services row, version/update line, collapsed interface table. Each links to its existing page.

**Reject or out of scope:** on-box nDPI/application identification (export flows to an external collector), drag-and-drop widget grids before defaults are right, per-widget polling endpoints (keep the single SSE stream), gauges for everything, color-only status.

## 4. Open decisions

1. **Overview cadence (resolved).** Decided: `5 Hz` only for immediate feeds that track bursts and current changes (throughput chart, per-core CPU/softirq, queue drops); everything else at `1 Hz` with smooth transitions. Recorded in the refresh cadence policy in [Dashboard Features](../ui/dashboard-features.md) and the Overview spec.
2. **Cadence wording (docs aligned).** The Overview keeps the `200 ms` fast feed for immediate signals and patches other cards at `1 Hz` using the latest available source values. Slower source cadence is called out separately. Historical release-note wording is outside this spec review.
3. **Page count (resolved).** The product specification contains 18 operational pages (`01`–`18`). A smaller view count in a release or prototype describes shipped scope, not a conflicting specification.
4. **Collector paths on VyOS.** VRRP, failover and commit-history commands differ between VyOS 1.4 and 1.5/rolling; verify against the LS1046A rolling image before wiring collectors.

## 5. Benchmark facts worth keeping

| Product | Landing page contents |
| --- | --- |
| pfSense | Widget grid: system info, gateways, interfaces and statistics, traffic graphs, CARP status, IPsec/OpenVPN, services, firewall logs, thermal, disks, NTP. Netgate warns that the dashboard itself raises CPU. |
| OPNsense | GridStack streaming widgets (24.7+); async per-widget fetch caused sluggishness and a 5 s widget-timeout hotfix; layouts were lost on upgrade. |
| UniFi | Subsystem health (WAN, LAN, WLAN, VPN), ISP, public IP, latency, loss, uptime (third-party sourced). |
| FortiGate | Status, Top Usage, Security, System Events dashboards; FortiView top-N on separate dashboards. |
| PAN-OS | General info, system resources and session count, interfaces, last 10 threat/config/system logs; ACC for top-N. |
| ntopng | Landing page is a live traffic snapshot: top talkers, hosts, applications. |
| Proxmox VE | Node summary with CPU, IO delay, load, memory; 9.0 added CPU/IO/memory pressure graphs. |
| OpenWrt LuCI | Status overview first; realtime graphs on a separate page. |
| Firewalla | 24 h traffic graph plus human-readable alarms. |

Frameworks cited: Stephen Few's single-screen "monitoring at a glance" definition, Brendan Gregg's USE method (utilization, saturation, errors), the Google SRE four golden signals, and Shneiderman's overview-first mantra. Gregg's warning that long averages hide bursts motivates the max/p95 recommendation.

## 6. Anti-patterns to avoid (from the brief)

Per-widget polling; live-everything at 5 Hz on the landing page; averages that erase bursts; lifetime error totals instead of deltas; gauges for everything; top-N as the hero; shelling out to op-mode `show` wrappers on a path faster than 10 s; color-only status; cards with no explicit unavailable state.

## 7. Caveats

The brief did not verify Netdata, Uptime Kuma, Homepage/Homarr, TrueNAS, Cockpit, IPFire, Sophos, Untangle, LibreNMS, Zabbix or Grafana dashboards. UniFi and MikroTik details rely on third-party sources. Cost and cadence estimates are engineering judgment, not measurements on LS1046A hardware; profile with the probe's `/metrics` after adding each card.
