# Diagnostics

> **Primary Questions:** *"Why is my internet not working?"* and *"Is the path to the internet healthy over time?"* · **Route:** `/diagnostics`

> **Navigation:** The step-by-step chain is a `WAN` lens view, alongside [WAN](20-internet.md). Multi-target reachability (ISP first hop plus at least two anycast targets per family) feeds both this chain and the Overview verdict, so the chain can say whether the first failing step is local, ISP, or upstream.

---

## Layout & Key Views

Built around scheduled, fixed-target cached probes (keeping the web GUI strictly read-only; ad-hoc on-demand `ping`/`traceroute` run via the opt-in **MCP** interface):

- **Step-by-Step WAN Connectivity Chain (Top):** Diagnostic chain using canonical healthy/warning/critical tokens with distinct Carbon status symbols and text, highlighting the **first failing step** without relying on red/green discrimination:
  ```text
  Link Up → DHCP / IP Lease → Default Route → Gateway Reachable (RTT/Loss) → DNS Resolving → External Internet Probe
  ```
  Paired directly with recent WAN events and the latest configuration commit so outages correlate with changes immediately.
- **Explicit Probe Context & Historical Trends:** Every probe card states **exactly what it tests** (target IP/host, DNS query name and resolver), the **threshold** it is judged against, **consistent units** (`ms`, `%`, `Mb/s`), **full dated timestamps with timezone**, and **historical trend charts** (latency, jitter, and packet loss over time — never isolated single-point numbers).
- **Path Diffs (`mtr`) & Optional Speed Tests:** Displays `30 d` traceroute hop changes and optional scheduled nightly speed tests (off by default, `90 d` retention).

---

## Data Sources & Cadence

- **ICMP / UDP RTT & loss (`10 s`; target `1 s` for the Overview reachability probes, pending `A72` measurement):** Unprivileged Go ICMP datagram sockets (`ping_group_range`), hard rate-limited (`≤ 1 probe/target per 10 s`, max `8` configured targets).
- **DNS resolution (`60 s`):** Fixed configured test query against local/upstream resolvers.
- **Traceroute (`15 min`):** Allowlisted `mtr --json` against fixed configured targets only (never user-supplied inputs).

### Scheduled WAN speed measurements (planned)

Reuse the Go measurement workers from [mihakralj/ookla-cli](https://github.com/mihakralj/ookla-cli/tree/76df8fde0e3b5b95e777c704e40a29b9b75f3b85), not the `netspeed` executable. Its providers are under Go's `internal/` boundary. Before integration, expose a small public package upstream that accepts a `context.Context` and returns typed results without Cobra, terminal output, or a subprocess. Keep provider-specific protocols and statistics upstream.

| Decision | Requirement |
| --- | --- |
| First provider | Evaluate the compact Cloudflare HTTPS schedule against an operator-approved endpoint first. It supports a single transfer at a time and a payload budget; it is not a full line-rate benchmark. Keep native Ookla as a separate adapter and record provider, endpoint identity, and profile with each result. Do not silently substitute providers. |
| Execution | Run only in an explicitly enabled nightly window, independently of the reachability loop. Limit concurrent runs to one; enforce worker, payload-byte, and wall-clock limits. Opening Diagnostics only reads cached results. Do not publish results; review provider terms and data handling before enabling external targets. |
| Results | Record download and upload independently in decimal `Mb/s`, with timestamp, observed bytes, and available idle/loaded latency in `ms`. Distinguish cancellation, budget exhaustion, and missing measurements. A completed schedule with no eligible download sample means **download unavailable**, not `0 Mb/s`; preserve a valid upload. Apply the `90 d` retention to summaries, not raw request traces. |
| Acceptance | Use loopback HTTP/TLS or native-protocol fixtures in CI, never public bandwidth tests. Cover a successful transfer, a missing direction, byte exhaustion, and cancellation with no workers left running. Before enabling a provider on a router, measure CPU, peak memory, and forwarding impact on the target hardware. |

---

## UX & Consistency Constraints

- Never accept arbitrary user-typed hostnames or flags in the web GUI.
- Original field table: [brief-extracted.txt](../../reference/brief-extracted.txt) (pp. 23–24).
