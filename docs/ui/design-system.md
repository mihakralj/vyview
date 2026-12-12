# Visual Design System

> Defines vyview's color tokens, typography, iconography, layout geometry, table conventions, units, and motion rules.

---

## 1. Visual Philosophy

vyview is a **dark-first operational interface** aligned with [IBM Carbon](https://carbondesignsystem.com/): layered navy surfaces with a cyan accent, productive IBM Plex typography, a 4/8 px spacing grid, consistent icons, and accessible, predictable interactions. The prototype's CSS custom properties in [`app.css`](../../internal/demo/assets/app.css) are the color source of truth; UnoCSS theme keys reference them directly.

This is Carbon-aligned custom UI, not a claim that the prototype implements or conforms to every Carbon component. Carbon allows custom themes, and vyview keeps its own navy/cyan palette rather than the Carbon gray themes. Status hues are tuned for **protanopia**: `--ok` and `--crit` are lightened in the dark theme, and `--warn`, `--unknown` and `--accent` are darkened in the light theme, so every status pair stays at least `12` CIEDE2000 apart under protanopia and every semantic text token reaches `4.5:1`. Status always pairs the hue with a Carbon shape and a text label.

- **Never rely on color alone:** Every semantic status pairs color with a distinct icon shape and a clear text label (WCAG 2.2 AA).
- **Flat, square engineering geometry:** Panels, cards, inputs, and controls use crisp flat surfaces, hairline dividers, and explicit active indicators rather than decorative drop shadows or heavy rounded corners.
- **Purpose-built views:** Follow the five UX design principles in [Product Overview](../architecture/overview.md#3-five-binding-ux-design-principles) — lead with a plain-language summary, show one truth per metric, and translate every raw code or threshold into human terms.

---

## 2. Color Tokens

### Semantic & Surface Palette

| Token | Dark | Light | Role |
| --- | --- | --- | --- |
| `--bg` | `#0B1220` | `#F7F9FC` | Page canvas |
| `--rail` | `#0D1526` | `#EEF2F7` | Left activity rail |
| `--surface` | `#111A2E` | `#FFFFFF` | Cards and panels |
| `--surface-2` | `#16213A` | `#F1F5F9` | Inputs, table headers, hover fills |
| `--border` | `#22304D` | `#D5DEE9` | Decorative dividers; not a sole control boundary |
| `--text` | `#E6EDF7` | `#0F172A` | Primary text |
| `--text-muted` | `#93A1B8` | `#475569` | Secondary labels and captions |
| `--accent` | `#22D3EE` | `#0C6B86` | Focus rings, active state, links |
| `--accent-2` | `#14B8A6` | `#0F766E` | Secondary accent |
| `--ok` | `#52D49D` | `#047857` | Healthy / up / pass; checkmark |
| `--warn` | `#F5A524` | `#A0610D` | Degraded / warning / standby; warning triangle |
| `--crit` | `#F77A62` | `#B91C1C` | Failed / critical / alarm; error symbol |
| `--info` | `#60A5FA` | `#1D4ED8` | Informational / event marker |
| `--unknown` | `#8B95A5` | `#5D6B80` | Indeterminate status of a known entity, not a missing sensor placeholder |

### Chart Series Palette (16 Carbon-Palette Slots)

Sixteen categorical tokens cover dense router charts. Browser tests require each line to reach `3:1` against canvas and both panel surfaces, and semantic text to reach `4.5:1`, in both themes under normal vision and full-protanopia simulation (Machado 2009, linear RGB). This is a contrast check, **not** proof that sixteen hues are mutually distinguishable. Use labels, matching legend line patterns, direct readouts, and data alternatives; never ask an operator to distinguish series by hue alone.

| Token | Hue Name | Dark (`#111A2E` surf.) | Light (`#FFFFFF` surf.) | Primary Usage & Complementary Pairing |
| --- | --- | --- | --- | --- |
| `--chart-1` | Cyan | `#22D3EE` | `#0891B2` | Series 1 · Hardware offload (`HW`) |
| `--chart-2` | Violet | `#A78BFA` | `#7C3AED` | Series 2 |
| `--chart-3` | Amber | `#F59E0B` | `#B45309` | Series 3 |
| `--chart-4` | Emerald | `#34D399` | `#059669` | Series 4 |
| `--chart-5` | Pink | `#F472B6` | `#DB2777` | Series 5 |
| `--chart-6` | Blue | `#60A5FA` | `#2563EB` | TX / Upload, dashed |
| `--chart-7` | Rose | `#FB7185` | `#E11D48` | Series 7, not a status signal |
| `--chart-8` | Yellow | `#FACC15` | `#A16207` | Series 8 |
| `--chart-9` | Orange | `#FB923C` | `#C2410C` | Software slow path (`SW`) |
| `--chart-10` | Teal | `#2DD4BF` | `#0F766E` | Series 10 |
| `--chart-11` | Indigo | `#818CF8` | `#4338CA` | Series 11 |
| `--chart-12` | Lime | `#A3E635` | `#4D7C0F` | Series 12, not a status signal |
| `--chart-13` | Fuchsia | `#E879F9` | `#A21CAF` | Series 13 |
| `--chart-14` | Sky | `#38BDF8` | `#0369A1` | Series 14 |
| `--chart-15` | Coral | `#F87171` | `#B91C1C` | RX / Download, not a status signal |
| `--chart-16` | Ochre | `#D4A373` | `#92400E` | Series 16 |

**Series Assignment & Color-Blind Safety Rules:**
- Entities receive deterministic hash-assigned slots with collision resolution so the same interface, VLAN, or client keeps the same color across charts on a page.
- Receive (`RX` / Download) always takes `--chart-15` (coral); transmit (`TX` / Upload) takes `--chart-6` (blue) with a dashed stroke (`6 4`). The pair stays separable under protanopia, which the cyan/violet pair did not.
- Multi-line overlays use a repeated solid/dashed/dotted pattern vocabulary with identical line samples in legends. Limit simultaneous lines when these cues no longer separate them clearly; hue count is not a readability budget.
- Area and firewall-zone shading derive translucent fills via `color-mix(in srgb, var(--chart-N) 14%, transparent)` paired with `1 px` `var(--chart-N)` borders.

### Functional & Structural Chart Tokens

| Token | Dark | Light | Role |
| --- | --- | --- | --- |
| `--chart-other` | `#8B95A5` | `#64748B` | Neutral `"Other"` aggregate bucket |
| `--chart-hw` | `#22D3EE` | `#0891B2` | Hardware-offloaded fast path (Plane A) |
| `--chart-sw` | `#FB923C` | `#C2410C` | Software / CPU slow path (Plane B) |
| `--chart-grid` | `#22304D` | `#E2E8F0` | Decorative chart gridlines |
| `--chart-axis` | `#93A1B8` | `#475569` | Axis labels and tick marks |
| `--chart-crosshair` | `#94A3B8` | `#334155` | Synchronized cursor crosshair hairline |
| `--chart-band` | `rgba(96, 165, 250, 0.14)` | `rgba(37, 99, 235, 0.10)` | Baseline envelope (`median ± k·MAD`) |
| `--chart-peak` | `rgba(34, 211, 238, 0.18)` | `rgba(8, 145, 178, 0.14)` | `max` peak envelope behind sustained `avg` |

### Sequential Heatmap Scale (CPU Cores, CEETM Queues & Load)

| Token | Dark | Light | Utilization band |
| --- | --- | --- | --- |
| `--heat-0` | `#4C7285` | `#798F9C` | `0%` / Idle |
| `--heat-1` | `#4C7B90` | `#728C9B` | `1–20%` |
| `--heat-2` | `#5B91A5` | `#5F7F90` | `21–45%` |
| `--heat-3` | `#70AFC2` | `#4D7184` | `46–70%` |
| `--heat-4` | `#8CCCDD` | `#3A6278` | `71–85%` |
| `--heat-5` | `#B8E8F1` | `#28536C` | `> 85%` |

Heatmap fill encodes **magnitude only**, using the ordered utilization bands and a legend with units. Within each theme, perceived lightness must change monotonically across the scale; every fill maintains at least `3:1` contrast against `--surface-2`, and any text over a fill maintains `4.5:1` contrast. Fill must not also imply health: show threshold status separately with a status icon or shape and a readable label in the cell's accessible name or adjacent detail. Distinguish missing or unavailable readings from a measured `0%`; never render unknown data as idle. Keep ordinary categorical chart series on the categorical palette above rather than using this scale.

---

## 3. Typography

vyview embeds **IBM Plex Sans** (1.3.6) and **IBM Plex Mono** (2.5.0) locally as Latin WOFF2 subsets under the SIL Open Font License 1.1 (zero external font requests; optional `-tags systemfonts` omits WOFF2 files).

| Role | Font Family | Size / Line-Height | Weight & Style |
| --- | --- | --- | --- |
| Page title | IBM Plex Sans / `system-ui` | `26 / 34 px` | `700` |
| Card / section title | IBM Plex Sans | `18 / 25 px` | `700` |
| Body | IBM Plex Sans | `16 / 24 px` (`14 / 21 px` for tables and secondary text) | `400` |
| KPI value | IBM Plex Sans | `22–28 px` (`40 px` wall/kiosk) | `600`–`700`, `tabular-nums` |
| Caption / metadata | IBM Plex Sans | `13 px` for navigation and reading surfaces | `400`–`600` |
| Configuration paths, values and commands | IBM Plex Mono / `ui-monospace` | `15 / 24 px` | `400` for values and commands, `700` for branches |

---

## 4. Iconography

**IBM Carbon SVGs** from the pinned `@carbon/icons` package are the source of record for navigation, status, controls, and interface types. [`scripts/build-icons.js`](../../scripts/build-icons.js) maps upstream drawings to stable semantic `icon-*` IDs and generates the single embedded [`icons.html`](../../internal/demo/templates/icons.html) sprite. Run `npm run build:icons` or `make icons`.

- Ship only used drawings and the upstream Apache 2.0 license. Public and private builds use the same sprite; no Pro build tag, token, hosted kit, runtime icon JavaScript, or icon webfont is needed.
- Preserve upstream paths and viewBoxes. The selected upstream assets use a 32-unit viewBox; render at appropriate optical sizes, including 20 px navigation/status icons, without nonuniform scaling.
- Use `currentColor`. Decorative SVGs use `aria-hidden="true"`; icon-only controls require accessible names. Healthy, warning, critical, informational and unknown states have distinct symbols plus text, not color-only dots.
- Use `npm ci --ignore-scripts` for dependency installation; the icon subsetter needs no dependency lifecycle scripts or build telemetry.

The [Visual Asset & Icon Inventory](visual-asset-inventory.md) remains the planned semantic backlog. Its multi-library galleries are comparison evidence, not the active router icon contract.

---

## 5. Layout Grid, Density & Breakpoints

- **Base grid:** `4 px` scale (`4 / 8 / 12 / 16 / 20 / 24 / 32 / 48 px`).
- **Row densities:** Comfortable `40 px`, Compact `30 px`, Wall/Kiosk `48 px`.
- **Responsive columns:**
  - Phone (`< 640 px`): `4` columns
  - Tablet (`640–1023 px`): `8` columns
  - Desktop (`1024–1919 px`): `12` columns
  - Wall / Kiosk (`≥ 1920 px`): `12` columns with enlarged KPI and label typography

---

## 6. Tables, Units, Motion & Input

- **Data tables:** Sticky headers, virtual scrolling (`+10` overscan rows) for large sets, server-side filtering/sorting above `2,000` rows, persisted column visibility, and structured validated filters. Omit unnecessary filter/sort toolbars on tiny static tables (e.g., 5-row SFP DOM telemetry).
- **Touch and focus:** On touch layouts, primary mobile navigation items, drawer-close controls, and icon-only actions provide a hit area of at least `44 × 44 CSS px`; the visible icon may remain `16–20 px`, with padding providing the target. Preserve a clear visible keyboard-focus indicator and do not make focus depend on color alone.
- **Formatting & units:**
  - Rates: SI bits/s (`Mb/s`, `Gb/s`) with user byte toggle in Settings
  - Traffic volume: SI bytes (IEC toggle available)
  - Memory & storage: IEC (`MiB`, `GiB`)
  - Latency: `ms` / `µs`; optical power: `dBm`; temperatures: `°C` (with `°F` toggle)
  - Timestamps: Full date + time + timezone (`24 h` default, configurable) across Configuration, Logs, Diagnostics, and Events
- **Live chart motion:** On dashboards and wall/kiosk displays, the live time axis moves continuously at a steady speed between samples. A new timestamp adds data; it must not restart the scroll, shift the trace by one sample, or ease the whole plot into position. Numeric readouts on the `5 Hz` feed update without flashing or tweening; `1 Hz` readouts, bars, and gauges ease between samples over `≤ 1 s` (see the refresh cadence policy in [Dashboard Features](dashboard-features.md#1-interactive-behaviors)).
- **Motion preferences:** Either the system preference (`prefers-reduced-motion: reduce`) or the Reduced motion setting disables animated scrolling, interpolation, and UI transitions. The chart still updates in place as samples arrive; Pause is a separate control. Kiosk mode suppresses decorative transitions, not live chart flow. Elsewhere, direct interactions may use `150–200 ms` transitions.

## 7. Chart Craft

Chart selection and data-integrity rules are defined in [Dashboard Features](dashboard-features.md#3-chart-selection-and-integrity). This section defines the visual contract:

- **Preserve vyview's palette.** Use the documented semantic and `--chart-*` tokens with line patterns, marker shapes, direct labels, or text when series must be distinguished. The 16 available slots are not a promise that 16 simultaneous series are legible. Never introduce a second palette for one chart family.
- **Theme-specific validation:** Test chart marks against the actual canvas and panel in both light and dark themes. Non-text marks and boundaries meet `3:1` contrast where WCAG SC 1.4.11 applies; chart text meets the text contrast requirements in the palette contract. Color is never the only status or series cue.
- **Sequential data:** Use the existing `--heat-*` ramp for supported utilization heatmaps, keeping lightness ordered within each theme. Do not use rainbow/jet scales. Heatmap color supports pattern detection; provide a label or exact value where operators need precise lookup.
- **Typography:** Apply tabular numerals to changing KPI values, axis ticks, tooltip values, and numeric table columns. Keep units in the axis or column heading where practical rather than repeating them in every cell.
- **Line craft:** Use a visible stroke at the rendered size in both themes. A subtle single-series fill is optional; avoid fills that hide the line or imply more data than was measured. Do not add permanent point markers to dense series unless they carry needed meaning.
- **Bar craft:** Keep endpoints clear and use restrained corner rounding. Bar spacing and stroke widths are tuned to the viewport and mark count; research examples are starting points, not fixed Carbon tokens.
- **Layout:** Preserve the existing Carbon-aligned spacing, density, and page hierarchy. Research values such as fixed card radii, chart heights, gutters, or a universal widget count do not override the shared layout tokens or a page's task-specific requirements.

The external [Dashboard Chart Design Guidelines](../reference/dashboard-chart-design-guidelines.md) contains the fuller selection matrix, visual examples, and pre-ship checklist. Its specific pixel measurements are practitioner recommendations, not universal empirical thresholds; vyview's established typography and geometry remain authoritative.
