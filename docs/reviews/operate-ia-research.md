# Operate IA Research: What Home-Router Users Check

> Historical, non-normative digest of the research report *"vyview Operate IA: What Home-Router Users Actually Check, and How to Order the VyOS Overview"*. Its scenario evidence remains useful, but its eight-section question-ordered rail is superseded by the [VyOS-native navigation target](../ui/information-architecture.md) and [Overview](../ui/pages/01-overview.md). This page records the original evidence and its limits.

---

## 1. Finding

Home and prosumer router users ask three questions, in this order:

1. *Is the internet working, and is it me or the ISP?*
2. *Why is it slow, and who is using it?*
3. *Where is device X?*

The earlier Overview and navigation were ordered by subsystem, as in OPNsense, pfSense, and MikroTik. Consumer products (eero, Firewalla, UniFi) are ordered by user question. The earlier recommendation adopted a question-ordered Overview and eight-section rail. That rail has since been superseded as the target taxonomy by a VyOS-native configuration tree with four cross-tree lenses; the question-order evidence still informs those lenses and the Overview.

## 2. Evidence Base and Limits

The ordering is **triangulated, not measured**. It rests on:

- Home-network HCI studies: Grinter et al., Poole et al. (DIS 2008), and Chetty et al. (*"Who's hogging the bandwidth"*, CHI 2010; Kermit, CHI 2011, 10 households).
- Vendor default landing pages and tab structures.
- Recurring forum questions and complaints raised when a feature was removed.

Findings that carry design weight:

- Troubleshooting is the core job. Household members who are not the administrator still need a plain answer to *"is it broken"*.
- Live views beat history. Kermit users opened *last 10 minutes* about 7 times, *last hour* 6 times, and *last day* 5 times. Default windows are `10m`, `1h`, `24h`; `30d` is a drill-down.
- Top talkers read better as a **share of WAN capacity** than as raw bit rates.
- The interface must separate ISP-side faults from LAN-side faults.

Caveats:

- The claim that Pi-hole's most common issue is DNS-related comes from a blog.
- Some Firewalla details come from a third-party guide.
- The `A72` cost of conntrack top talkers and on-box speedtests is a design estimate. Profile before committing to cadences.
- A hardware offload ratio may not be observable on LS1046A; the observable path may be software flowtable offload only.
- OPNsense documents no numeric `dpinger` defaults; the thresholds below are pfSense's.
- Wi-Fi management and parental controls are out of scope (read-only product). Link to the access-point controller instead.

## 3. Scenario Tiers

Tier A is weekly or incident-first, B is monthly, C is rare.

| # | Scenario | Tier | Served by |
| --- | --- | --- | --- |
| 1 | Internet down: me or ISP? | A | Overview verdict, Internet tile |
| 2 | Why slow? | A | Internet tile, Clients tile, Internet › Reachability |
| 3 | Which device is IP X? | A | `Ctrl+K`, Clients › All Devices |
| 4 | Top talkers | A | Clients tile, Clients › Top Talkers |
| 5 | New or unknown device | A/B | Clients tile (new in 24 h), Clients › New Devices |
| 6 | Am I getting the speed I pay for? | B | Internet tile (plan %), Internet › Speed Tests |
| 7 | DNS or firewall breakage | B | Services tile, Services › DNS, Security › Firewall Log |
| 8 | Did the firewall block X? | B | Security › Firewall Log (*explain this drop*) |
| 9 | Port forward / exposure | B | Services tile chip, Security › Port Forwards & UPnP |
| 10 | Is the VPN up? | B | Services tile, Services › VPN |
| 11 | Public IP change / DDNS | B | Internet › Public IP |
| 12 | DHCP pool full | B | Services tile (worst pool), Services › DHCP |
| 13 | Proof of ISP outage | B | Internet › Outage History |
| 14 | Per-device monthly usage | B | Clients › Usage History |
| 15 | Box health | B/C | System row, System › Resources |
| 16 | Updates | C | System › Updates, updates chip |
| 17 | Unsaved config | C routine, A after a change | Verdict strip, System › Configuration |
| 18 | HA failover | C frequency, A severity | Header HA badge, Verdict strip, Network › Redundancy |
| 19 | BGP / OSPF | C | Services › Routing (only if configured) |
| 20 | NTP | C | Services tile chip |
| 21 | DNSSEC | C, very rare | Exception chip, Security › Exposure Checks |
| 22 | RBL | C, very rare | Exception chip, Security › Exposure Checks |
| 23 | Wi-Fi | Out of scope | Link to AP controller |
| 24 | Pause a device / parental controls | Out of scope | Not offered (read-only) |

## 4. Proof Points Recorded

- **Probing.** A single probe target produces false *down* alarms (UniFi). Probe the ISP first hop plus at least two anycast targets per address family so the verdict can say *ISP*, *upstream*, or *local*. Starting thresholds follow pfSense `dpinger`: latency `200 ms` warn / `500 ms` down, loss `10 %` warn / `20 %` down, probe interval `500 ms`, loss interval `2000 ms`, averaging window `60000 ms`, alert interval `1000 ms`, 1-byte payload. OPNsense 23.7 changed `dpinger` so it no longer triggers alarms on its own; vyview's verdict engine owns alerting.
- **Speedtests.** On-box tests read low because the router CPU is the bottleneck (reports of `108–320 Mbps` on the router against about `950 Mbps` from clients), and Ookla returns intermittent `403` responses. Run one provider on a schedule (daily, off-peak, preferably from a LAN host or container), drop Fast.com (needs a headless browser), and label results *router-originated*.
- **Top talkers.** The most-missed feature when removed (OPNsense 2020; OpenWrt `nlbwmon` versus `iftop`). A conntrack collector can supply live rates and per-period totals from one source.
- **Device lookup.** Needs ARP/NDP merged with Kea leases and reservations. pfSense's lease online flag is *"not always a reliable indicator"*, so vyview shows lease state and neighbour state separately.
- **Alerting (Google SRE).** The verdict moves to Degraded or Down on **symptoms** only: reachability, loss or latency beyond threshold, DNS failing, HA split, a service down. Cause metrics explain a verdict. Exceptions are imminent causes: conntrack above `90 %` and disk above `90 %`.
- **Visualization.** Few's *single screen, at a glance* and Shneiderman's *overview first, zoom and filter, then details on demand*.
- **Positioning.** vyview competes with Grafana and `node_exporter` boards on VyOS. Its edge is answering questions (verdict, search, explanations), not drawing more charts.
- **RBL.** Spamhaus PBL covers almost 40 % of routable IPv4 space by design. Ignore PBL return codes `127.0.0.10` and `127.0.0.11`; alert only on SBL, XBL, and CSS, and only when the router hosts mail.
- **WireGuard staleness.** A peer is stale when its last handshake is older than `3 min` while traffic is expected (Rekey-After-Time `120 s`, Reject-After-Time `180 s`; idle peers do not re-handshake).

## 5. Verdicts on the Earlier Overview Candidates

| Earlier candidate | Verdict | Where it lives now |
| --- | --- | --- |
| Status banner | Keep, enrich | Verdict strip: HA role, *since*, evidence links, symptom-only rules |
| Internet reachability | Keep | Internet tile, row 1 |
| WAN quality | Merge | Internet tile, plus loaded-latency delta when utilization `> 70 %` |
| WAN throughput | Keep, reframe | Live RX/TX as `%` of plan; `24h`/`30d` totals move to Internet › Throughput & Usage |
| Public IPv4/IPv6 | Compress | IP, *changed N days ago*, CGNAT chip; ASN and rDNS move to Internet › Public IP |
| Active DNS | Compress | One Services line |
| DHCP pool health | Compress | Worst pool only |
| Port forwards & UPnP | Chip | Red if UPnP is active or a new mapping appears |
| Physical port strip | Keep, demote | Ports row at the bottom |
| VPN & tunnels | Compress | *WG 4/5 peers fresh* |
| CPU, RAM, PSI | Keep | System row |
| DNSSEC | Demote | Hourly scheduled check, visible only on failure |
| RBL | Demote | Weekly, off-box; exception chip |
| External open ports | Demote | Off-box scheduled diff against the allowlist, in Events and Security |
| Firewall drops | Demote | Sparkline in Security; alert only on LAN-sourced spikes or sudden rate change |
| Offload ratio | Move | Network › Ports & Optics (performance) |
| Bandwidth benchmarks | Reduce | One provider, scheduled, one *last test* line |
| NTP | Chip | Red only if unsynchronized or offset `> 100 ms` |
| WAN lease / tunnel state | Exception line | Internet tile, only when the lease has `< 10 %` of its lifetime left, PPPoE reconnected recently, or the tunnel is down |
| System identity | Move | Header |
| Thermals | Exception chip | System row |
| NIC errors | Badge | Port strip |
| Conntrack `%` | Move | System row; verdict-level above `90 %` |
| Storage and config state | Split | Disk `%` in System row; saved/unsaved config is a verdict warning linking to the diff |
| LAN and top talkers | Promote | Clients tile, row 1 |
| Routing and daemons | Conditional | Routing only if configured; service health feeds the verdict |
| *Added:* `Ctrl+K` answer cards, Clients tile, Recent Events, outage history, updates chip | Add | See [Information Architecture](../ui/information-architecture.md) |

## 6. Design Rules Adopted

The scenario and Overview rules that remain in force are reflected in [Overview](../ui/pages/01-overview.md#design-rules) and the [Information Architecture navigation contract](../ui/information-architecture.md#1-navigation-contract). The former eight-section rail is historical, not normative.

1. Order by question, then severity.
2. Symptoms drive the verdict; causes are evidence. The verdict names the symptom and the top suspected cause.
3. Render low-value checks (DNSSEC, RBL, external scan, NTP, NIC errors, optics, firmware) only as exceptions.
4. Scheduled checks are configured outside the GUI, shown read-only in **Settings › Checks**, with results in Events and, on failure, in the verdict.
5. Live first; `10m` / `1h` / `24h` windows; `30d` as a drill-down.
6. Proportions over raw numbers.
7. Every Overview tile is computable from in-kernel state or cheap local sockets at `1–5 s`; anything that generates traffic runs on a schedule.

## 7. Reconciliation With Existing Policy

The report is written for a general router audience, so several suggestions were adjusted to vyview's constraints:

| Report suggestion | Adopted form |
| --- | --- |
| Poll `vtysh`, `chronyc`, `ethtool -S`, `rec_control get-all` | Use the native sources in the [Collector Source Map](../architecture/collector-source-map.md): FRR vty sockets, chrony cmdmon socket, ethtool netlink, recursor control socket. No collector shells out to op-mode wrappers. |
| Settings › Checks as an editable form | Read-only display. Schedules, targets, plan speed, and the expected-ports allowlist live in vyview's runtime configuration, consistent with *thresholds are configured outside the GUI*. |
| On-demand ping, traceroute, speedtest | Not offered in the web UI. They remain MCP-only, gated, and audit-logged, as in [Diagnostics](../ui/pages/15-diagnostics.md). |
| `1 s` probe cadence per target | Recorded as a target; the current Diagnostics spec uses `10 s`. Open decision in the [roadmap](../roadmap.md#4-decision-register) pending A72 measurement. |
| Persisted histories | Four new stores (outage intervals, public-IP changes, first-seen MACs, per-host daily byte totals) must fit the `vyview.ring` retention budget. Open decision. |
| Scheduled external echo, off-box scan, RBL lookups | New outbound collection scope. Each is opt-in, scheduled, never run on page load, and disclosed in Settings › Checks. |

## 8. Out of Scope

Wi-Fi client management, parental controls, device pausing, and any action that mutates the router. These are linked out or left to VyOS itself.
