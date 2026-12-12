# vyview

**vyview** is a read-only, real-time dashboard prototype for [VyOS](https://vyos.io) routers. The repository has a fixture-backed demo and an experimental live mode for collecting local Linux/VyOS telemetry. The full product scope—including broad routing, VPN, services, acceleration, redundancy, and historical views—is specified in `docs/`; those specifications describe intended behavior, not a claim that every feature is implemented or validated on router hardware.

The web UI is designed to remain read-only. An opt-in MCP interface with audit-logged `set → commit-confirm → save` writes is part of the target design, but is **not implemented in the current binary**.

Help choose the dashboard's icon style: [compare 260 semantic slots and share your picks](https://mihakralj.github.io/vyview/).

## Installing on VyOS (Mono Gateway ARM64 & x86_64)

On a VyOS router with `service https` enabled (`configure; set service https; commit; save`), run the installer to download the latest release binary (`arm64` or `amd64`), verify its SHA-256 checksum, set up the hardened `vyview-probe` and `vyview` systemd units, wire VyOS Nginx with HTTP/2 + gzip + unbuffered SSE, and register an upgrade-safe boot hook in `/config/scripts/vyos-postconfig-bootup.script`:

```sh
curl -fsSL https://raw.githubusercontent.com/mihakralj/vyview/main/scripts/install.sh | sudo bash
```

Useful options:

```sh
# Install a specific release tag (or pass --token / GITHUB_TOKEN for private releases)
curl -fsSL https://raw.githubusercontent.com/mihakralj/vyview/main/scripts/install.sh | sudo bash -s -- --version v0.1.0

# Install from a locally built binary
sudo bash scripts/install.sh --local ./dist/vyview-linux-arm64

# Uninstall (preserves historical vyview.ring by default)
sudo bash /config/user-data/vyview/install.sh --uninstall
```

## Target Deployment Footprint: Two Files on the Router

The footprint and technology choices below describe the target on-router product. The current executable and its prototype implementation are described in [Current Implementation Baseline](docs/roadmap.md#2-current-implementation-baseline); in particular, the prototype does not use Datastar.

`vyview` is designed for embedded ARM64 routers (reference target: **NXP LS1046A "Mono Gateway"**, 4× Cortex-A72, Linux 6.18, VyOS 1.5/rolling) as well as stock `x86_64` VyOS — with **zero external runtime dependencies** (no Node.js, no Python web server, no external database):

| File on Router | Role |
| --- | --- |
| **1. `/usr/bin/vyview`** | Target package path for one static Go binary with embedded UI assets, run by hardened systemd units in live mode (`-mode live`, unprivileged) and probe mode (`-mode probe`, narrow helper over a UNIX socket). The installer currently places the prototype binary at `/usr/local/bin/vyview`; the CLI uses mode flags, not `vyview web` subcommands. |
| **2. `/usr/lib/live/mount/persistence/vyview/vyview.ring`** | Single pre-allocated, fixed-size **multi-ring binary datastore** stored directly on VyOS's underlying physical persistence mount outside OverlayFS and `/config` (auto-detects `/lib/live/mount/persistence/vyview/` on older VyOS; configurable via `--data-path` for external USB). Survives all image upgrades without bloating `/config` backups; holds the series catalog, time-major rollup rings (`60 s × 14 d`, `5 min × 90 d`, `1 h × 2 y` — or compact `5 min × 7 d`, `1 h × 1 y`), circular event/alert/probe ring, and optional clean-shutdown snapshot of the `5 s` hot ring. |

Live `200 ms` (5 Hz) rings (`~1.5 MiB`, up to `60 fps` interpolation in `<vy-chart>` when motion is allowed) and the `5 s` hot tier (`tmpfs`) live strictly in RAM to protect eMMC/SD flash endurance while keeping live charts fluid.

## Target Technology Stack

- **Backend & Collectors:** Go (`CGO_ENABLED=0` static cross-compile for `linux/arm64` & `linux/amd64`), netlink (`vishvananda/netlink`, `mdlayher/netlink`, `google/nftables`, `ti-mo/conntrack`, `florianl/go-tc`, `wgctrl`, `mdlayher/ethtool`, ASK2 Generic Netlink `ynl --family ask`), direct `/proc` & `/sys` readers (including kernel sysfs `EXT_CSD` eMMC wear with zero `mmc-utils` dependency), local UNIX sockets (Kea, VICI, Podman), and allowlisted read-only CLIs (`vtysh`, `journalctl`, `chronyc`, `lldpcli`, `rec_control`).
- **Storage:** Custom single-file, page-aligned, time-major multi-ring datastore (`fdatasync` batched every `60 s`, per-slot CRC32C, statistical cross-tier rollups, bounded `≤ 4 MiB` RAM tier warming, zero compaction, zero growth).
- **Hypermedia & Real-Time UI:** [Datastar](https://data-star.dev) v1.0.x (~11 KB brotli self-hosted ES module) + official Datastar Go SDK (`github.com/starfederation/datastar-go/datastar`) over a single Server-Sent Events (`text/event-stream`) connection per open page.
- **Charts, CSS & Icons (build-time only):** [uPlot](https://github.com/leeoniya/uPlot) (~19.5 KB brotli) wrapped in a `<vy-chart>` Web Component, server-rendered inline SVG (sparklines, small heatmaps, gauges, topology), lazy-loaded modular Apache ECharts (Sankey/large heatmaps), [UnoCSS](https://unocss.dev), locally embedded **IBM Plex Sans** & **IBM Plex Mono** WOFF2 fonts, and a subsetted **IBM Carbon SVG** sprite. The Carbon-aligned interface uses protanopia-tested contrast, status shapes/text, and chart line patterns instead of relying on red/green distinctions.
- **Capability-driven live UI:** Software-only and hardware-accelerated VyOS systems share the same interface. Missing sensor readings and unsupported hardware sections are hidden, including readings lost after a successful collection. Valid measured zeros remain visible; source-specific labels, connector types, and optical thresholds are never inferred from a reference router.

## Target Resource Budgets (LS1046A Reference)

| Budget | Target | Estimated |
| --- | --- | --- |
| Idle-streaming CPU (1 Overview client) | `< 3%` of 1× A72 core | `~0.99%` |
| Resident memory (`VmRSS`) | `< 40 MB` (`GOMEMLIMIT=40MiB`) | `~30.1 MB` |
| Flash writes (host) | `< 50 MB/day` | `~28–32 MB/day` full / `< 5 MB/day` compact |
| First contentful paint (LAN, warm / cold) | `< 300 ms` / `< 600 ms` | Initial payload `~140 KB` brotli (`~70 KB` system fonts) |
| Counter change to DOM latency | `< 1.5 s` | `200 ms` fast loop + up to `60 fps` interpolation when motion is allowed |
| Accessibility | WCAG 2.2 AA | `0` serious/critical `axe-core` violations |

## Demo and Live Modes

The default `demo` mode uses deterministic fixtures only; it does not read router data or implement authentication. It is not suitable for production deployment or internet exposure. By default the server binds only to loopback addresses (`-allow-lan` permits LAN evaluation on a test router).

From the repository root, start the demo with Go 1.26.11 or newer. The bundled CSS is already available, so this command does not require mise or npm:

```sh
go run ./cmd/vyview
```

Open `http://127.0.0.1:8080`. Time ranges are fixture-backed and retained in the URL. Switch scenarios with `?scenario=normal`, `?scenario=warning` (default), or `?scenario=unavailable`. For a different local port, run `go run ./cmd/vyview -addr 127.0.0.1:8081`.

When developing the UI, `mise exec -- make demo` rebuilds the icons, CSS, and charts before starting the server. With Go, Node, and npm already on your PATH, use `npm ci --ignore-scripts` to install dependencies without lifecycle scripts/build telemetry and `make demo` to rebuild and run without mise.

Use the sidebar (collapsible via `[`) or **More** on mobile to visit all demo pages. Press **Ctrl+K** or **Cmd+K** to search pages and fixture records. Try an interface detail tab, longest-prefix lookup under **Routing → RIB / FIB**, the **Configuration → Diff** inspector, the clickable topology, or the simulated journal replay. **Settings** changes the scenario and theme; these preferences are carried in links rather than stored globally.

The demo defaults to the dark palette from the [Design System](docs/ui/design-system.md). In **Settings**, choose **Light theme** or **System theme** to use the light palette or follow your system preference.

**AI Diagnostics** adds a transient API-key field, provider/custom endpoint selection and models discovered by **Check endpoint**. Choose Security review, Optimization review or Health review, or enter your own prompt. Reviews include a minimized router snapshot; optionally preview the exact context first. Nothing is applied to the router. Keys are not saved, API charges may apply, and custom endpoints can reach private/local servers from the router. Use only trusted destinations and protect dashboard access with HTTPS or an SSH tunnel. The demo sends simulated evidence; see the [AI Diagnostics contract](docs/ui/pages/19-ai-diagnostics.md).

The experimental `live` mode reads telemetry from the local host. Both the installer and `-mode live` default to VyOS sign-in. On a router, open the dashboard through the VyOS HTTPS proxy and sign in with your operator or administrator account; the separate `probe` helper verifies the credentials. **Keep me signed in on this browser** is selected by default: only a session token is remembered, not your password. The banner shows your username and a **Sign out** icon. Sign in again after 12 hours idle, 7 days total, or a vyview service restart. Certificate-authenticated sessions show the certificate identity instead and have no password sign-out button.

For local development without authentication, persistent storage, or the privileged helper, run `go run ./cmd/vyview -mode live -auth off -data-path none -probe-sock none` and keep the default loopback binding. Password mode refuses non-loopback HTTP listeners even with `-allow-lan`; use the HTTPS proxy with `-unix` for LAN access. The fixture demo never asks for router credentials.

The interface uses locally embedded [IBM Plex Sans 1.3.6](https://github.com/IBM/plex/releases/tag/%40ibm%2Fplex-sans%401.3.6) and [IBM Plex Mono 2.5.0](https://github.com/IBM/plex/releases/tag/%40ibm%2Fplex-mono%402.5.0). Both are licensed under the [SIL Open Font License 1.1](internal/demo/assets/fonts/LICENSE.txt). No font requests are sent to external services.

Compare proposed icon styles across all semantic slots in the [interactive community gallery](https://mihakralj.github.io/vyview/). The [Mockup Index](docs/ui/dashboard-features.md#mockups) is the visual screen reference. The demo covers those destinations and their main drill-down paths, but does not reproduce every widget or control. Live SSE subscriptions and some live collectors exist in `live` mode; they are not part of the fixture-only demo. Production configuration handling, MCP, and hardware validation remain outside the current feature set.

### Replacing Demo Data

The HTTP handler accepts a read-only [`Provider`](internal/demo/pages.go) via `HandlerWithProvider`. The default [`Fixtures`](internal/demo/fixtures.go) implementation returns in-memory snapshots; the HTTP layer owns navigation, filtering, sorting, and presentation. A router-backed adapter can implement the same contract, honor the selected historical range, return `ErrNotFound` for absent entities, and return no records or samples for unavailable sources. Sanitize or redact sensitive data before constructing snapshots.

## Project Tooling

Install [mise](https://mise.jdx.dev/getting-started.html) as a user-accessible executable, then from the repository root:

```sh
export MISE_DATA_DIR="$PWD/.tools/mise"
export MISE_STATE_DIR="$PWD/.tools/mise-state"
export MISE_CACHE_DIR="$PWD/.tools/mise-cache"
mise trust
mise install
mise exec -- npm ci --ignore-scripts
mise exec -- make check
```

`mise.toml` pins Go and Node; npm and Go dependencies are locked in `package-lock.json`, `go.mod`, and `go.sum`. No router-side Node installation is needed.

To run the browser and accessibility smoke test, install the pinned Playwright Chromium into the project and run it:

```sh
export PLAYWRIGHT_BROWSERS_PATH="$PWD/.tools/playwright"
mise exec -- npx playwright install chromium
mise exec -- make browser
```

`make check` builds the demo's UnoCSS utilities and tests static Go cross-compilation for Linux `arm64` and `amd64`. `mise exec -- make security` runs `govulncheck` and `npm audit`; `mise exec -- make sbom` writes CycloneDX inventories under `dist/`.

## Documentation

All architecture specifications, UI standards, page specs, roadmap milestones, review logs, and original reference mockups are organized under **[docs/README.md](docs/README.md)**:

- **[Product Overview](docs/architecture/overview.md)** — Vision, five UX principles, personas (`P1`–`P6`), question workflows, and success metrics.
- **[System Architecture](docs/architecture/system-architecture.md)** — Target two-process runtime, Two-Plane Offload Model, collector catalogue, presentation options, and Local vs. Remote differences.
- **[Storage Format (`vyview.ring`)](docs/architecture/storage-format.md)** — Binary multi-ring specification (`200 ms`–`2 y`), flash-wear math, statistical rollups, and crash recovery.
- **[Security & MCP Model](docs/architecture/security-and-mcp.md)** — Read-only GUI requirements, secret redaction, privacy, FA Pro dual-pack licensing, and target MCP `commit-confirm` safety model.
- **[Deployment & Packaging](docs/architecture/deployment-and-packaging.md)** — `.deb` / upstream CLI sketch, RBAC `operator-group`, systemd units, USB `--data-path`, and delayed boot start.
- **[Performance & Testing](docs/architecture/performance-and-testing.md)** — LS1046A resource budgets, per-collector CPU estimates, and CI/soak/MCP safety gates.
- **[UI & Page Specifications](docs/ui/information-architecture.md)** — [Design System](docs/ui/design-system.md), [Dashboard Features & Mockups](docs/ui/dashboard-features.md), and the [Page Specifications](docs/ui/pages/README.md).
- **[Roadmap, Decisions & Risks](docs/roadmap.md)** — current implementation baseline, `v0.1`–`v0.4` release gates, decision register, and risk register.
- **[Reviews & Audits](docs/reviews/monitoring-gap-analysis.md)** — [Design Brief Analysis](docs/reviews/design-brief-analysis.md), [Monitoring Gap Analysis](docs/reviews/monitoring-gap-analysis.md), [@Haico Feedback](docs/reviews/feedback-haico.md), and [@Daegara Feedback](docs/reviews/feedback-daegara.md).
