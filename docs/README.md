# vyview Documentation

Welcome to the engineering and product documentation for **vyview** — a single-router, LAN-only, real-time and historical dashboard for [VyOS](https://vyos.io).

The **web interface is strictly read-only by construction**. Alongside the web UI, an **opt-in MCP interface** allows AI assistants to answer operational questions and apply audit-logged configuration changes exclusively through VyOS's native `set → commit-confirm → save` workflow.

---

## Quick Reading Guides

- **Choosing an icon style?** Open the [live contact sheet](https://mihakralj.github.io/vyview/), compare the 260 proposed slots, download your picks, and attach them to a feedback issue. Picks are not sent automatically.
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
| [System Architecture](architecture/system-architecture.md) | Runtime split (`vyview-web` + `vyview-probe`), Two-Plane Hardware Offload Model, collector catalogue, allowlist runner, Datastar/SSE transport, `CGO_ENABLED=0` trade-offs, and Local vs. Remote differences. |
| [Storage Format (`vyview.ring`)](architecture/storage-format.md) | Single-file, 4 KiB page-aligned multi-ring datastore (`200 ms`–`2 y` cascade), flash-wear math, cross-tier statistical rollups, bounded RAM tier warming, and crash recovery. |
| [Security & MCP Model](architecture/security-and-mcp.md) | Read-only web GUI enforcement, privilege split, authentication, CSP, server-side secret redaction, household privacy, Font Awesome Pro dual-pack licensing, and opt-in MCP `commit-confirm` safety. |
| [Deployment & Packaging](architecture/deployment-and-packaging.md) | Packaging sequence (`.deb`, container, upstream `service dashboard`), VyOS CLI & RBAC (`operator-group`), systemd units, USB `--data-path`, and delayed boot start. |
| [Performance & Testing](architecture/performance-and-testing.md) | LS1046A CPU, RSS, flash-write, payload, and OT/TSN latency budgets, per-collector cost estimates, and CI/soak/MCP write-safety gates. |

### User Interface & Screen Specifications (`docs/ui/`)

The [contact sheet source](index.html) is separate from the router UI. Preview it with `python3 -m http.server --directory docs` from the repository root. GitHub Pages publishes the sheet from `main` using the **Publish icon contact sheet** workflow (Pages source: **GitHub Actions**).

The sheet loads the project's hosted [Pro Kit](https://fontawesome.com/kits), the same Kit that private router builds subset at build time (the router itself never loads Kit JavaScript). It previews all eight single-tone Pro styles: **Classic** and **Sharp**, each in **Solid, Regular, Light and Thin**. Sharp Light remains the router default. They sit beside the open-source sets: **VS Code Codicons**, **Font Awesome Free**, **Tabler Icons** and **IBM Carbon**. The Pro columns filter narrows the Pro styles by family without discarding picks. Allow `mihakralj.github.io` in the Kit's domain settings and include the mapped icons. The default **public Kit code** is in `docs/index.html`; the optional Actions repository variable `FONTAWESOME_KIT_CODE` overrides it at publish time. Never use an API key or package token here. If the Kit is unavailable, the local public SVGs still render.

After deployment, the workflow checks the actual Pro glyphs in a browser on the Pages origin. Its run summary reports the render count for each Pro column on the page, rather than assuming every style offered by a subscription is enabled in the Kit.

Edit `contact-sheet/catalog.mjs` to change the mappings. After changing public glyphs, regenerate `contact-sheet/public.svg` with `node scripts/build-contact-sheet.mjs <codicons> <fa-free> <tabler> <carbon>`, passing unpacked `@vscode/codicons@0.0.36`, `@fortawesome/fontawesome-free@7.3.1`, `@iconify-json/tabler@1.2.49` and `@iconify-json/carbon@1.2.30` directories. Only Free artwork is included from Font Awesome. Tabler (MIT) and Carbon (Apache 2.0) license texts are in `contact-sheet/licenses/`.

| Document | Scope |
| --- | --- |
| [Information Architecture](ui/information-architecture.md) | Collapsible left activity rail, breadcrumbs, `Ctrl/Cmd-K` palette, desktop drawers, 17-section inventory, and URL/state contract. |
| [Design System](ui/design-system.md) | Color tokens, typography (`IBM Plex Sans` / `IBM Plex Mono`), iconography (`Font Awesome Pro 7.3.1 Sharp Light` from the project Pro Kit + Free fallback), flat square geometry, tables, units, and WCAG 2.2 AA motion. |
| [Dashboard Features & Mockups](ui/dashboard-features.md) | Cross-page widgets, `<vy-chart>` interpolation (up to `60 fps` when motion is allowed), time-range tier mapping, interactive behaviors, and visual mockup index (`M1`–`M16`). |
| [Page Specifications](ui/pages/README.md) | Standardized specifications for all 18 operational pages (`01-overview.md` through `18-redundancy.md`), including common loading/empty/stale/error rules. |

### Planning (`docs/`)

| Document | Scope |
| --- | --- |
| [Roadmap, Decisions & Risks](roadmap.md) | Milestone checklists (`v0.1` MVP through `v0.4` and post-`v0.4`), open architectural decisions, and risk mitigations. |

### Audits & Review Logs (`docs/reviews/`)

Non-normative historical logs tracing how external benchmarks and hardware field reviews shaped the canonical specs above:

| Document | Scope |
| --- | --- |
| [Design Brief Analysis](reviews/design-brief-analysis.md) | Engineering audit of the original *VyOS View-Only Dashboard Design Brief v1.1* against this repository's architecture. |
| [Monitoring Gap Analysis](reviews/monitoring-gap-analysis.md) | Benchmark against ntopng, btop++, Netdata, OPNsense Insight, OpenWrt LuCI, and MikroTik Torch on LS1046A hardware. |
| [Feedback Log — @Haico](reviews/feedback-haico.md) | Incorporation log for `@Haico`'s 25-point OT/prosumer review of the brief and `v0.1.0-demo`. |
| [Feedback Log — @Daegara](reviews/feedback-daegara.md) | Incorporation and cross-correlation log for `@Daegara`'s reviews of the tech stack, storage format, and `v0.1.0-demo`. |

### Reference Artifacts (`docs/reference/`)

| Artifact | Description |
| --- | --- |
| [Appendices](reference/appendices.md) | Updated URL/route map, data-source summary, glossary, and external references. |
| [Design Brief PDF](reference/VyOS-ViewOnly-Dashboard-Design-Brief.pdf) | Original immutable *VyOS View-Only Dashboard Design Brief v0.1.0* (76 pages). |
| [Extracted Brief Text](reference/brief-extracted.txt) | Full text extraction of the original brief (page markers correspond to PDF pages). |
| `docs/reference/mockups/` | Visual screen mockups `m01-overview.png` through `m16-topology.png` (indexed in [Dashboard Features & Mockups](ui/dashboard-features.md#mockups)). |
