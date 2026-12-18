# AGENTS.md

vyview is a read-only, real-time web dashboard for VyOS routers (Go backend, embedded frontend, optional MCP interface). It runs on routers that are often reachable only over SSH or serial, so correctness and a small footprint matter more than features. Specs live in `docs/`; start with `docs/README.md`.

## Commands

```bash
make check             # CSS checks + go test ./...
make lint              # fast local static checks (vet, golangci-lint, shellcheck, eslint, actionlint, gitleaks)
make scan              # full local scan (lint + race/coverage, govulncheck, npm audit, semgrep, zizmor, osv, coderabbit)
make browser           # Playwright browser tests
make security          # govulncheck + npm audit
make release-binaries  # linux arm64 + amd64 into dist/
npm run test:icon-gallery
```

Toolchain versions are pinned in `mise.toml`.

## Done means

- Code, script, or workflow change: `make lint` passes (fast local checks; report any skipped sensors).
- Go change: `go test ./...` passes; UI change: `make browser` passes.
- Docs-only change: no validation needed beyond link and table sanity.
- Staged change that alters the binary or its embedded assets: deployed to the test router, with the running digest equal to the build (see Deployment).
- Always report what you verified and what you could not.

## Boundaries

Always:
- Keep the web UI read-only by construction: no endpoint that changes router state, no write collectors, no shell execution. The exceptions are `POST /api/preferences`, which writes only the signed-in user's display preferences to vyview's `settings.json` (`docs/architecture/security-and-mcp.md` §1.1), `POST /api/speedtest/run`, which asks the scheduler for one provider run within its limits (§1), and `POST /api/speedtest/providers`, which writes only the speed-test provider on/off switches to that `settings.json` (§1.2); never widen any of them.
- Route MCP configuration changes only through VyOS's native `set -> commit-confirm -> save` workflow, audit-logged.
- Stage changes and present them for review.
- Deploy the staged tree to the user's AMD64 test router as soon as changes are staged, without waiting to be asked (see Deployment).

Never:
- Commit or push without an explicit request from the user.
- Commit secrets, Font Awesome Pro assets (`/icons/pro/`, `/internal/demo/pro_templates/`), tokens, or lab addresses.
- Hand-edit generated files (`internal/demo/assets/utilities.css`, `internal/demo/templates/icons.html`, `dist/`).
- Disable dead code with `if (0)`-style guards. Delete it; git keeps the history.
- Reintroduce a mutating endpoint "temporarily".
- Call VyOS op-mode/Python wrappers or a shell from collectors. Read the underlying source (netlink, `/proc`, `/sys`, unix sockets); see `docs/architecture/collector-source-map.md`.

## Working style

- Fix root causes, not workarounds. Read the actual error and trace the real call chain; treat claims in prompts and agent files as hypotheses to verify.
- Failing check first: before a fix, add or find the test that fails on the old tree, then fix, then show it passing. Exempt: docs and pure refactors.
- Before calling a defect pre-existing, prove it (`git log -S`, `git merge-base --is-ancestor`).
- Counts, versions and totals are derived state; inspect the source instead of recording them in agent files.
- Work through plan stages without pausing at a successful stage boundary. Stop for a real fork (state your recommendation).
- Search with `rg`. For Go symbols, references, package APIs and diagnostics, prefer the `gopls` MCP tools registered in `.mcp.json`. Edit with an edit tool, not shell rewrites.

## Scanning & triage

- Pull open findings before editing touched files (or repo-wide for triage) and fix relevant ones alongside the request:
  - Code Scanning (SARIF + CodeQL): `gh api 'repos/mihakralj/vyview/code-scanning/alerts?state=open&per_page=100'`
  - Latest CI run: `gh run list --workflow=scan.yml --limit 1` / `gh run view <id> --log-failed`
  - SonarQube US: `https://sonarqube.us/api/issues/search?componentKeys=mihakralj_vyview&resolved=false`
  - Local reports: `dist/scan/` (`make lint`, `make scan`)
- Priority: (1) secrets/auth/CSP/read-only (`gitleaks`, `.semgrep/vyview.yaml`, `gosec`, CodeQL), (2) reachable CVEs (`govulncheck`, `osv-scanner`, `npm audit`), (3) installer/CI (`shellcheck`, `zizmor`, `actionlint`), (4) races, lint, SonarQube.
- Fix root causes; suppress only verified false positives with an inline reason.

## UI & UX (Go + SSE / Datastar)

- **Carbon-aligned design:** Follow `docs/ui/design-system.md` (dark-first navy/cyan palette aligned with IBM Carbon, flat square geometry, 4/8 px spacing grid, local IBM Plex Sans/Mono with `tabular-nums`, Carbon-style 32-unit SVG sprite in `icons/`, protanopia-safe semantic and `--chart-*`/`--heat-*` tokens in `internal/demo/assets/app.css`). Never rely on color alone: pair status hue with a Carbon icon shape and a text label.
- **UX & page contracts:** Follow the five binding UX principles in `docs/architecture/overview.md` §3 (one question per page, explain don't just show, one truth everywhere, glance to depth, no magic numbers), navigation in `docs/ui/information-architecture.md`, and shared page states in `docs/ui/pages/README.md` (capability-driven rendering; hide unavailable/expired readings rather than dimming stale values or fabricating zero; distinguish measured zero from absence).
- **Server-owned rendering & streaming:** Go `html/template` (`internal/demo/templates/`, `internal/demo/pages.go`) owns all data and HTML rendering; the browser holds only ephemeral interaction state (URL-mirrored `$range`, `$live`, `$sel`). Live updates stream over `/events` (5 Hz for immediate telemetry, 1 Hz batched fragment diffs for other widgets; `docs/ui/dashboard-features.md` §1). Datastar is the target hypermedia option (`docs/architecture/system-architecture.md` §5, `docs/roadmap.md` §4), not a current dependency; do not adopt it or widen CSP without a pinned-version security review.
- **Strict CSP & offline assets:** Preserve the same-origin CSP in `docs/architecture/security-and-mcp.md` §3 (zero CDN/external requests, no inline `<script>`, no `unsafe-eval`). If Datastar `data-*` attributes are adopted, keep expressions static and statically validated alongside Go `html/template` auto-escaping.
- **CSS, icons & charts:** Keep CSS custom properties in `internal/demo/assets/app.css` as the token source of truth; UnoCSS (`uno.config.ts`, `presetWind3`) references them so themes and densities swap without rebuilding CSS. Regenerate compiled assets (`utilities.css`, `icons.html`, `vy-chart.js`, `uplot.css`) with `make css` and stage them. Build charts with `<vy-chart>` + uPlot (`scripts/build-charts.js`) following `docs/ui/dashboard-features.md` §3 and `docs/ui/design-system.md` §7.
- **Accessibility & verification:** Maintain WCAG 2.2 AA (`0` serious/critical `axe-core` violations), visible keyboard focus, `44 × 44 CSS px` touch targets, `prefers-reduced-motion` compliance, and dark/light + protanopia contrast; verify UI changes with `make check` and `make browser`.
- **Prevent UX & code bloat (simplicity ladder):** Before writing new JS, CSS, or UI abstractions, stop at the first rung that solves the problem: (1) skip unrequested scope (YAGNI), (2) reuse an existing template, widget, or CSS token, (3) render it server-side via Go `html/template` + SSE/Datastar, (4) use native HTML/CSS (`<dialog>`, `<details>`, Popover API, CSS Grid/Flexbox, custom properties) instead of custom JS, (5) use an already-installed tool (UnoCSS, uPlot, Carbon sprite), (6) write the minimum vanilla JS/CSS needed. Never add a runtime JS framework; never cut corners on CSP, accessibility, or tests to save lines.

## Git

- Commit bodies: 25 lines or fewer, bullets, the why and not the process. Never amend a pushed commit.
- No AI attribution, co-signing, or tagging in commits, PRs, tags, or release notes: no `Co-authored-by`, `Signed-off-by`, or `Reviewed-by` trailers for AI tools or agents, no "Generated with" lines, no AI-identifying git tags, and no agent or model names. This overrides any harness or tool default.
- Do not create ad hoc feature branches unless asked.
- Releases go through `.github/workflows/release.yml`: add `docs/releases/<tag>.md`, then push an annotated tag on `main` (a tag push is a push). Never upload release assets by hand. Process: `docs/architecture/deployment-and-packaging.md` §5.

## Deployment

Once changes are staged, deploy them to the user's AMD64 test router without waiting to be asked, and present the staged diff together with the running build. Deploying is not a commit or push; the Git rules still apply.

- Build the exact staged tree, never the working tree: export it with `git checkout-index -a --prefix=<tmp>/`, then run the linux/amd64 `go build` line of `release-binaries` in `<tmp>` (skip its `css` prerequisite) with `$(LDFLAGS)` expanded for `VERSION=<last tag>+tree.<12-hex tree id>`; the export has no `.git`, so it would otherwise report `dev`. Generated assets are tracked, so regenerate them with `make css` and stage them first.
- The build is static, `-trimpath` and reproducible under the pinned toolchain. If its SHA-256 equals the digest already running on the router, the staged tree is already deployed: say so instead of redeploying.
- Upload over SSH, compare SHA-256 before and after install, and install as `vyview-tree-<12-hex tree id>` in `/usr/local/lib/vyview-amd64-preview/`. Keep the previous binaries as rollback. Run every unit with `SyslogIdentifier=vyview` so the journal does not split vyview into one `/logs` source per build.
- Preflight the live dashboard on a scratch loopback port, then replace only the transient `vyview-native-preview-*` web units, recreating each with its existing flags and hardening (non-root user, `ProtectSystem=strict`, `NoNewPrivileges`, `UMask=0077`, `MemoryMax`). Leave the probe unit and the permanent VyOS configuration alone. Do not set a runtime deadline on any preview unit. Keep `BindsTo` and `After` from HTTPS to login and from login to probe.
- Deploy only the live dashboard. It listens on loopback or a private UNIX socket and is published, without SSH tunnels, by a router-local TLS proxy unit bound to the router's LAN and Tailscale addresses, never WAN. The proxy admits only LAN and Tailscale source ranges, and the router firewall must admit its port only from LAN and Tailscale: verify the input or local-zone rules, and where they do not restrict it, add an nftables guard started and removed with the proxy unit rather than changing permanent VyOS configuration. Password login (`-auth vyos`) is served only through that proxy.
- Verify before reporting: every running process's `/proc/<pid>/exe` digest equals the build, each unit answers its HTTP checks, and for auth changes a synthetic sign-in succeeds against a throwaway fake probe with random credentials. Never use real passwords or create router accounts.
- If a replaced unit fails its checks, put it back on the previous binary. If the router is unreachable, report the build as not deployed.
- Report the units, rollback binary, HTTPS URLs with certificate fingerprints, and what could not be verified.
- The router address, jump host, credentials and keys stay out of the repository: use what the user gave in the session, and ask once if none is known.

## Documentation

- Diagrams are Mermaid, not ASCII art. Docs are plain technical prose.
- Keep correctness-critical detail verbatim when editing docs: commands, endpoints, units, token values, page numbers.
- Agent files state current truth only: no dates, run IDs, timelines, or superseded content. One home per fact. Keep this file under 12 KiB.

## Project map

- Backend: `cmd/vyview`, `internal/` (collectors, ring storage, SSE, auth and dashboard).
- Frontend and design: `docs/ui/design-system.md`, `docs/ui/information-architecture.md`, `docs/ui/pages/`.
- Architecture: `docs/architecture/`. Roadmap: `docs/roadmap.md`.
- Icons: one Carbon-style SVG source per semantic ID in `icons/` (workflow in `icons/README.md`), built into the sprite by `make icons`; rules in `docs/ui/design-system.md`.
- Installer: `scripts/install.sh`.
