# Configuration

> **Primary Question:** *"What configuration was saved, what changed in recent commits, and how does this map to familiar CLI syntax?"* · **Navigation:** `Configuration` in the rail, or `More › Configuration` on mobile · **Preview routes:** `/config`, `/config?node=…`, `/config?tab=history`

---

## Layout & Key Views

Configuration opens on the server-redacted saved tree. Branches start collapsed. Click a node name, or focus it and press Enter or Space, to disclose its children in place. Leaf values are text, not editing controls. Expanding a branch works without JavaScript and never sends a router command.

**Find a node** matches words in a path or a displayed value without regard to case. It reveals matching nodes with their ancestors; clearing the search restores the branches that were open before. The search stays in the browser. Disclosure works without the search enhancement.

The second tab, **Set commands**, lists every command in the saved snapshot in IBM Plex Mono, preserving source order and inserting a blank line between top-level sections. Copy uses that same redacted text. A scoped link lists only its branch and offers **All set commands** to return to the complete listing.

- **Collapsible Config Tree:** Real expandable/collapsible hierarchical tree matching `show configuration` (never a flat "Records" table), where live entity nodes link straight to their operational status pages (e.g., `interfaces ethernet eth0` → `Interfaces › eth0`).
- **Set Commands (`Config as Code`):** Renders the full `set`-command list as **one copyable code block** (never one table row per command) with search/subtree filtering, JSON export tab, offline explain metadata, and **multi-vendor CLI cheat sheets** displaying equivalent commands for Juniper, Cisco, FortiGate, MikroTik, Hirschmann, and Siemens SCALANCE alongside VyOS.
- **Two-Revision Diff:** Pick any two archived revisions and inspect a **red/green unified or side-by-side diff** matching VyOS `compare`. Changed secrets display strictly as `•••••• (changed)` using per-boot keyed HMAC comparison, with **no reveal control** and **no Copy button on `[REDACTED]` fields**.
- **Audited Commit History:** Displays **who, how, and why** for every revision: user, change source (`CLI` / `API` / `MCP`), commit comment, whether **`commit-confirm`** was used, and **absolute date + time + timezone** (never ambiguous relative-only timestamps).

---

## Data Sources & Cadence

The preview loads `/config/config.boot` as a **saved** snapshot. On a selected branch it shows the redacted `set` block and a JSON map of paths to values; this map is not native VyOS configuration JSON. It does not compare the running and saved configurations. If a selected branch disappears, the inspector shows its nearest saved parent.

- **Running config & archive:** Watch `/config/archive/config.boot.N.gz` with `inotify`; read a direct running-config file only when its path and semantics are verified for the target release. Otherwise display the last-saved config and label it as such. Collectors never invoke `show configuration json` or another VyOS op-mode wrapper.
- **Redaction:** Server-side across all 19 secret config path classes *before* indexing, search, rendering, or diffing (see [Security & MCP §4](../../architecture/security-and-mcp.md#4-server-side-secret-redaction--privacy)).

---

## UX & Consistency Constraints

- Never expose edit, commit, rollback, or secret-reveal controls in the web GUI.
- Original field table: [brief-extracted.txt](../../reference/brief-extracted.txt) (p. 22).
