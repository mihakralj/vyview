# Traffic & Clients

> **Primary Questions:** *"Who is using bandwidth?"* and *"What devices are visible to my router?"* (OT asset inventory) · **Routes:** `/clients`, `/clients/{id}`, `/conntrack`, `/nat`

> **Navigation:** The device index, new devices, top talkers, and usage live in the `hosts` lens. Connection tracking and observed NAT translations are separate `system` sub-items: `conntrack` (`/conntrack`) and `nat` (`/nat`). Both require the connection-tracking source. The `nat` view contains observed SNAT/DNAT translations, not the configured NAT-rule inventory; configured rules remain in Configuration.

---

## Layout & Key Views

### Hosts Lens (target views)

- **One merged device index.** Kea leases and reservations, netlink ARP/NDP neighbours, local DNS names, and OUI vendors are merged into one record per device. Show lease state and neighbour state separately; a lease's *online* flag is not reliable on its own. The same index powers the [CLI-shaped command palette](../information-architecture.md#2-cli-shaped-command-palette) and the table filter.
- **All Devices:** Searchable table with IP (v4/v6), hostname, MAC and vendor, VLAN, lease remaining or `static` / `ARP only`, first seen, last seen, live rate, and `24 h` usage.
- **Device Detail** (`/clients/{id}`): IP, MAC, vendor, hostname, VLAN, first seen, last seen, live rate, `24 h` and `30 d` usage, top flows, and firewall hits.
- **New Devices:** MACs first seen in the last `24 h` (and a longer review window), with the DHCP or ARP source that revealed them.
- **Top Talkers:** Live ranking as a `%` of WAN capacity with raw rates secondary; windows `10m` / `1h` / `24h`; per-period totals from the same conntrack source so live and historical values reconcile.
- **Usage History:** Per-device daily byte totals for `30 d` and the billing cycle.
- Report `Wi-Fi` only when a local Wi-Fi or AP integration is the source. Wi-Fi management and device pausing are out of scope.

### Traffic and Conntrack Views

Uses **one rich inventory table plus purpose-built visualizations** — never repeating client data 3× across separate "Client identity evidence", "At a glance", and "Records" blocks:

- **Top Talkers Chart:** True **per-client stacked area chart** (top 6 clients + `other`) with Y-axis values and time labels, synchronized strictly to the page time range.
- **Client & OT Asset Inventory Table:** Displays **both RX and TX** rates/totals (uploads, backups, and exfiltration matter as much as downloads), IP/hostname, MAC + OUI vendor, privacy-randomized MAC badge, **connection type** (Wired vs. Wi-Fi, kept separate from online/idle status and disclosing its source such as AP integration or LLDP), switch port / AP, identity source (`DHCP`, `ARP`, `NDP`, `LLDP`), **first seen & last seen**, trend sparkline, **detected protocols** (including OT protocols: Modbus TCP, PROFINET, OPC UA, EtherNet/IP), hardware-offload indicator, and top destinations. Always state explicit cardinality counts (e.g., `"Showing top 50 of 47 active clients"`).
- **Traffic Paths (Sankey):** Lazy-loaded ECharts Sankey showing `WAN / VPN ↔ per-segment/VLAN` (`LAN`, `IoT`, `Guest`, `Lab`) **and inter-VLAN / IT↔OT flows** directly correlated with firewall zones. Omit meaningless constant status columns like `"Observed"`.
- **Conntrack table (`/conntrack`):** Dense virtualized flow table (refreshes every `5 s` **only while open**; no kill/flush controls) with validated quick filters (client, protocol, state, path, port), top-N by traffic, **client/DNS name resolution** (`nas-01 → github.com`), packets/bytes/age/timeout, hardware offload shown as **`%`** (`"80% via hardware"`) with explicit path (`HW` / `SW-flowtable` / `VPP` / `kernel`), link to the **matching firewall rule**, both `early_drop` and `insert_failed` table-pressure counters, and a plain-language **"Why isn't this flow offloaded?"** explanation (e.g., short-lived UDP below `hardware-offload-delay 500 ms`). Flags direct external DNS flows bypassing the router's resolver for the Firewall Security Check. NAT translation details live on the separate NAT page.
- **NAT translations (`/nat`):** Lists only SNAT/DNAT translations observed in conntrack entries, with a link back to the corresponding flow. The translation count comes from the full table; displayed records are limited by the probe snapshot. This view does not claim to enumerate configured NAT rules.

---

## Data Sources & Cadence

- **Two-Plane Per-Client Accounting (`10 s`):** Aggregates `CTNETLINK` `NEW`/`DESTROY` events and periodic stats, reconciled with the ASK2 hardware flow table (`ynl --family ask`) by client IP so hardware-offloaded flows are never under-reported.
- **Bounded Cardinality:** Tracks top `50` clients + `other` via a constant-RAM **Space-Saving / Heavy-Hitter Top-K sketch**.
- **Identity Enrichment (`5–10 s` for the device index, `30–60 s` for LLDP):** Kea control socket leases and reservations, `RTM_GETNEIGH`, lldpd, and the OUI database.
- **Persisted stores:** first-seen MACs and per-host daily byte totals, within the `vyview.ring` retention budget.
- **Cost:** `nf_conntrack_acct=1` and per-host aggregation must be profiled on the LS1046A `A72` before the `1–2 s` Overview top-talker cadence is committed.

---

## UX & Consistency Constraints

- Respect `privacy.per_client = off | aggregate | full` (no DNS query logging).
- Original field table: [brief-extracted.txt](../../reference/brief-extracted.txt) (p. 17).
