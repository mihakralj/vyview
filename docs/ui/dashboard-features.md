# Dashboard Features, Cross-Page Widgets & Mockups

> Covers shared interactive behaviors, live charting (up to `60 fps` when motion is allowed), time-range tier mapping, reusable cross-page widgets, and the visual mockup index (`M1`–`M16`).

---

## 1. Interactive Behaviors

The server owns all data and HTML rendering; the browser holds only ephemeral interaction state:

- **Global Search & Command Palette (`Ctrl/Cmd-K`):** Cross-entity search across interfaces, clients, routes, rules, VPN peers, config paths, and VyOS CLI commands (`show interfaces`), with keyboard navigation and `< 50 ms` p95 response target.
- **Shared Time Range & Comparison:** Preset windows (`5 m`, `1 h`, `24 h`, `7 d`, `30 d`, `90 d`) plus custom absolute `[from, to]`, mirrored in the URL (`?range=24h`). Supports previous-period comparison overlays (`?cmp=1`), shared event annotation markers, synchronized crosshairs (`cursor.sync.key = page`), and brush-to-zoom.
- **Live & Pause:** Live streaming is enabled by default. Pressing `Space` or clicking Pause sets `$live=false`; the server patches only `#pending` counts while paused and sends one clean snapshot upon resume. A local `1 s` client ticker detects expiry when `age > 2 × cadence`; expired or failed sensor readings are hidden under the [shared availability contract](pages/README.md#common-page-states--error-rules), not retained as current.
- **Live chart flow (`<vy-chart>` + uPlot):** Advance the visible time window from elapsed time on the browser's animation clock (`requestAnimationFrame`, target `60 fps`), not from sample arrivals. At `5 Hz`, a `200 ms` interval should pass in roughly 12 small advances on a 60 Hz display, not one jump. Use the `250–300 ms` jitter buffer to reveal the line between known samples. Interpolation is visual only: preserve measured timestamps and values for inspection and export, never extend the line past the last measurement, and leave missing intervals as gaps. Rolled-up tiers retain the `avg` line, `max` envelope, and optional anomaly bands.
- **Display modes:** Wall/kiosk uses the same continuous flow as the dashboard. With system or application reduced motion enabled, redraw in place on receipt of data without interpolating or animated scrolling. In either mode, Pause freezes the time window and trace; resume from the current snapshot without playing back the backlog.
- **Exports, Deep Links & Kiosk:** Copy-as-VyOS-CLI buttons, CSV/JSON/PNG widget export, URL-shareable drawer selections (`?sel=`), saved views (JSON import/export), keyboard shortcut sequences, kiosk rotation mode, and installable offline PWA shell.

### Time-Range to Storage-Tier Mapping

| Requested Window | Storage Tier | Resolution | Notes |
| --- | --- | --- | --- |
| `≤ 6 min` (`2 m` / `5 m` live) | **T0** (RAM) | `200 ms` (5 Hz) | Streamed live; up to `60 fps` interpolated in `<vy-chart>` when motion is allowed |
| `≤ 24 h` (`15 m`, `1 h`, `6 h`, `24 h`) | **T1** (`tmpfs`) | `5 s` | Seamless fallback to `T2` across reboot gaps or in compact profile beyond `2 h 51 m` |
| `≤ 14 d` (`7 d`, `14 d`) | **T2** (`vyview.ring`) | `60 s` | `300 s` up to `7 d` in compact profile |
| `≤ 90 d` (`30 d`, `90 d`) | **T3** (`vyview.ring`) | `300 s` | Warmed into bounded `≤ 4 MiB` RAM query cache on read |
| `> 90 d` (up to `2 y`) | **T4** (`vyview.ring`) | `3600 s` | Feeds hour-of-week anomaly bands (`median ± k·MAD`) |

*Point budget:* The server caps every chart query to `~1,000–1,500` points per series via min/max-preserving M4/LTTB downsampling.

---

## 2. Reusable Cross-Page Widgets

| Widget | Standard Behavior & Accessibility |
| --- | --- |
| **Source Chip** | Present on every widget; shows the copyable VyOS CLI equivalent, collection mechanism badge (`netlink`, `/proc`, `vtysh`, socket), cadence, last success time, and parser version. |
| **KPI Card** | Displays headline value (`tabular-nums`), unambiguous unit/label, period delta, inline SVG sparkline, and 5-state status badge (color + icon + text). |
| **Time-Series Chart (`<vy-chart>`)** | Synchronized cursor across page charts, event annotations, dashed threshold lines, anomaly band toggle, and an accessible HTML data-table alternative with a concise summary of measured values. |
| **Virtualized Table** | Sticky header, fixed row height (`+10` overscan), server-side filtering and sorting above `2,000` rows, persisted column chooser. |
| **Right-Hand Detail Drawer** | Opens on the right on desktop (full-screen sheet on mobile) with independent shareable URL (`?sel=<entity_id>`), trapped focus, `Escape` to close, labelled fields, embedded trend chart, and no Copy button on empty (`—`) or `[REDACTED]` values. |

---

## 3. Chart Selection and Integrity

Choose a chart from the operator's question and the data's structure, before styling. These shared rules apply to every page; the evidence and caveats are summarized in [Chart Design Research](../reviews/chart-design-research.md).

| Question | Preferred form | Integrity rule |
| --- | --- | --- |
| How is a value changing over time? | Line chart for a few series; small multiples when series become crowded; a sparkline for compact context | A line may use an active-range Y-axis if bounds are clear. Keep missing observations as gaps; use linear or monotone interpolation only, and never overshoot measured values. |
| Which categories are largest? | Sorted horizontal bars; Cleveland dot plots when values cluster far above zero | Bar axes start at zero. Sort by value unless the categories have an inherent order. Do not truncate a bar axis to amplify a small difference. |
| How does a value compare with a target or threshold? | KPI card or bullet-style comparison | Show the target/threshold and units. Do not use a radial speedometer as a substitute for a precise value. |
| What makes up a total? | Stacked or 100% stacked bar; compact meter for a single proportion | Preserve the total and clearly label the focal segment. Use a donut only for a small number of approximate parts; combine tiny categories into `Other`. |
| How do values vary around a meaningful center? | Diverging bar, anchored at zero | Preserve polarity and state what positive and negative mean. |
| What changed between two periods? | Slope chart for two time points; dumbbell chart for category-level before/after or range comparisons | Limit a slope chart to two points in time; directly label endpoints and highlight only the changes that matter. |
| What is the distribution or relationship? | Histogram or box/dot plot for distributions; scatter plot for relationships | Do not reduce a distribution to its mean when spread or outliers matter. Aggregate dense points only with an explicit density encoding. |
| How is a large hierarchy composed? | Squarified treemap only when hierarchical categories are numerous and area comparison is adequate | Label tiles and provide exact values; use bars or tables when precise comparison is the task. |

### Rendering Rules

- Keep the mark-to-value mapping honest: bars and area charts start at zero; a zoomed line chart identifies its bounds; avoid dual axes for comparing unrelated scales.
- Do not bridge missing samples, turn missing values into zero, or extend a live trace past its latest measurement. UI animation is not new telemetry.
- Avoid 3D perspective, radar/spider charts, speedometer gauges, rainbow heatmaps, and more than a few overlapping time-series lines. Use small multiples or a ranked view instead.
- Prefer direct labels when they fit. Otherwise provide a concise legend with matching line style/marker and accessible names. Do not rely on color as the only series or status cue.
- Use restrained fills and gridlines so they do not obscure marks. A single-series area fill is optional; do not overlap translucent areas in a way that creates ambiguous blended colors.
- Put units and context in the title, axis, or legend. Numeric labels use tabular figures. A title should tell the operator what is being measured rather than use a generic label such as `Chart`.
- On touch screens, provide tap-to-inspect behavior and at least `44 × 44 CSS px` targets for chart actions. Reduce category count or switch dense vertical category charts to horizontal bars; stack panels rather than shrinking labels.
- Keep keyboard interaction, focus visibility, a concise screen-reader summary, and an HTML data alternative for charts whose values are not otherwise available in text.

### Interactive Details

- Time-series charts use a vertical time crosshair to align sibling series at one timestamp. Tooltip values sort descending by value unless a fixed semantic order is more meaningful; identify units, emphasize the hovered series, and do not repeat labels already visible in a KPI card.
- Categorical marks use mark-anchored tooltips. A tooltip must not be the only way to read a critical value.
- Directly label line series where space permits. If a legend is necessary, keep it compact, use the same style sample as the plot, and do not make hover the only way to distinguish a series. Hover may de-emphasize other series but must not hide their meaning or be required to access data.
- See the [Design System chart-craft rules](design-system.md#7-chart-craft) for visual tokens, typography, and contrast.

## 4. Mockups

All mockup data and ASK2 values are illustrative; public IPs use RFC 5737 / RFC 3849 documentation ranges. Each link opens a PNG rendering of the corresponding page from the [original design brief](../reference/VyOS-ViewOnly-Dashboard-Design-Brief.pdf) (pp. 31–46; callout text in [brief-extracted.txt](../reference/brief-extracted.txt)).

| Mockup | Key Visual Callouts |
| --- | --- |
| [M1 — Overview](../reference/mockups/m01-overview.png) | Conditional alerts; WAN evidence; event markers and anomaly band; KPI status; dated events |
| [M2 — Interfaces](../reference/mockups/m02-interfaces.png) | Multi-select chips; columns; one-hour sparklines; error highlights; source footer |
| [M3 — Interface Detail](../reference/mockups/m03-interface-detail.png) | Tabs; mirrored RX/TX throughput and flap; errors; DOM thresholds; driver counters |
| [M4 — Traffic & Clients](../reference/mockups/m04-traffic.png) | Top 6 + other stacked chart; Sankey; identity sources; randomized MAC privacy badge |
| [M5 — Firewall](../reference/mockups/m05-firewall.png) | Chains; rule sparklines and shorthand; zone matrix; rule detail drawer |
| [M6 — Conntrack & NAT](../reference/mockups/m06-conntrack-nat.png) | Offload totals; validated filters; virtual rows; HW/SW path; flow detail drawer |
| [M7 — Routing](../reference/mockups/m07-routing.png) | Neighbor/BFD state; diagnosis; longest-prefix match; RIB churn |
| [M8 — WireGuard / VPN](../reference/mockups/m08-wireguard.png) | Optional acceleration; stale thresholds; public keys only; handshake age chart |
| [M9 — QoS](../reference/mockups/m09-qos.png) | Bufferbloat grade; CAKE tins; latency-under-load comparison; backlog |
| [M10 — Dataplane / ASK2](../reference/mockups/m10-ask2.png) | Capability notice; HW/SW flow split; CEETM heatmap; BMan pool; Suricata shunt |
| [M11 — System](../reference/mockups/m11-system.png) | CPU heatmap; translated eMMC wear; installed images and boot history |
| [M12 — Configuration](../reference/mockups/m12-configuration.png) | Collapsible tree; diff modes; masked secret changes; offline explain |
| [M13 — Logs & Events](../reference/mockups/m13-logs.png) | Severity histogram; paused tail; pending count; cursor permalinks |
| [M14 — Command Palette](../reference/mockups/m14-palette.png) | Cross-entity query; client hit; state/config evidence; keyboard hints |
| [M15 — Mobile Layout](../reference/mockups/m15-mobile.png) | Alert banner; three-column KPIs; bottom navigation; range picker; copyable detail |
| [M16 — Topology](../reference/mockups/m16-topology.png) | Router/offload state; utilization & speed bands; dashed tunnels; LLDP/BGP health |
