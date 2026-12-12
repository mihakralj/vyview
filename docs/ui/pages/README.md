# Page Specifications

> Standardized specifications for every operational page in vyview. Each spec defines the primary operator question, required layout and views, data sources and cadences, and UX/consistency constraints. The four lenses, available operational sections, Configuration, and Settings share one navigation stack. Configuration contains the saved VyOS tree; page filenames are stable spec identifiers, not a navigation hierarchy.

These are **target behavior specifications**, not an implementation inventory. The [roadmap](../../roadmap.md) records delivery status; a feature is not considered implemented merely because it appears below.

---

## Common Page States & Error Rules

Every page inherits these baseline behaviors:
- **Capability-driven rendering:** Support software-only, virtualized, and hardware-accelerated VyOS without assuming a reference board's peripherals. Show a sensor field, KPI, chart, hardware tab, or navigation/search entry only when its required source provides valid data.
- **Unavailable readings:** Hide unsupported, absent, unreadable, or expired sensor readings, including sensors that previously worked. Do not retain dimmed last-good values as current, render missing values as zero, or replace hidden measurements with permanent "Unavailable" cards. Restore a reading when its source becomes valid again.
- **Measured zero and partial data:** Zero watts, zero degrees, zero errors, and zero active flows are valid measurements. Track presence separately from value. An optical module reporting only temperature must not acquire invented voltage, bias, power, or alarm limits.
- **Empty states:** A successful query with no entries is distinct from an unavailable source. Keep a useful empty state for supported collections; omit unconfigured hardware-specific sections. A directly requested unavailable view returns not found; an already-open live view clears its readings and explains the loss of source.
- **Stale detection:** A known collection failure hides affected readings on the next update. If freshness expires (`age > 2 × cadence`), readings are unavailable rather than indefinitely current. Deliberately paused historical views remain explicitly paused, never presented as live.
- **Source & partial failures:** Hide only affected sensor fields, preserving independently valid readings. Collector health/logs may explain failures and last-success times without displaying stale readings as current. Navigation and streamed fragments must follow the same capability state.
- **Parser hygiene:** Prefer kernel netlink, `/proc`, `/sys`, and structured JSON sockets; cover text fallbacks with release-specific parser mappings and golden tests.
- **Chart integrity:** Every page follows the shared [chart selection and integrity contract](../dashboard-features.md#3-chart-selection-and-integrity) and [visual chart-craft rules](../design-system.md#7-chart-craft). A visualization does not create support for an unavailable source.

Each page spec uses the same contract: its heading names the operator question and route; **Layout & Key Views** defines the required presentation; **Data Sources & Cadence** defines preferred sources and target refresh rates; **UX & Consistency Constraints** captures page-specific invariants and cross-page reconciliation. When a capability or source is unsupported, unconfigured, or unavailable, follow the shared state rules above rather than inventing data.

*(For original brief field tables, consult [brief-extracted.txt](../../reference/brief-extracted.txt) and the [Design Brief PDF](../../reference/VyOS-ViewOnly-Dashboard-Design-Brief.pdf).)*

---

## Page Index

The [Information Architecture](../information-architecture.md#3-lens-and-tree-mapping) maps these page specs to the four lenses and VyOS tree paths. Page specs include release goals beyond the preview. File numbers are stable identifiers, not navigation order.

1. [Overview](01-overview.md) — *"Is the internet working, and is it me or the ISP?"* → *"Why is it slow, and who is using it?"* → *"Where is device X?"*
2. [Interfaces List](02-interfaces-list.md) — *"Are links up, at what speed, and how are they structured?"*
3. [Interface Detail](03-interface-detail.md) — Deep per-port telemetry (Overview, Counters, Optics, Addresses, Queues, Config)
4. [Traffic & Clients](04-traffic-clients.md) — Hosts lens (merged device index, top talkers, new devices, usage); conntrack and NAT mapped to their VyOS tree paths
5. [Routing](05-routing.md) — Per-VRF RIB/FIB, longest-prefix lookup, BGP, OSPF, BFD, and policy routing
6. [Firewall & NAT](06-firewall-nat.md) — Zone policy matrix, dense rule table, **Firewall Security Check**, NAT, and flowtables
7. [VPN](07-vpn.md) — WireGuard (`wgfp_rx`), IPsec (VICI + `xfrm` + CAAM), OpenVPN, and optional overlay VPNs
8. [Services](08-services.md) — Podman containers, control-socket health, Kea DHCP, PowerDNS, chrony/PTP, SSH, LLDP, DDNS, SNMP
9. [QoS](09-qos.md) — Ingress & egress CAKE/FQ-CoDel shapers, all tins, ECN vs. drops, offload bypass, bufferbloat grade
10. [Dataplane / Acceleration](10-dataplane.md) — Unified capability-detected acceleration tree (`ASK2`, `VPP`, `Flowtable`, `AF_XDP`, `CAAM`, `QAT`)
11. [System](11-system.md) — CPU heatmap, PSI, available thermals, translated eMMC wear, boot images, `softnet_stat`, and self-health
12. [Configuration](12-configuration.md) — Collapsible config tree, single `set` block, labelled addition/removal diff, audited commit history, CLI cheat sheets
13. [Logs & Events](13-logs-events.md) — Severity-stacked histogram, severity/unit filter chips, journal tail, curated 30 d event timeline
14. [Health & Alerts](14-health-alerts.md) — Engaged vs. past alerts, operational checks, and **Read-Only Security Check**
15. [Diagnostics](15-diagnostics.md) — Step-by-step WAN connectivity chain and scheduled probe trends
16. [Topology](16-topology.md) — Layered L2/L3 network map with LLDP nodes, zone shading, speed/load colors, and MRP rings
17. [Settings](17-settings.md) — Appearance, units, timezone/clock, read-only Checks, thresholds, retention summary, `/metrics`, and MCP status
18. [Redundancy](18-redundancy.md) — *"If something fails, what takes over?"* (VRRP, `conntrack-sync`, WAN failover, MRP rings)
19. [AI Diagnostics](19-ai-diagnostics.md) — Transient provider credentials, discovered models, preset/custom prompts and optional minimized-context preview; advisory only
20. [WAN](20-internet.md) — Reachability attribution (ISP / upstream / local), throughput and usage, outage history, public IP, speed tests, and WAN link state
