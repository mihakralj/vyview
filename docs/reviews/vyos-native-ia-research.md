# VyOS-Native Navigation: Research Digest

> Non-normative review of the supplied report, *“vyview Operate IA: VyOS-native sitemap”*. Its adopted direction is specified in [Information Architecture](../ui/information-architecture.md) and [Overview](../ui/pages/01-overview.md); this digest records what was adopted, adapted, deferred, and independently checked.

---

## 1. Proposal

The report proposes replacing a product-invented subsystem rail with:

- Four cross-tree lenses: `overview`, `wan`, `hosts`, and `log`.
- A browseable tree based on the configured VyOS configuration roots, preserving exact lowercase, hyphenated path tokens.
- Operate and read-only Configure modes over the same selected path.
- Tabs and command help derived from op-mode definitions installed on the router.
- Copyable CLI equivalents, configuration-path identity, and CLI-familiar labels and status codes.
- An Overview organized around the same lenses, then concise summaries of configured roots.

The rationale is to reduce translation for VyOS operators while retaining quick answers for questions that span several configuration subtrees.

```mermaid
flowchart TD
    O[Overview] --> W[WAN]
    O --> H[Hosts]
    O --> L[Log]
    O --> T[Configured VyOS tree]
    T --> I[interfaces]
    T --> P[protocols]
    T --> S[service]
    T --> Y[system]
    C[Read-only Configure mode] --> T
```

---

## 2. Source Check and Evidence Limits

The cited `vyos-1x` commit, `20962c10a0feaa1572799c25c8c95cac8c6e0ff7`, exists. A spot check of its op-mode XML confirms that representative command trees and help metadata are present:

- [`show-interfaces.xml.in`](https://github.com/vyos/vyos-1x/blob/20962c10a0feaa1572799c25c8c95cac8c6e0ff7/op-mode-definitions/show-interfaces.xml.in) includes the `show interfaces` tree and leaves such as `counters`, `detail`, and `summary`.
- [`show-configuration.xml.in`](https://github.com/vyos/vyos-1x/blob/20962c10a0feaa1572799c25c8c95cac8c6e0ff7/op-mode-definitions/show-configuration.xml.in) includes `show configuration` branches for `all`, `commands`, and `json`.
- [`show-conntrack.xml.in`](https://github.com/vyos/vyos-1x/blob/20962c10a0feaa1572799c25c8c95cac8c6e0ff7/op-mode-definitions/show-conntrack.xml.in) includes table and statistics branches.
- [`show-log.xml.in`](https://github.com/vyos/vyos-1x/blob/20962c10a0feaa1572799c25c8c95cac8c6e0ff7/op-mode-definitions/show-log.xml.in) includes log views and their help text.
- [`dhcp.xml.in`](https://github.com/vyos/vyos-1x/blob/20962c10a0feaa1572799c25c8c95cac8c6e0ff7/op-mode-definitions/dhcp.xml.in) includes DHCP client and server show branches.

This confirms sample metadata paths, not the full report. The reported configuration-root list and ordering, totals of roots and op-mode nouns, all proposed tabs and table columns, definition-file installation paths, and parity with VyOS 1.5 LTS were not established by this spot check. The report itself says its detailed paths and columns were checked against rolling only. Treat them as hypotheses until fixtures and target-image checks cover each supported release.

---

## 3. Decision

### Adopt

- **VyOS-native tree vocabulary** as the target browse model, with the four lenses above it.
- **Configured-path identity** in navigation, breadcrumbs, search, and copied config paths.
- **One selected path across Operate and Configure**, with a clear read-only boundary.
- **Image-specific discovery** for roots, tabs, help, and supported capabilities; do not make a rolling-branch inventory into a permanent list.
- **CLI equivalence as evidence:** show copyable source commands and familiar columns only where they are verified on the supported image.
- **Keep cross-tree operator questions.** The home-router research remains useful for what Overview, WAN, and Hosts must answer even though its proposed section taxonomy is no longer canonical.

### Adapt

- **Configure is an inspector, not a web editor.** It may display supported configuration formats, copied `set` lines, and read-only diffs/history. The UI must not stage or apply changes.
- **Metadata parsing is not command execution.** Installed op-mode definitions may provide safe navigation metadata (command tokens and help text). They do not authorize a shell, a VyOS wrapper, or arbitrary `show` execution by a collector.
- **Do not invent a VyOS settings schema.** Display configuration-derived values with their verified paths. The proposal's `service dashboard` example does not by itself establish an installed configuration node or justify a new write path.
- **Existing HTTP routes remain stable.** `WAN` can map to `/internet`, `Hosts` to `/clients`, and `Log` to `/logs` or `/events` until route changes are deliberately implemented and tested.
- **Capability gates stay authoritative.** A defined CLI leaf does not make its sensor or data source available. Hide unsupported readings and leaves rather than rendering zeros or generic unavailable cards.
- **Command suggestions remain safe.** A command with no corresponding vyview view can be copied for manual CLI use, but is never run by the UI. Unsupported or malformed definition metadata must not become executable input.

### Defer or reject

| Proposal item | Decision |
| --- | --- |
| Fixed claims such as “19 roots” or “68 nouns” | Do not hard-code as product truth. Discover the installed configuration and definitions; counts vary by release and image. |
| Exact CLI columns/status codes for every proposed table | Defer until verified against source and captured output for each supported image. Keep the report's examples as test candidates, not current guarantees. |
| Hiding every unconfigured node in every mode | Apply configured-only navigation to Operate, with explicit runtime-root exceptions. Configure and command help must not imply a full editable tree or expose mutation controls. |
| `set`, `commit`, `save`, `discard`, or `rollback` controls in the web UI | Reject. They violate the read-only web boundary. The separate, unimplemented MCP write proposal remains governed by the native `set → commit-confirm → save` workflow and audit logging. |
| Estimated click depths and claims of expert preference | Keep as design hypotheses. They are not usability-study results. Validate the tree with operators on representative images. |

---

## 4. Reconciliation with Earlier IA Research

[Operate IA Research](operate-ia-research.md) found that home and prosumer operators commonly ask whether the internet is working, why it is slow, and which device is involved. That scenario evidence remains useful. Its eight-section, question-ordered rail is superseded as the target navigation taxonomy by the VyOS-native tree and four lenses.

The synthesis is:

- Use **Overview, WAN, Hosts, and Log** for cross-tree questions and fast incident checks.
- Use the **configuration tree** for subsystem and object drill-down, retaining VyOS's own names.
- Keep symptom-first verdicts, device lookup, reachability attribution, capability gating, and source transparency.
- Do not infer usability from either report alone; conduct operator testing after the tree is implemented.

The preview now uses the four lenses and configured tree. Existing operational routes remain available; the [migration status](../ui/information-architecture.md#5-evidence-and-migration-status) distinguishes implemented navigation from image-parity validation.

---

## 5. Implementation and Validation Gates

Before calling the target IA implemented:

1. Define and test a safe loader for installed configuration and op-mode metadata across supported VyOS images. Missing metadata must produce an explicit limitation, not an invented tree.
2. Capture configured-root order, tab/help availability, and representative CLI output from each supported image; pin parser fixtures to image/version.
3. Verify that every visible measurement has a valid native data source and current capability. Metadata alone is not telemetry.
4. Test that mode switching preserves a valid selected path and that stale/removed paths fail visibly and safely.
5. Test palette parsing, filtering, copy behavior, and refusal to execute arbitrary or mutating commands.
6. Preserve current HTTP route behavior during navigation migration, and update route tests only with an intentional implementation change.
7. Validate the hierarchy with VyOS operators; the supplied report's depth estimates are not a substitute for usability testing.

See the [roadmap](../roadmap.md) for the open implementation and release gates.
