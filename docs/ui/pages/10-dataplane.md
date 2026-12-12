# Dataplane / Acceleration

> **Primary Question:** *"How much traffic is hardware-accelerated, are silicon pools/queues healthy, and why are remaining flows hitting the CPU?"* · **Navigation:** `system › acceleration`; configured flowtables map to `firewall › flowtable`, and VPP may map to its configured root · **Route:** `/acceleration`

---

## Capability-Detected Views

Designed for any supported single or multi-accelerator VyOS box (`LS1046A`, `x86_64`, `QAT`, `VPP`, `AF_XDP`) — never hard-coded to ASK2. This view does not add a separate navigation root:

```mermaid
flowchart TD
    S["system › acceleration"]
    S --> SUM[Summary]
    S --> ASK2[ASK2]
    S --> CAAM[CAAM]
    S --> QAT[QAT]
    S --> AF[AF_XDP]
    F["firewall › flowtable"] --> SW[Flowtable status]
    V["Configured VPP root"] --> VPP[VPP telemetry]
```

- Empty hardware groups disappear automatically. If one accelerator has usable telemetry, navigate directly to its view. With no hardware telemetry, retain independently available software conntrack/flowtable information, without empty hardware tabs or an assumed hardware/software split. Hide the navigation/search entry when the whole section has no usable source data. The prototype route is `/dataplane`; `/acceleration` remains the target route.
- Re-evaluate each source after collection. Hide failed or removed hardware readings rather than preserving stale values. Driver/module presence alone is not telemetry; configuration proves configuration, not active offloading. Measured zero flow counts remain visible.

---

## Layout & Key Views

- **One Truth, Single Split Bar:** Never repeat the same flow counts across KPI tiles, "At a glance", and "Records". Use **one split HW/SW proportion bar** (not two mirrored bars) and always disambiguate whether an offload percentage counts **flows, packets, or bytes**.
- **HW vs. SW Time-Series Chart:** Stacked time-series chart splitting hardware-accelerated vs. software-path flows/bytes with Y-axis values and time labels.
- **Queues, Buffer Pools & Shunts:** Display CEETM queue heatmaps and BMan buffer-pool occupancy as `%` bars with units and a monotonic sequential fill scale for magnitude. Show threshold status independently with a status icon/shape and readable label (for example, `< 30%` warn, `< 15%` critical); do not encode health a second time in the magnitude fill. Pair this with a plain-language one-line explanation for `"Suricata shunt"`.
- **"Why Flows Aren't Offloaded" Breakdown:** Lists top software-path flows with concrete reasons (e.g., short-lived UDP below `hardware-offload-delay 500 ms`, unsupported L4/ALG helper, initial TCP handshake).
- **AF_XDP & OT/TSN Recognition:** Shows interfaces/queues running XDP or `AF_XDP ZC` zero-copy sockets and recognizes industrial real-time / TSN stacks and L2/IP protocols: **EtherCAT** (L2), **PROFINET (RT/IRT)** (L2/TSN), **OPC UA over TSN (FX/PubSub)**, **EtherNet/IP (CIP / CIP Sync)**, **CC-Link IE TSN**, **IEC/IEEE 60802**, and **Modbus TCP**.

---

## Data Sources & Cadence

- **ASK2 Generic Netlink first (`5 s`):** Read the ASK2 flow table via the build's **Generic Netlink interface** (`ynl --family ask` / `show offload flow`) inside `vyview-probe`, keeping `fe_flow` debugfs strictly as an optional guarded legacy fallback.
- **Two-Plane Reconciler:** Joins Plane A (`ethtool -S` FMan MAC/FIFO, ASK2 netlink, `fsl_dpa`/`qbman`, CAAM/QAT, `wgfp_rx`, VPP stats, `XDP_STATISTICS`) against Plane B (`netdev`, `conntrack` `[OFFLOAD]`/`[HW_OFFLOAD]`, `/proc/net/softnet_stat`, `/proc/net/xfrm_stat`).

---

## UX & Consistency Constraints

- Must degrade gracefully and pass all Playwright journeys on stock `x86_64` VyOS with zero offload hardware.
- Original field table: [brief-extracted.txt](../../reference/brief-extracted.txt) (pp. 20–21).
