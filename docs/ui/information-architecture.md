# Information Architecture

> Four cross-tree operator lenses sit above the VyOS configuration tree. The preview implements a read-only saved-configuration inspector and an image-aware CLI palette. The contract below also describes release goals; see [migration status](#5-evidence-and-migration-status) for the limits of the preview.

---

## 1. Navigation Contract

vyview should use the vocabulary operators already know from VyOS. The configuration tree is the browseable map; a small set of cross-tree lenses answers common questions that do not belong to one configuration subtree.

### Binding Principles

1. **Keep the VyOS map.** Configuration roots use the exact lowercase, hyphenated tokens from `show configuration`; alphabetical order is the proposal's target and must be checked against the supported image. Expand configured branches to their actual path and values, for example `interfaces › ethernet › eth0 › vif 20`.
2. **Four cross-tree lenses.** `overview`, `wan`, `hosts`, and `log` sit above the tree. They are summaries, not a second taxonomy of every router subsystem.
3. **One tree, two modes.** `Operate` is the default. `Configure` inspects the same tree and preserves the selected path when switching modes. Configure is read-only in the web UI: no edit buffer, commit, save, discard, rollback, or other router mutation controls.
4. **Discover from the image.** Show only configured roots and children that are supported by the installed image and have valid backing sources. `interfaces`, `protocols`, and `system` may have useful runtime views without explicit configuration. Never turn an absent sensor or unsupported accelerator into a placeholder or zero.
5. **Use op-mode vocabulary for tabs.** A tab corresponds to an installed `show` leaf where one exists. Hide unsupported leaves. Vyview-only derived views are clearly marked and identify their source and derivation.
6. **Keep data sources native.** The configuration tree and op-mode definitions can supply navigation metadata; they are not permission to execute VyOS wrappers. Collectors continue to use native kernel interfaces, `/proc`, `/sys`, and approved local sockets as specified in the [Collector Source Map](../architecture/collector-source-map.md).
7. **Read-only by construction.** The web UI has no mutating HTTP endpoint, arbitrary command runner, or action that changes router state. A displayed or copied CLI command is never executed by vyview.
8. **Avoid fixed inventories.** Root counts, op-mode nouns, tabs, hardware, and sensors differ by image and release. Detect from the current image and validate on every supported VyOS family rather than encoding a rolling-branch count as product truth.

### Activity Rail

- **Modes:** `Operate` and `Configure` share the tree and selected path. `Settings` is a separate destination, not a configuration-tree root.
- **Operate shortcuts:** `Overview`, `WAN`, `Hosts`, and `Log` appear before the configured roots. Each root uses its literal config token; status glyphs and counts may summarize live state without changing the root's identity.
- **Root order:** Alphabetical is the target proposed by the report; verify its behavior against the installed image before claiming CLI parity. Only configured roots appear, except runtime roots explicitly allowed by the binding principles above.
- **Branches:** Expand to configured nodes and tag values. Use the same path in breadcrumbs, object identity, and copied configuration paths.
- **Desktop:** Collapsible tree rail with keyboard navigation. The rail must not become a flat list of every `show` noun; op-mode remains primarily searchable and typed.
- **Mobile:** Bottom navigation has `Overview`, `WAN`, `Hosts`, `Log`, and `Tree`. `Tree` opens the configured-root sheet. The command palette remains available without consuming a bottom-navigation slot.
- **Settings:** Pinned separately at the rail footer and available from the mobile tree sheet.

```mermaid
flowchart TD
    M[Mode: Operate or Configure] --> L[Lenses]
    M --> T[Configured VyOS tree]
    L --> O[Overview]
    L --> W[WAN]
    L --> H[Hosts]
    L --> G[Log]
    T --> I[interfaces]
    T --> P[protocols]
    T --> S[service]
    T --> Y[system]
    I --> ID[Configured interface paths]
    P --> PD[Configured routing paths]
    S --> SD[Configured service paths]
    Y --> YD[Installed system views]
    O --> SET[Settings]
```

### Header, Breadcrumbs, and Page Actions

- Keep router identity (hostname, VyOS and kernel versions, uptime, last refresh) visible in the header. Show HA role only when a valid source reports it.
- Breadcrumbs use the selected mode and real config path, for example `Operate › interfaces › ethernet › eth0 › counters` or `Configure › service › dhcp-server`.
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
| `configure`, `edit service dhcp-server` | Read-only Configure mode at the matching path |
| `top`, `up`, `exit` | Navigate the selected configuration path; they do not execute router commands |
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
| **Overview** `/` | Verdict and cross-tree summaries, with full checks at [Health & Alerts](pages/14-health-alerts.md); [Overview](pages/01-overview.md) |
| **WAN** | Reachability, quality, usage, public address, lease/tunnel, and speed-test views; [Internet](pages/20-internet.md) currently uses `/internet` |
| **Hosts** | Device lookup and talkers; [Traffic & Clients](pages/04-traffic-clients.md) currently uses `/clients` |
| **Log** | Curated events, journal and audit views; [Logs & Events](pages/13-logs-events.md) currently uses `/logs` and `/events` |
| `interfaces` | Interface state, counters, neighbors, ports, optics, and supported tunnel interfaces; [Interfaces](pages/02-interfaces-list.md), [Interface Detail](pages/03-interface-detail.md), and [VPN](pages/07-vpn.md) |
| `protocols` | Configured routing protocols and their supported operational views; [Routing](pages/05-routing.md) |
| `service` | Configured services such as DNS, DHCP, NTP, and related service state; [Services](pages/08-services.md) |
| `firewall`, `nat`, `nat64`, `nat66` | Firewall policy and translation views, gated by their configuration and available counters; flowtable status may link to `system › acceleration`; [Firewall & NAT](pages/06-firewall-nat.md) |
| `qos` | Configured shaping and queue views; [QoS](pages/09-qos.md) |
| `system` | System identity, resources, conntrack, commit history, and supported acceleration/environment views; [System](pages/11-system.md), [Dataplane / Acceleration](pages/10-dataplane.md) |
| `high-availability`, `load-balancing`, `vrf`, `vpn`, `vpp`, and other roots | Appear only when configured or explicitly allowed as runtime roots and when a supported view has valid data; [Redundancy](pages/18-redundancy.md) maps to `high-availability` where available |
| **Configure mode** | Read-only configuration tree at the selected path; [Configuration](pages/12-configuration.md). Commit history remains under `system › commit` when supported. |
| **Settings** | UI preferences and read-only integration status; [Settings](pages/17-settings.md), separate from the VyOS configuration tree |

This table maps existing page concepts, not a promise that every named VyOS root, tab, or feature exists on every image. `Diagnostics` maps to the WAN lens, `Redundancy` to `high-availability` where supported, while `Topology` and [AI Diagnostics](pages/19-ai-diagnostics.md) remain cross-cutting vyview views where their sources and route implementations permit; do not force them into a fabricated configuration subtree.

### Route and State Contract

- URL paths identify stable views and entities; use real entity IDs and configuration paths. The current routes remain listed in the [route map](../reference/appendices.md#route-map).
- Query parameters may preserve shareable state such as `range`, `from`, `to`, `filter`, `sort`, `tab`, `sel`, `zone`, and `cmp`. Do not encode credentials, prompts, secrets, or transient AI state in a URL.
- Store personal presentation preferences (theme, density, units, timezone, selected columns, and pinned views) in browser storage, not router configuration.
- Changing mode preserves the selected configuration path when it exists in both modes. If the path is no longer configured or supported, show a clear unavailable state and move focus to its nearest valid parent.

---

## 4. Configure Mode and Safety Boundary

Configure mode is a read-only inspector, not a web configuration editor. It may show the saved/running configuration in the existing supported formats (including hierarchical, `set`-command, or JSON forms only when available), copied `set` lines, and a labelled diff or history when the sources are available. It must not stage edits, submit changes, or expose buttons named `commit`, `save`, `discard`, `rollback`, or equivalent.

The product's optional MCP write model remains separate and not implemented in the current binary. Any future MCP configuration change must follow VyOS's native `set → commit-confirm → save` workflow, with rollback protection and audit logging; this does not relax the web UI boundary. See [Security & MCP](../architecture/security-and-mcp.md).

---

## 5. Evidence and Migration Status

The current target follows the proposal summarized in [VyOS-Native IA Research](../reviews/vyos-native-ia-research.md). Its sample references to rolling op-mode definitions are useful evidence, not a substitute for fixtures from each supported image. Before release, test the installed definition loader, configured-root ordering, tab support, CLI columns, and status codes on representative 1.5 LTS and rolling images.

The preview replaces the eight-section rail with four lenses, configured roots and a mobile Tree sheet. `/tree?node=…` and `/config?node=…` address the same selected branch. Tree values come from the redacted **saved** configuration, not an edit session. Missing CLI definitions, a missing saved configuration, or an unavailable collector do not justify substituting fixture data. The earlier [Operate IA Research](../reviews/operate-ia-research.md) still informs the questions the lenses answer.
