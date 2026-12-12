# WAN

> **Navigation lens:** `WAN` · **Primary Questions:** *"Is it me or the ISP?"*, *"How much have I used?"*, and *"Am I getting the speed I pay for?"* · **Route:** `/internet` (preview); `/internet/{subview}` is a target.

The live preview shows the scheduled connectivity chain, probe targets and history, and the kernel default-route interface's measured RX/TX when available. `/diagnostics` remains a direct route to the checks. Billing totals, external address history, and scheduled speed tests below are targets, not measurements supplied by this preview.

---

## Layout & Key Views

The section groups everything that describes the path to the internet. It answers the ISP-versus-local question first, then usage and history. Sub-views:

- **Reachability & Quality:** IPv4 and IPv6 per-target results for the **ISP first hop**, **anycast A**, and **anycast B**, with loss, RTT, jitter, and the loaded-latency delta when utilization is above `70 %`. The attribution line states *local*, *ISP*, or *upstream* and the evidence behind it. Starting thresholds: latency `200 ms` warn / `500 ms` down; loss `10 %` warn / `20 %` down. The step-by-step chain from [Diagnostics](15-diagnostics.md) is embedded here.
- **Throughput & Usage:** Live RX/TX as `%` of the configured plan, then `24 h`, `30 d`, and billing-cycle totals. Windows `10m` / `1h` / `24h`; `30d` is a drill-down.
- **Outage History:** `24 h` outage strip, `30 d` outage list with start, end, duration, and attributed scope, exportable as CSV for ISP disputes. Outage intervals are persisted probe state transitions.
- **Public IP:** IPv4 and IPv6 external addresses, last-changed timestamp, change history, ISP and ASN, reverse DNS, and a **CGNAT** warning when the WAN address is in `100.64.0.0/10` or RFC 1918 space. Persisted public-IP change log.
- **Speed Tests:** One provider, scheduled (daily, off-peak), results labelled **router-originated** with down/up, loaded and unloaded latency, and timestamp. On-box results read low when the router CPU is the bottleneck, so the view says so and prefers a LAN host or container as the runner. No on-demand test button.
- **Link:** DHCPv4 and DHCPv6-PD lease remaining versus total, PPPoE uptime and last reconnect, or WAN tunnel state.

---

## Data Sources & Cadence

- **Reachability:** Own ICMP/UDP probes; target `1 s` per target, subject to `A72` profiling (the current Diagnostics limit is `10 s`).
- **Throughput:** `RTM_GETLINK` `IFLA_STATS64`, `1 s`; totals from the ring tiers.
- **Public IP:** Netlink for the WAN address; an external HTTPS/STUN echo only when the WAN address is private or CGNAT, or to confirm a change, every `5–15 min`.
- **Speed test:** Scheduled, off-peak, one provider; Fast.com is not used because it needs a headless browser.
- **Link:** `RTM_GETADDR` lease metadata, the Kea or DHCP client state, PPPoE interface state; event-driven plus `5 s`.
- **Persisted stores:** outage intervals and public-IP changes, within the `vyview.ring` retention budget.
- All sources follow the [Collector Source Map](../../architecture/collector-source-map.md); nothing shells out to VyOS wrappers.

---

## UX & Consistency Constraints

- Probe targets, schedules, plan speed, and thresholds are configured outside the GUI and shown read-only in [Settings › Checks](17-settings.md).
- Every figure reconciles with the Overview Internet tile (**One Truth**).
- Checks that send traffic off the router are scheduled and never run on page load; unrun checks read *not run*.
- A single failed target never produces a `Down` verdict; attribution requires disagreement or agreement across targets.
- Evidence and caveats: [Operate IA Research](../../reviews/operate-ia-research.md).
