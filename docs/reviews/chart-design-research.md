# Chart Design Research: Findings and Decisions

> Non-normative digest of [Dashboard Chart Design Guidelines](../reference/dashboard-chart-design-guidelines.md), a shared research report on chart selection, perceptual accuracy, and visual craft. The requirements adopted for vyview live in [Dashboard Features](../ui/dashboard-features.md#3-chart-selection-and-integrity) and the [Design System](../ui/design-system.md#7-chart-craft).

## Findings

- **Choose the chart to match the question.** Position on a common scale is easier to compare than area, angle, or color intensity. Trends suit line charts; category rankings suit sorted bars; target comparisons suit compact KPI or bullet patterns; distributions and correlations need their own plots.
- **Visual polish must preserve quantitative meaning.** Useful polish includes restrained focal color, legible typography, clear labels, and quiet gridlines. Perspective, decoration that hides endpoints, and misleading encodings reduce trust.
- **Scales and gaps matter.** Bars and area fills use a zero baseline. Lines may use an active-range vertical scale when the bounds are clear. Missing time-series observations remain visible as gaps; smoothing must not overshoot measured values.
- **Accessibility needs redundant cues.** Chart marks and text need contrast in both themes; category meaning must not depend on hue. Labels, line patterns, marker shapes, and text alternatives make charts usable when colors are difficult to distinguish.
- **Interaction should disclose detail, not clutter the default view.** Synchronized time crosshairs, concise tooltips, direct labels, and tap-to-inspect behavior help operators inspect data without adding permanent chrome.
- **Mobile changes the chart, not just its size.** Dense category comparisons need fewer categories, horizontal bars, or a more compact representation; panels stack and controls remain touch-accessible.

## Decisions for vyview

| Research recommendation | Decision |
| --- | --- |
| Lines for time, sorted horizontal bars for ranking, dot plots when values cluster far from zero, and small multiples instead of many overlapping series | Adopted in the shared chart contract. Select a form only when the required source and sample density support it. |
| Zero-based bars and area charts; explicit bounds for zoomed line charts; preserve gaps and avoid overshooting curves | Adopted as data-integrity requirements. Visual interpolation never changes the measured values or export data. |
| Avoid 3D charts, speedometer gauges, dual-axis comparisons, radar charts, and rainbow heatmaps | Adopted as defaults to reject; any exception needs a specific task and evidence that it is clearer. |
| Contrast, CVD-safe distinctions, direct labels, tabular numerals, and accessible touch/keyboard inspection | Adopted, using vyview's existing Carbon-aligned chart palette, IBM Plex typography, dual-theme tokens, and accessibility tests. Do not replace the established palette with a second library palette. |
| Pixel constants such as `28–32 px` KPIs, `24 px` gutters, chart heights, bar-gap ratios, and a six-widget ceiling | Treated as practitioner starting points, not universal requirements. vyview's existing typography, density, grid, and page-specific hierarchy remain authoritative. |

## Evidence Limits

The report combines perception research, vendor guidance, and practitioner audits. It does not establish one universally most attractive chart, nor universal pixel dimensions for every dashboard. Numerical styling examples should be tested at the actual mark size, theme, density, and device rather than copied as standalone rules. The research is external evidence; it does not demonstrate that a particular vyview chart is implemented or validated.
