# Overview

> **Primary Questions:** *"Is the router healthy?"*, *"Is the WAN up?"*, and *"Which hosts or subsystem need attention?"* · **Route:** `/` (kiosk: `/?kiosk=1`)

---

## Design Rules

Overview is the `overview` cross-tree lens in the [VyOS-native navigation model](../information-architecture.md). It provides a verdict and compact summaries, then links into the WAN and Hosts lenses and configured VyOS roots.

The preview distinguishes `Unknown` from a passing check. It uses dated gateway, upstream and DNS evidence, measured capacity risks, and the current default-route interface; a lone failed internet target is not an outage. Reason timestamps are **observation times**, not a claim about when a condition began. Running-versus-saved parity, dual-stack multi-target coverage, WAN plan percentages and first-seen host history remain release goals.

1. **Keep the CLI context visible.** Show a copyable, non-executing prompt/header with hostname, VyOS and kernel versions, uptime, HA role when available, config-save state, and last refresh.
2. **Verdict is deterministic and explains itself.** Show `Healthy`, `Degraded`, or `Down`; any non-healthy state includes evidence, affected objects, and when it began.
3. **Separate failure from configuration drift.** Unsaved configuration is a visible state warning, not by itself a health-verdict failure. A reliable, imminent `commit-confirm` rollback may affect the verdict because it threatens the running state.
4. **Gate every root and value.** Summaries appear only for configured or explicitly supported runtime roots and valid sources. Never display unavailable hardware, a fabricated zero, or a stale last-good value as current.
5. **Use CLI vocabulary in the interfaces block.** Keep CLI order, column names, and status codes when verified for the installed image. GUI-only values follow a divider and state their source.
6. **Prioritize symptoms and imminent capacity risks.** Reachability failure, DNS failure, HA split, and a required service failure can affect the verdict. Conntrack above `90 %`, increasing early drops, and a DHCP pool above `90 %` are imminent-capacity exceptions. Other cause metrics, including disk usage, explain evidence but do not independently imply router failure.
7. **Scheduled checks never run on page load.** Their schedules are configured outside the UI and displayed read-only in [Settings › Checks](17-settings.md). A check that has not run is `Not run`, not passing.
8. **Live first.** Default windows are `10m`, `1h`, and `24h`; `30d` belongs in the relevant detail view.
9. **Proportions when useful.** Show talkers as share of WAN capacity, DHCP pools as percent used, conntrack as percent of `nf_conntrack_max`, and throughput as percent of configured plan speed. Retain accessible exact values.
10. **No traffic-generating checks on page load.** Any active probes or external checks run only on a configured schedule.

---

## Layout & Key Views

The overview uses the same cross-tree lenses as the navigation. It does not duplicate every detail view as a standalone product section.

```mermaid
flowchart TB
    H["Prompt header: hostname, versions, uptime, selected path, HA and config state"]
    V["Deterministic verdict: state, reasons, evidence links, since"]
    subgraph A["Row A"]
        W["WAN lens summary"]
        HS["Hosts lens summary"]
    end
    subgraph B["Row B"]
        I["interfaces: CLI-shaped live table"]
        L["log: latest curated events"]
    end
    R["Compact status lines for configured and supported roots"]
    H --> V --> A --> B --> R
```

### 1. Prompt Header

Show a copyable prompt line and system identity: hostname, VyOS version, kernel, uptime, HA role (only when configured and sourced), running-versus-saved config state, and last-refresh time. Display `strip-private` only if a verified, local presentation-only implementation exists; it must not alter stored data.

### 2. Verdict

- **State:** `Healthy`, `Degraded`, or `Down`. For `Degraded` or `Down`, show up to three plain-language reasons, each linked to its evidence and object path, plus a timestamp with timezone.
- **Symptoms:** Multi-target reachability, DNS failure, HA split, and required configured-service failure are examples of symptoms. A single failed external target is not sufficient.
- **Imminent capacity:** Conntrack above `90 %`, increasing conntrack early drops, and a DHCP pool above `90 %` may move the verdict. Disk, CPU, memory, temperature, NIC, certificate, or sensor readings are supporting evidence unless a separately specified symptom rule applies.
- **Configuration state:** Show `Saved` or an unsaved-change warning, linked to the read-only [Configuration](12-configuration.md) view. Do not equate ordinary unsaved changes with degraded health. Show a `commit-confirm` countdown only if a reliable source provides it; imminent rollback may be a verdict reason.
- **Starting network thresholds:** Latency `200 ms` warn / `500 ms` down; loss `10 %` warn / `20 %` down. These are initial targets, not verified defaults for every environment.
- **HA:** When configured and sourced, show role and peer state. A split-brain condition or unexpected transition is a symptom.
- The verdict is not a security guarantee. [Health & Alerts](14-health-alerts.md) contains the detailed checks and read-only Security Check.

### 3. Row A: WAN and Hosts

#### WAN

Answer *"Is it the router, the ISP, or upstream?"* using the `wan` lens:

- IPv4 and IPv6 per-target reachability for the ISP first hop and at least two anycast targets per family, when those probes are configured and valid.
- Loss, RTT, jitter, and loaded-latency delta when utilization is above `70 %`.
- Live RX/TX, with plan percentage when configured and raw `bps`/`pps` available as exact values.
- Compact outage state, public address/change age, and CGNAT indication where sourced.
- Last scheduled speed test with timestamp and router-originated/LAN-runner context.
- Lease, PPPoE, or tunnel exception only when near expiry, recently reconnected, or down.
- Link to [WAN](20-internet.md) and its reachability chain in [Diagnostics](15-diagnostics.md).

Do not force a public IP, speed test, or lease card when the platform or configured source does not provide it. Secondary links show explicit `Standby` or `Down` only when that state is known.

#### Hosts

Answer *"Which devices are active, new, or using bandwidth?"* using the `hosts` lens:

- Active IPv4/IPv6 hosts and `new in 24 h` when the required lease/neighbour sources are available.
- Top five live talkers with hostnames and percent of WAN capacity, plus `10m` / `1h` / `24h` windows.
- Device links resolve to the shared host identity used by [Traffic & Clients](04-traffic-clients.md).
- Report Wi-Fi only when a local Wi-Fi or access-point integration supplies it.

### 4. Row B: Interfaces and Log

#### Interfaces

Show a compact live `show interfaces`-aligned table in CLI order. Include interface name, link state, negotiated speed, and the installed image's verified status codes and columns. Child interfaces remain grouped under their parent. Surface non-up states and incrementing/nonzero errors clearly; show optics only where the module and source provide valid readings. Link to [Interfaces](02-interfaces-list.md) and [Interface Detail](03-interface-detail.md).

The physical front-panel strip and detailed optics belong in the interface views, not in an assumed hardware inventory on Overview. Do not translate status codes until their meaning has been verified for the image.

#### Log

Show the five most relevant recent events, newest first, with full date/time/timezone, severity, affected config path or stable object ID, and a link to [Logs & Events](13-logs-events.md). Sources may include supported journal events, collector state changes, HA transitions, and configuration commits. Recent events and the `log` lens use one event identity and ordering rule.

### 5. Compact Configured-Root Summaries

Below the two primary rows, show one concise line per configured or explicitly allowed runtime root that has valid data. For example, `protocols` may summarize configured BGP/OSPF peers; `service` may summarize DNS/DHCP/NTP; `firewall` or `nat` may summarize rules and mappings; `system` may summarize resources and conntrack. Each line uses its literal root token, explains non-healthy state, and links to the same tree path and page used elsewhere.

Do not create a fixed set of service/system/security tiles. Omit unconfigured roots and roots without a supported source. A valid empty result is distinct from a missing source and follows the shared [page-state contract](README.md#common-page-states--error-rules).

### Mobile Order

The palette is pinned first, followed by: verdict, wan, log, hosts, interfaces, then compact root summaries. Collapse long summaries without hiding their status or the path to detail. The bottom bar is `overview`, `wan`, `hosts`, `log`, and `more`; see [Information Architecture](../information-architecture.md#activity-rail).

---

## Data Sources & Cadence

Sources are native: netlink, `/proc`, `/sys`, and approved local sockets, per the [Collector Source Map](../../architecture/collector-source-map.md). No collector calls a VyOS op-mode wrapper or a shell. Cadences are design targets; the cost on supported router hardware must be measured before commitment.

| Data | Source | Cadence |
| --- | --- | --- |
| Reachability (ISP hop, two anycast targets per family) | Own ICMP/UDP probes | Target `1 s` per target; Diagnostics currently specifies `10 s`, open decision |
| Interface rates and link | `RTM_GETLINK` `IFLA_STATS64` / `/sys/class/net/*/statistics` | `1 s`; chart fast loop is separately budgeted |
| Outage history | Persisted probe-state transitions | On change |
| Public IP | Netlink; external HTTPS/STUN echo only when required to identify external address/change | Netlink event-driven; echo `5–15 min` when required |
| Speed test | One scheduled provider, preferably a LAN host/container runner | Daily, off-peak |
| Hosts | `RTM_GETNEIGH` plus Kea control socket for leases/reservations | `5–10 s` |
| New devices | First-seen MAC store | Event-driven |
| Top talkers | Bounded ctnetlink accounting or per-host nftables counters | `1–2 s`, subject to profiling |
| Events | `journald` and collector state changes | Event-driven |
| DNS | PowerDNS recursor control socket | `5–10 s` |
| DNSSEC | Synthetic known-signed and known-bogus lookups | Hourly |
| DHCP pool usage | Kea control socket (`stat-lease4-get`) | `30 s` |
| VPN | WireGuard genetlink / VICI socket | `5 s` |
| NTP | chrony cmdmon socket | `60 s` |
| Routing | FRR local sockets (JSON) | `10–30 s` |
| HA | keepalived signals plus `conntrack-sync` stats | Event-driven plus `10 s` |
| Firewall drops | nftables counters or `nflog` | `5 s` |
| Forwards / UPnP | NAT config, nftables DNAT counters, `miniupnpd` lease file | `30 s` |
| External exposure / RBL | Off-box scan / DNS blocklist lookup | Scheduled, never on page load |
| CPU, PSI, memory | `/proc` | `2 s` |
| Thermals | `hwmon` | `30 s` |
| Disk | `statfs` | `5 min` |
| Config state | Commit event plus running/saved config comparison | Event-driven plus `60 s` |
| Port errors and optics | ethtool netlink statistics / module EEPROM | `5 s` deltas / `60 s` |

Persisted stores required by the Overview include outage intervals, public-IP changes, first-seen MACs, and per-host daily byte totals. They must fit the `vyview.ring` retention budget (see the [roadmap](../../roadmap.md#4-decision-register)).

---

## UX & Consistency Constraints

- Every figure reconciles with its destination view (**One Truth**), including host counts, pool utilization, interface errors, and conntrack percentage.
- The first viewport identifies health state and a current WAN failure without requiring a scan of all root summaries.
- CLI output and copied prompt lines are never executed by the browser or server.
- Keep accessible text and exact values alongside color, icons, or status codes.
- Scheduled-check summaries state when a check last ran; a check that has never run is not passing.
- Original field table: [brief-extracted.txt](../../reference/brief-extracted.txt) (pp. 14–15).
