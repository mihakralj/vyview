# Collector Source Map: VyOS Wrapper → Direct Source

Policy: vyview collectors never call VyOS op-mode (`show ...`), `vyos.opmode`, `/bin/vbash`, or `/bin/sh`. Each collector reads the same underlying kernel/daemon source the VyOS Python wrappers read, directly from Go. An allowlisted `argv` exec (see [System Architecture §3.3](system-architecture.md)) is allowed only where this table shows no stable direct source.

Derived from `vyos-1x` (`src/op_mode/*.py`, `python/vyos/*`, HEAD `148dd2b2f`). Paths are verified against that source, not yet against the LS1046A rolling image; verify before release.

## Map

| Data | VyOS wrapper | What the wrapper really does | Direct source from Go | Go approach |
| --- | --- | --- | --- | --- |
| Interface state/addr/stats | `interfaces.py` | `ip -json addr show`; `ifconfig/operational.py` reads `/sys/class/net/<if>/{operstate,statistics/*}` | rtnetlink `RTM_GETLINK`/`RTM_GETADDR` (IFLA_STATS64) | `vishvananda/netlink` |
| Tunnels | `interfaces.py` | `ip -json -6 tun show` | rtnetlink link dump (IFLA_INFO_KIND) | `netlink` |
| Neighbors (ARP/NDP) | `neighbor.py` | `ip --json neighbor list` | `RTM_GETNEIGH` | `netlink` |
| Routes (kernel/FIB) | `route.py` | `vtysh -c 'show ip route json'` | `RTM_GETROUTE`; protocol via `RTPROT` | `netlink` |
| Conntrack table/stats | `conntrack.py` | `conntrack` CLI, XML output, `--stats` | ctnetlink dump + `/proc/net/stat/nf_conntrack` | `ti-mo/conntrack` |
| NAT rules/hits | `nat.py` | `nft --json list chain ... vyos_nat` | nftables netlink | `google/nftables` |
| Firewall rules/hits | `firewall.py` | `nft list chain <family> vyos_filter NAME_*/VYOS_*_*` | nftables netlink (chains `vyos_filter`, `vyos_nat`) | `google/nftables` |
| QoS | `qos.py` | `tc -j -s class/qdisc show` | rtnetlink TC (`RTM_GETQDISC/TCLASS`) | `florianl/go-tc` |
| WireGuard | `ifconfig/wireguard.py` | `wg show all dump`, `wg show <if> latest-handshakes` | WireGuard genetlink `WG_CMD_GET_DEVICE` | `wgctrl` |
| IPsec SAs/conns | `ipsec.py` → `vyos.ipsec` | `vici.Session()` | strongSwan VICI unix socket `/run/charon.vici` | small VICI client (msgpack-like framing) |
| DHCP leases | `dhcp.py` → `vyos.kea` | JSON over Kea ctrl socket `/var/run/kea/dhcp{4,6}[-<vrf>]-ctrl-socket` (`lease4-get-all`) | same socket (needs mode 0775 / group access) | `net.Dial("unix")` |
| VRRP | `ifconfig/vrrp.py` | `kill -SIGRTMIN+2 <pid>` → keepalived writes `/tmp/keepalived.json`, wrapper reads then deletes it; pid in `/run/keepalived/keepalived.pid` | **Preferred:** keepalived D-Bus signals / notify FIFO `/run/keepalived/keepalived_notify_fifo` for state; VIP presence by netlink. If no passive source is available, report state as unavailable rather than asking the daemon to generate a dump. | `godbus`; FIFO reader; netlink |
| Uptime/load | `uptime.py`, `vyos/utils/system.py` | `/proc/uptime`, `/proc/loadavg` | same | `os.ReadFile` |
| CPU | `cpu.py`, `utils/cpu.py` | `/proc/cpuinfo`; `lscpu --extended -b --json` | `/proc/stat`, `/proc/cpuinfo`, `/sys/devices/system/cpu` | file parse |
| Memory | `memory.py`, `utils/memory.py` | `/proc/meminfo` | same, plus `/proc/pressure/*` | file parse |
| Storage | `storage.py`, `utils/disk.py` | `df -h --output=...` | `statfs(2)` + `/proc/self/mountinfo` | `golang.org/x/sys/unix` |
| Sensors | `show_sensors.py` | `sensors` CLI | `/sys/class/hwmon/*/{temp,fan,in,power}*` | file parse |
| Kernel modules | `kernel_modules.py` | `lsmod` / module data | `/proc/modules`, `/sys/module/*` | file parse |
| Logged-in users | `show_users.py` | `/var/log/lastlog`, utmp | `/run/utmp` (binary), lastlog | struct decode |
| Version/image | `vyos/version.py` | `/usr/share/vyos/version.json`; `uname -m` | same file; `unix.Uname` | `encoding/json` |
| Commit history / unsaved | `config_mgmt.py` | `/opt/vyatta/etc/config/archive/{commits,config.boot.N.gz}`; unsaved = save running to `/tmp/config.running` and diff with `config.boot` | read archive files; watch with inotify. Unsaved state: compare `/run/vyatta/config/config.json` mtime/hash with `config.boot` (heuristic; flag as such) | `fsnotify`, `compress/gzip` |
| Running config | `show configuration json` | config session | `/run/vyatta/config/config.json` if present (verify), else `/opt/vyatta/etc/config/config.boot` (saved, may be stale) | file read |
| WAN load-balancing | `load-balancing_wan.py` | reads `/run/wlb_status.json` | same file | `fsnotify` |
| Routing protocols (BGP/OSPF/BFD) | `bgp.py`, `ospf.py` | `vtysh -c "show ... json"` | FRR daemon vty sockets `/run/frr/<daemon>.vty` (text vty, `-c`-equivalent, JSON via `... json`), skipping the `vtysh` binary. Kernel routes by `RTPROT` via netlink need no FRR at all | `net.Dial("unix")` speaking vty; fall back to `vtysh` exec |
| NTP | `ntp.py` | `chronyc -c ...` | chrony cmdmon via unix socket `/run/chrony/chronyd.sock` (binary protocol, REQ_/RPY_) | native client, else exec `chronyc -c` |
| LLDP | `lldp.py` | `lldpcli -f json show neighbors` | lldpd socket `/run/lldpd.socket` (private protobuf-like format) | exec `lldpcli` (no stable direct API) |
| DNS recursor | `dns.py` | `rec_control get-all` | recursor control socket in its `socket-dir` | native client, else exec |
| Logs | `log.py` | `journalctl -o json` | journal files / `sd_journal` | exec one `journalctl -f -o json` child (pure-Go reader of journal format is unstable) |
| SFP DOM | n/a | `ethtool -m` | ethtool netlink `ETHTOOL_MSG_MODULE_EEPROM_GET` | `mdlayher/ethtool` or raw genetlink |
| PPP/PPPoE stats | `show_ppp_stats` | accel-ppp CLI | accel-ppp CLI TCP/unix socket (`accel-cmd` protocol) | verify; else exec |
| Hardware accel (QAT/CAAM) | `show_acceleration.py` | `lspci`, QAT debugfs | `/sys/bus/pci/devices`, debugfs files; CAAM via debugfs | file parse |
| ASK2 fe_flow, FMan, QMan | none (not in VyOS) | n/a | debugfs / genetlink | `mdlayher/genetlink`, file parse |

## Rules

1. Never route through `vyos.opmode`, `vbash`, or `show` commands. They add Python start-up (~100–300 ms on A72), config-session locks, and unstable text output.
2. Netlink beats exec for anything iproute2 shows. Use one long-lived socket per family; subscribe to multicast groups (link, addr, neigh, route, ctnetlink events) for event-driven updates.
3. Unix-socket daemons (Kea, VICI, FRR vty, chrony, PowerDNS, Podman, lldpd) are spoken to directly. Group membership (e.g. `vyattacfg`, `frrvty`) is granted to `vyview-probe` only, in line with the privilege split.
4. Files under `/proc`, `/sys`, `/run` are read with `pread` into reused buffers. No re-open per tick where the kernel permits keeping the fd.
5. Collectors do not signal or otherwise command a daemon to produce state. Use passive event, socket, file, and kernel sources; if none is available, report the source as unavailable.
6. If a direct source needs a private or version-unstable protocol (lldpd, journal, chrony, PowerDNS), keep the allowlisted `argv` exec and mark it "no stable direct source" in the allowlist.
7. Every row is re-verified per VyOS release; a failing direct source falls back to the allowlisted exec only if one is listed. Otherwise mark that source unavailable internally and hide its sensor readings and unsupported UI sections under the [shared availability contract](../ui/pages/README.md#common-page-states--error-rules). Never substitute zero or a reference platform's readings.

## Open Items

- VyOS 1.4 vs 1.5/rolling differ for VRRP, failover and commit history; confirm on the LS1046A image.
- Confirm exact FRR socket names/permissions, chrony cmdmon socket, and recursor `socket-dir` on the image.
- Confirm `/run/vyatta/config/config.json` exists on rolling before relying on it.
- Decide per-protocol cost of native FRR vty vs batched `vtysh` after benchmarking.
