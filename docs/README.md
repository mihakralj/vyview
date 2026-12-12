# vyview Documentation

Welcome to the engineering and product documentation for **vyview** — a single-router, LAN-only, real-time and historical dashboard for [VyOS](https://vyos.io).

The web interface is designed to be strictly read-only. The repository currently contains fixture-backed demo and experimental live/probe modes; the complete product scope is not yet implemented or hardware-validated. The opt-in MCP interface and its `set → commit-confirm → save` write-safety model are target design only, not current binary capabilities.

## Authority & Status

Use the documents in this order when resolving conflicts:

1. **Product contract:** [Product Overview](architecture/overview.md) and [UI specifications](ui/pages/README.md) define intended user-visible behavior.
2. **Engineering contracts:** Specifications in `docs/architecture/` define target runtime, security, storage, deployment, and performance constraints.
3. **Delivery status and decisions:** [Roadmap](roadmap.md) records implementation evidence, release gates, and decisions that remain open.
4. **Evidence only:** [Reviews](reviews/) and [reference artifacts](reference/) provide historical feedback or external research. They do not override the canonical specs; supplied source material may contain unverified or superseded recommendations.

Unless a document explicitly says **implemented** or **verified**, treat detailed requirements, budgets, and examples as targets—not as statements that the current binary provides them. The roadmap is the status source; code and tests remain the final evidence.

---

## Quick Reading Guides

- **Choosing a Carbon icon?** Follow the [active icon contract](ui/design-system.md#4-iconography) and use the [comparison gallery](https://mihakralj.github.io/vyview/) to review semantic mappings. Gallery alternatives do not change the selected Carbon library.
- **New to vyview?** Start with [Product Overview](architecture/overview.md) and [Information Architecture](ui/information-architecture.md).
- **Building collectors, SSE, or storage?** Read [System Architecture](architecture/system-architecture.md), [Storage Format (`vyview.ring`)](architecture/storage-format.md), and [Performance & Testing](architecture/performance-and-testing.md).
- **Designing or implementing UI views?** Read [Design System](ui/design-system.md), [Dashboard Features & Mockups](ui/dashboard-features.md), and the [Page Specifications](ui/pages/README.md).
- **Reviewing security, deployment, or compliance?** Read [Security & MCP Model](architecture/security-and-mcp.md) and [Deployment & Packaging](architecture/deployment-and-packaging.md).

---

## Documentation Map

### Architecture & Engineering Specs (`docs/architecture/`)

| Document | Scope |
| --- | --- |
| [Product Overview](architecture/overview.md) | Vision, non-goals, five UX principles, personas (P1–P6 incl. OT), plain-language question workflows, and success metrics. |
| [Collector Source Map](architecture/collector-source-map.md) | VyOS op-mode wrapper → underlying system source → Go approach; policy to bypass Python/bash wrappers. |
| [System Architecture](architecture/system-architecture.md) | Target runtime split and current installer services (`vyview.service` + `vyview-probe.service`), Two-Plane Hardware Offload Model, collector catalogue, allowlist runner, presentation options, `CGO_ENABLED=0` trade-offs, and Local vs. Remote differences. |
| [Storage Format (`vyview.ring`)](architecture/storage-format.md) | Single-file, 4 KiB page-aligned multi-ring datastore (`200 ms`–`2 y` cascade), flash-wear math, cross-tier statistical rollups, bounded RAM tier warming, and crash recovery. |
| [Security & MCP Model](architecture/security-and-mcp.md) | Read-only web GUI requirements, privilege split, authentication, CSP, server-side secret redaction, privacy, embedded asset licensing, and target MCP `commit-confirm` safety. |
| [Deployment & Packaging](architecture/deployment-and-packaging.md) | Packaging sequence (`.deb`, container, upstream `service dashboard`), VyOS CLI & RBAC (`operator-group`), installer-generated systemd units, USB `--data-path`, and boot ordering. |
| [Performance & Testing](architecture/performance-and-testing.md) | LS1046A CPU, RSS, flash-write, payload, and OT/TSN latency budgets, per-collector cost estimates, and CI/soak/MCP write-safety gates. |

### User Interface & Screen Specifications (`docs/ui/`)

The router UI uses the active icon build contract in the [Design System](ui/design-system.md#4-iconography). Two separate galleries support icon review: the [licensed Pro contact sheet](index.html) and the [public community comparison](icon-comparison.html), which excludes Pro artwork. Gallery generation, source versions, licensing, and migration guidance have one home in the [Visual Asset & Icon Inventory](ui/visual-asset-inventory.md#9-interactive-html-library-comparison); do not treat either gallery as the router UI.

| Document | Scope |
| --- | --- |
| [Information Architecture](ui/information-architecture.md) | Four cross-tree lenses, capability-aware VyOS configuration tree, read-only Configure mode, CLI-shaped palette, and URL/state contract. |
| [Design System](ui/design-system.md) | Carbon-aligned color tokens and SVG icons, local IBM Plex typography, protanopia accessibility, chart craft, flat square geometry, tables, units, and WCAG 2.2 AA motion. |
| [Visual Asset & Icon Inventory](ui/visual-asset-inventory.md) | Provider-independent asset backlog, 25-symbol migration map, coverage of all 18 page specs, and [HTML library comparison](ui/visual-asset-inventory.md#9-interactive-html-library-comparison) generation and Pro setup. |
| [Community icon comparison source](icon-comparison.html) | Interactive, self-contained gallery of semantic icon candidates across seven redistributable libraries; [open the hosted comparison](https://mihakralj.github.io/vyview/). |
| [Dashboard Features & Mockups](ui/dashboard-features.md) | Cross-page widgets, chart selection and integrity rules, `<vy-chart>` interpolation (up to `60 fps` when motion is allowed), time-range tier mapping, interactive behaviors, and visual mockup index (`M1`–`M16`). |
| [Page Specifications](ui/pages/README.md) | Operational page contracts, including [AI Diagnostics](ui/pages/19-ai-diagnostics.md), and common loading/empty/stale/error rules. |

### Planning (`docs/`)

| Document | Scope |
| --- | --- |
| [Roadmap, Decisions & Risks](roadmap.md) | Implementation baseline, `v0.1`–`v0.4` release gates, decision register, and risk mitigations. |

### Audits & Review Logs (`docs/reviews/`)

Non-normative historical logs tracing how external benchmarks and hardware field reviews shaped the canonical specs above:

| Document | Scope |
| --- | --- |
| [Design Brief Analysis](reviews/design-brief-analysis.md) | Engineering audit of the original *VyOS View-Only Dashboard Design Brief v1.1* against this repository's architecture. |
| [Monitoring Gap Analysis](reviews/monitoring-gap-analysis.md) | Benchmark against ntopng, btop++, Netdata, OPNsense Insight, OpenWrt LuCI, and MikroTik Torch on LS1046A hardware. |
| [Overview Benchmark Analysis](reviews/overview-benchmark-analysis.md) | Comparison of the Overview spec with pfSense, OPNsense, UniFi, FortiGate, PAN-OS, ntopng, and Proxmox landing pages: coverage table, adopt/defer/reject list, and open decisions. |
| [Operate IA Research](reviews/operate-ia-research.md) | Historical digest of home-router scenario research; its evidence still informs Overview and the four lenses, while its eight-section rail is superseded. |
| [VyOS-Native IA Research](reviews/vyos-native-ia-research.md) | Review of the VyOS-native sitemap proposal, representative op-mode source checks, adopted and adapted rules, evidence limits, and migration gates. |
| [Chart Design Research](reviews/chart-design-research.md) | Findings and vyview decisions from the chart selection and visual-craft report, including quantitative-integrity rules, accessibility, responsive behavior, and evidence limits. |
| [Feedback Log — @Haico](reviews/feedback-haico.md) | Incorporation log for `@Haico`'s 25-point OT/prosumer review of the brief and `v0.1.0-demo`. |
| [Feedback Log — @Daegara](reviews/feedback-daegara.md) | Incorporation and cross-correlation log for `@Daegara`'s reviews of the tech stack, storage format, and `v0.1.0-demo`. |

### Reference Artifacts (`docs/reference/`)

| Artifact | Description |
| --- | --- |
| [Appendices](reference/appendices.md) | Updated URL/route map, data-source summary, glossary, and external references. |
| [Design Brief PDF](reference/VyOS-ViewOnly-Dashboard-Design-Brief.pdf) | Original immutable *VyOS View-Only Dashboard Design Brief v0.1.0* (76 pages). |
| [Extracted Brief Text](reference/brief-extracted.txt) | Full text extraction of the original brief (page markers correspond to PDF pages). |
| [Dashboard Chart Design Guidelines](reference/dashboard-chart-design-guidelines.md) | External research report: chart selection matrix, line/bar anatomy, specialized charts, anti-patterns, color/dark mode/typography, and a pre-ship checklist. |
| [NetPulse Demo Analysis](reference/netpulse-demo-analysis.md) | Third-party OpenWrt dashboard analysis: IA, page patterns, visual language, API surface, and takeaways for vyview; screenshots in `reference/netpulse-demo/`. |
| [Monitoring Gap Brief](reference/monitoring-gap-brief.md) | External brief on what ntopng, btop, Netdata, OPNsense Insight and router peers collect; two-plane (hardware offload vs kernel) model and a prioritized P0–P2 gap list. Plan cells are unverified. |
| [Overview Benchmark Brief](reference/overview-benchmark-brief.txt) | Verbatim external brief behind the Overview Benchmark Analysis (plain text). |
| `docs/reference/mockups/` | Visual screen mockups `m01-overview.png` through `m16-topology.png` (indexed in [Dashboard Features & Mockups](ui/dashboard-features.md#4-mockups)). |
