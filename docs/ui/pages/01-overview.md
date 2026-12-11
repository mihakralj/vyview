# Overview

> **Primary Question:** *"Is everything OK, and what changed?"* · **Route:** `/` (kiosk: `/?kiosk=1`)

---

## Layout & Key Views

Designed around the question *"Is everything OK, and what changed?"* with **no generic "Records" scaffolding**. At `1440 × 900`, prioritize the health summary, WAN diagnosis, and recent change evidence; do not shrink text or cards to force every widget into the first viewport. Supporting detail may continue below the fold.

- **Top-Bar Health Pill & Plain-Language Summary:** Active warnings and alerts surface in the top-bar Health pill alongside a single plain-language health sentence linking directly to [Health & Alerts](14-health-alerts.md). Name up to three highest-priority reasons and link each to its evidence; do not imply a security guarantee from a summary score.
- **WAN Status Card:** Displays link state, IPv4/IPv6 addresses, gateway, RTT/loss/jitter with a short per-WAN trend, explicit lease wording (`"Lease 21 h remaining"` vs. total duration), failover state, and 1-click entry to the step-by-step *"Why is my internet not working?"* chain in [Diagnostics](15-diagnostics.md). Secondary standby or down WAN links (e.g., `pppoe0`) must show an explicit `"Standby"` or `"Down"` colored dot + label rather than `"–"` with a neutral dot.
- **HA and Configuration State:** When configured and supported, show a compact VRRP role/VIP/peer-health summary and last transition, plus running-versus-saved configuration state and last commit. Label heuristic config-drift detection as such. Show a `commit-confirm` countdown only when a reliable source provides it; otherwise say it is unavailable. Link these summaries to [Redundancy](18-redundancy.md) and [Configuration](12-configuration.md).
- **Hero Throughput Chart:** Scroll continuously between `200 ms` (5 Hz) netlink samples on both Overview and its kiosk view, following the [shared live chart behavior](../dashboard-features.md#1-interactive-behaviors). Keep tier history, event annotations, anomaly band, synchronized cursor, and export. Label directions in human **Download / Upload** terms (not ambiguous per-interface `↓/↑` where LAN `↑` means download) and explicitly note when LAN throughput exceeds WAN throughput due to local NAS or inter-VLAN traffic.
- **Seven Unambiguous KPI Cards:** CPU (`> 80%` for 5 min warns; include softirq/PSI context in details), memory (show available and total), temperature (explicit sensor name: CPU / PCB / SFP), conntrack (`12.4k of 262k`; warns `> 75%`, crit `> 90%`, with nonzero `early_drop` / `insert_failed` deltas), clients (report `"Wi-Fi"` only when backed by local Wi-Fi or AP integration, disclosing the source), VPN, and optional Acceleration/Offload (explicitly stating whether `%` counts flows, packets, or bytes). Surface storage capacity and eMMC wear in a compact secondary resource summary linked to [System](11-system.md), not as an eighth KPI. Keep all secondary to the health summary and WAN diagnosis; show them together only when they remain legible at the selected density and viewport.
- **Linked Top Talkers & Recent Events:** Top 5 clients + `other` (each linking directly to client detail) and the 10 most recent events with full date + time + timezone timestamps linking to their affected objects. Sparklines retain peak and p95 context where the stored rollup supports it. Surface the most relevant recent change in the initial overview; retain the full event list as supporting content below or behind its linked view.

---

## Data Sources & Cadence

- **Throughput chart & per-core CPU:** `200 ms` (5 Hz) fast loop (`RTM_GETLINK` `IFLA_STATS64`, `/proc/stat`); the only 5 Hz elements on this page.
- **All other cards:** `1 Hz` batched patch with smooth value transitions, per the [refresh cadence policy](../dashboard-features.md#1-interactive-behaviors).
- **WAN state & probes:** Link/failover state `5 s` (plus event-driven `rtnetlink` flaps); gateway RTT/loss/jitter derived from fixed-target probes at `10 s`.
- **KPIs & events:** Source collection and rollup cadence is `5–10 s` or event-driven. The latest values may be patched at the page's `1 Hz` presentation cadence; do not imply that a slower source was freshly collected.

---

## UX & Consistency Constraints

- Never place `"On this page → Links"` anchor items inside the left application rail.
- Every KPI figure must reconcile identically with its destination page (**One Truth**).
- The first viewport must make the health state, any current WAN failure, and the most relevant recent change easy to identify without reading the full KPI grid. Validate this hierarchy at desktop and mobile sizes; do not meet it by reducing the specified type or control sizes.
- HA and configuration summaries and the expanded resource context are secondary. Omit or move them below the fold if they compromise the health, WAN, and recent-change hierarchy.
- Original field table: [brief-extracted.txt](../../reference/brief-extracted.txt) (pp. 14–15).
