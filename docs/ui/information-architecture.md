# Information Architecture

> One read-only navigation stack contains four cross-tree lenses, operational views, Configuration, and Settings. Configuration browses the saved VyOS tree; the CLI palette uses installed command metadata. The contract below also describes release goals; see [migration status](#5-evidence-and-migration-status).

---

## 1. Navigation Contract

vyview should use the vocabulary operators already know from VyOS. The configuration tree is the browseable map; a small set of cross-tree lenses answers common questions that do not belong to one configuration subtree.

### Binding Principles

1. **Keep the VyOS map.** Configuration roots use the exact lowercase, hyphenated tokens from `show configuration`; alphabetical order is the proposal's target and must be checked against the supported image. Expand configured branches to their actual path and values, for example `interfaces › ethernet › eth0 › vif 20`.
2. **Four cross-tree lenses.** `overview`, `wan`, `hosts`, and `log` sit above the tree. They are summaries, not a second taxonomy of every router subsystem.
3. **Configuration is a destination, not a mode.** The navigation stack stays available while browsing saved configuration. Expanding or collapsing a branch changes only the display. There is no edit buffer, commit, save, discard, rollback, or other router mutation control.
4. **Discover from the image.** Show only configured roots and children that are supported by the installed image and have valid backing sources. `interfaces`, `protocols`, and `system` may have useful runtime views without explicit configuration. Never turn an absent sensor or unsupported accelerator into a placeholder or zero.
5. **Use op-mode vocabulary for tabs.** A tab corresponds to an installed `show` leaf where one exists. Hide unsupported leaves. Vyview-only derived views are clearly marked and identify their source and derivation.
6. **Keep data sources native.** The configuration tree and op-mode definitions can supply navigation metadata; they are not permission to execute VyOS wrappers. Collectors continue to use native kernel interfaces, `/proc`, `/sys`, and approved local sockets as specified in the [Collector Source Map](../architecture/collector-source-map.md).
7. **Read-only by construction.** The web UI has no mutating HTTP endpoint, arbitrary command runner, or action that changes router state. A displayed or copied CLI command is never executed by vyview.
8. **Avoid fixed inventories.** Root counts, op-mode nouns, tabs, hardware, and sensors differ by image and release. Detect from the current image and validate on every supported VyOS family rather than encoding a rolling-branch count as product truth.

### Activity Rail

- **Destinations:** The visible labels are lowercase: `overview`, `wan`, `hosts`, `log`, backed operational views, `configuration`, and `settings`. Configuration opens the saved tree; settings is for dashboard preferences. Saved roots without an operational view belong inside Configuration, not in the rail.
- **Layout:** Follows the VS Code activity bar. Lenses and operational sections cluster at the top. `Configuration` and `Settings` are docked in the bottom-left corner below a hairline, `Configuration` directly above `Settings`. On windows too short for every entry the top cluster scrolls and the docked pair stays visible.
- **Root order:** Alphabetical is the target proposed by the report; verify its behavior against the installed image before claiming CLI parity. Only configured roots appear, except runtime roots explicitly allowed by the binding principles above.
- **Branches:** Expand saved nodes and tag values in place on the Configuration page. Use the same path in breadcrumbs, object identity, and copied configuration paths.
- **Desktop:** The collapsible navigation rail lists operational sections, not every saved branch or `show` noun. Commands remain searchable through the palette.
- **Width:** The rail is as narrow as its widest label, `configuration`, allows. The gap between that word and the rail's right edge equals the gap between the rail's left edge and the icons (23.5 px), so the width follows the font instead of a fixed pixel value. Collapsed, the rail is 64 px wide and the icons keep their x position. Sub-lists wrap long labels instead of widening the rail.
- **Mobile:** Bottom navigation has `overview`, `wan`, `hosts`, `log`, and `more`. More lists operational views, configuration, and dashboard tools. It links to a standalone view index when JavaScript is off.
- **Settings:** The `settings` item is docked directly below `configuration` in the rail and listed in the mobile menu. Its **Tools** card links AI Diagnostics, which has no rail entry of its own. The rail keeps `settings` highlighted while AI Diagnostics is open.

```mermaid
flowchart TD
    M[Read-only navigation] --> L[lenses]
    M --> R[Operational views]
    M --> T[configuration]
    L --> O[overview]
    L --> W[wan]
    L --> H[hosts]
    L --> G[log]
    T --> I[interfaces]
    T --> P[protocols]
    T --> S[service]
    T --> Y[system]
    I --> ID[Configured interface paths]
    P --> PD[Configured routing paths]
    S --> SD[Configured service paths]
    Y --> YD[Installed system views]
    M --> SET[settings]
```

### Header, Breadcrumbs, and Page Actions

- Keep router identity (hostname, VyOS and kernel versions, uptime, last refresh) visible in the header. Show HA role only when a valid source reports it.
- Breadcrumbs show the router, page and selected path, for example `router › Configuration › service dhcp-server`.
- The health verdict links to its evidence on Overview and to the full [Health & Alerts](pages/14-health-alerts.md) view.
- The page header may show installed op-mode tabs, permalink, export, and a copyable CLI equivalent. A copy control copies text only.
- Object identity is the actual configuration path or stable runtime identifier, not a display-only shorthand.

---

## 2. CLI-Shaped Command Palette

`Ctrl/Cmd-K` accepts VyOS op-mode syntax and common aliases. Completion and help may be derived from the op-mode definitions installed on the router, read as data at startup and never executed. Parse only the metadata required for safe suggestions; if definitions are missing or invalid, report that state and do not invent a release-independent command tree.

`Tab` completes an installed token, `?` lists supported children and their VyOS help text, and the up arrow recalls palette history. These are local UI interactions; they do not send commands to the router.

| Input | Resolution |
| --- | --- |
| `show interfaces` | The interfaces summary and its copyable command |
| `show dhcp server leases pool LAN` | The matching lease view, filtered to pool `LAN`, when that view and source exist |
| `run show ...` | The same read-only view, for operators typing from a configuration-mode habit |
| `configure`, `edit service dhcp-server` | Open Configuration at the current or named saved branch; these aliases never start an edit session |
| `top`, `up`, `exit` | Open the configuration root, its selected branch's parent, or the corresponding operational view index, respectively |
| `monitor log priority err` | A supported live log view, if the installed definitions and source support it |
| `... \| match <re>`, `\| no-match`, `\| count` | Filter or summarize the current table locally |
| A supported `show` command with no vyview view | Explain that no view exists and offer a copyable command; never show a success-shaped empty result |

The palette must not run `ping`, `traceroute`, `mtr`, packet capture, arbitrary `show` commands, or any `set`/`commit` command. A command without a corresponding safe view can be copied for use in the router CLI, but is never launched by the web UI. Search indexes and answer cards include only currently supported data sources.

**Preview boundaries.** The server indexes `show` and optional `monitor/log` definitions under `/opt/vyatta/share/vyatta-op/templates` once per handler lifetime. It reads literal help and notes whether a run directive exists; it never stores the directive body or evaluates dynamic completions. Restart after an image change. Missing, unreadable and oversized definitions have an explicit unavailable or partial-index state. The demo catalog is illustrative.

Palette input stays in the browser. History retains only literal installed command names in the current tab session, not pasted text, argument values, configuration paths or table patterns. Table operations use rendered record rows; `match` and `no-match` accept literal text, `^`, `$`, `.`, and one `.*` wildcard, not an unrestricted regular expression. Live evidence indexing uses saved configuration, ring data and fresh existing snapshots; opening the palette does not start a collector. The fixture has individual DHCP leases; the live DHCP pool-utilization table is **not** a lease list. An installed command without indexed backing remains documentation, not a link.

### CLI Equivalence and Derived Values

- Every data view states its CLI equivalent as a prompt line with a copy button. Composite views list each source command separately.
- Match CLI column names, order, and status codes only after they have been verified against the supported image. Put vyview-only columns after a visible divider.
- A value with no equivalent CLI output (for example first-seen time, outage history, or share of WAN capacity) is marked as a vyview-derived value and explains its source/calculation.
- CLI output and configuration paths are copyable. A future `strip-private` presentation mode may mask addresses, MACs, hostnames, and keys for sharing; it must not alter stored data or imply that secrets are safe to expose.

---

## 3. Lens and Tree Mapping

The lenses and tree are presentation concepts; they do not require new HTTP endpoints. Preserve existing route and query contracts until an implementation deliberately migrates them. A UI label such as `WAN` can map to the existing `/internet` route.

| Navigation entry | Purpose and current page mapping |
| --- | --- |
| `overview` `/` | Verdict and cross-tree summaries, with full checks at [Health & Alerts](pages/14-health-alerts.md); [Overview](pages/01-overview.md) |
| `wan` | Reachability, quality, usage, public address, lease/tunnel, and speed-test views; [Internet](pages/20-internet.md) currently uses `/internet` |
| `hosts` | Device lookup and talkers; [Traffic & Clients](pages/04-traffic-clients.md) currently uses `/clients` |
| `log` | Curated events, journal and audit views; [Logs & Events](pages/13-logs-events.md) currently uses `/logs` and `/events` |
| `interfaces` | Interface state, counters, neighbors, ports, optics, and supported tunnel interfaces; [Interfaces](pages/02-interfaces-list.md), [Interface Detail](pages/03-interface-detail.md), and [VPN](pages/07-vpn.md) |
| `protocols` | Configured routing protocols and their supported operational views; [Routing](pages/05-routing.md) |
| `service` | Configured services such as DNS, DHCP, NTP, and related service state; [Services](pages/08-services.md) |
| `firewall`, `nat`, `nat64`, `nat66` | Firewall policy and translation views, gated by their configuration and available counters; flowtable status may link to `system › acceleration`; [Firewall & NAT](pages/06-firewall-nat.md) |
| `qos` | Configured shaping and queue views; [QoS](pages/09-qos.md) |
| `system` | System identity and resources; separate `conntrack` and `nat` operational links are shown only when the connection-tracking source is available. `conntrack` lists flows and offload path; `nat` lists observed SNAT/DNAT translations from those same entries, not configured NAT rules. Supported acceleration/environment views remain capability-gated; [System](pages/11-system.md), [Dataplane / Acceleration](pages/10-dataplane.md) |
| `high-availability`, `load-balancing`, `vrf`, `vpn`, `vpp`, and other roots | Appear only when configured or explicitly allowed as runtime roots and when a supported view has valid data; [Redundancy](pages/18-redundancy.md) maps to `high-availability` where available |
| `configuration` | Expandable [saved configuration tree](pages/12-configuration.md), redacted set commands, diff, and commit history. |
| `settings` | UI preferences and read-only integration status; [Settings](pages/17-settings.md), separate from the VyOS configuration tree |

This table maps existing page concepts, not a promise that every named VyOS root, tab, or feature exists on every image. `Diagnostics` maps to the WAN lens, `Redundancy` to `high-availability` where supported, while `Topology` and [AI Diagnostics](pages/19-ai-diagnostics.md) remain cross-cutting vyview views where their sources and route implementations permit; do not force them into a fabricated configuration subtree.

### Route and State Contract

- URL paths identify stable views and entities; use real entity IDs and configuration paths. The current routes remain listed in the [route map](../reference/appendices.md#route-map).
- Query parameters may preserve shareable state such as `range`, `from`, `to`, `filter`, `sort`, `tab`, `sel`, `zone`, and `cmp`. Do not encode credentials, prompts, secrets, or transient AI state in a URL.
- Store personal presentation preferences (theme, density, units, timezone, selected columns, and pinned views) in browser storage, not router configuration.
- A link into Configuration may select a saved path. If the path disappears, show a notice and its nearest saved parent. Expanding a tree node does not navigate away.

---

## 4. Configuration and Safety Boundary

Configuration is a read-only inspector, not a web editor. It may show the saved/running configuration in supported formats (hierarchical, `set`-command, or JSON forms only when available), copied `set` lines, and a labelled diff or history. It must not stage edits, submit changes, or expose buttons named `commit`, `save`, `discard`, `rollback`, or equivalent.

The product's optional MCP write model remains separate and not implemented in the current binary. Any future MCP configuration change must follow VyOS's native `set → commit-confirm → save` workflow, with rollback protection and audit logging; this does not relax the web UI boundary. See [Security & MCP](../architecture/security-and-mcp.md).

---

## 5. Evidence and Migration Status

The current target follows the proposal summarized in [VyOS-Native IA Research](../reviews/vyos-native-ia-research.md). Its sample references to rolling op-mode definitions are useful evidence, not a substitute for fixtures from each supported image. Before release, test the installed definition loader, configured-root ordering, tab support, CLI columns, and status codes on representative 1.5 LTS and rolling images.

`/tree?node=…` lists operational evidence; `/config?node=…` inspects the redacted **saved** configuration at a branch. Both are ordinary destinations in the same read-only UI. Missing CLI definitions, a missing saved configuration, or an unavailable collector do not justify substituting fixture data. The earlier [Operate IA Research](../reviews/operate-ia-research.md) still informs the questions the lenses answer.
