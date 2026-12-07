// ID | operator-facing meaning | Codicon | FA Free Solid | custom glyph | FA Sharp Light (if different)
const inventory = `
# Hardware & topology
router|Flat router chassis|server-environment|hard-drive|router|router
port-ethernet|RJ45 socket|plug|ethernet|ethernet
port-sfp|SFP / SFP+ cage|extensions|plug|sfp
firewall|Firewall appliance|shield|shield-halved|firewall|block-brick-fire
ring|MRP ring topology|circle|circle-nodes|ring
plc|PLC with discrete I/O|chip|microchip|plc
switch|Network switch|server|network-wired|switch
access-point|Wireless access point|radio-tower|tower-broadcast|antenna
host|Client workstation|vm|desktop|monitor
phone|Mobile endpoint|device-mobile|mobile-screen|phone
camera|IP camera|device-camera-video|video|camera
cloud|WAN cloud|cloud|cloud|cloud
subnet|Subnet boundary|group-by-ref-type|object-group|boundary
zone|Security zone|workspace-trusted|shield|shield
neighbor|Discovered LLDP neighbor|organization|people-arrows|peer
link|Physical link|link|link|link
uplink|Uplink to core|arrow-up|up-long|up
downlink|Downlink to access layer|arrow-down|down-long|down
trunk|Tagged trunk link|layers|layer-group|layers
lag|Aggregated link group|combine|grip-lines|parallel
# Navigation
nav-overview|Overview dashboard|dashboard|gauge-high|gauge|gauge-max
nav-interfaces|Interface inventory|plug|ethernet|ethernet
nav-interface-detail|Inspect one port|inspect|magnifying-glass|inspect
nav-traffic|Traffic and clients|graph-line|chart-line|trend
nav-routing|Routing tables|source-control|route|route
nav-firewall|Firewall and NAT|shield|shield-halved|firewall|block-brick-fire
nav-vpn|VPN tunnels|lock|lock|lock|lock-keyhole
nav-services|Network services|server-process|server|server
nav-qos|Quality of service|settings|sliders|sliders
nav-dataplane|Packet processing and offload|circuit-board|microchip|chip
nav-system|System resources|chip|computer|monitor
nav-config|Router configuration|file-code|file-code|file
nav-logs|Logs and events|output|list|list|list-timeline
nav-health|Health and alerts|pulse|heart-pulse|pulse
nav-diagnostics|Diagnostic probes|tools|stethoscope|probe|radar
nav-topology|Network topology|type-hierarchy|diagram-project|tree
nav-settings|Display preferences|settings-gear|gear|sliders
nav-redundancy|High availability|mirror|clone|mirror
nav-palette|Command palette|terminal|terminal|terminal
nav-home|Return to landing page|home|house|home
# Interfaces
if-physical|Physical interface|plug|ethernet|ethernet
if-vlan|VLAN subinterface|tag|tag|tag
if-bridge|Bridge interface|git-merge|bridge|bridge
if-bond|Bond interface|combine|link|parallel
if-loopback|Loopback interface|reply|arrow-rotate-left|loop
if-tunnel|Tunnel interface|remote|archway|tunnel
if-veth|Virtual Ethernet pair|arrow-both|right-left|peer
if-pppoe|PPPoE session|sign-in|right-to-bracket|login
if-wireless|Wireless interface|radio-tower|wifi|antenna
if-mac|MAC address|symbol-key|fingerprint|tag
if-ipv4|IPv4 address|symbol-numeric|address-card|address4
if-ipv6|IPv6 address|symbol-array|address-card|address6
if-mtu|Maximum transmission unit|symbol-ruler|ruler-horizontal|ruler
if-duplex|Full duplex link|arrow-swap|right-left|duplex
if-autoneg|Speed negotiation|sync|arrows-rotate|sync
if-carrier|Carrier detected|pulse|signal|signal
if-crc|Frame CRC error|error|circle-xmark|cross
if-drops|Interface packet drops|exclude|filter-circle-xmark|drop
if-optical-rx|Received optical power|arrow-circle-down|down-long|rx
if-optical-tx|Transmitted optical power|arrow-circle-up|up-long|tx
# Routing
route-rib|Routing information base|book|book|book
route-fib|Forwarding information base|table|table|table
route-vrf|Virtual routing instance|layers|layer-group|layers
route-prefix|Destination prefix|symbol-array|network-wired|boundary
route-next-hop|Next hop|arrow-right|arrow-right|right
route-default|Default route|globe|globe|globe
route-static|Static route|pin|thumbtack|pin
route-connected|Connected route|plug|plug|plug
route-blackhole|Blackhole route|circle-slash|ban|ban
route-ecmp|Equal-cost paths|type-hierarchy-sub|code-branch|fork
route-bgp|BGP session|arrow-swap|right-left|duplex
route-as-path|Autonomous system path|git-commit|diagram-project|chain
route-ospf|OSPF adjacency|organization|circle-nodes|ring
route-bfd|BFD liveliness|pulse|heart-pulse|pulse
route-distance|Administrative distance|symbol-ruler|ruler|ruler
route-metric|Route metric|dashboard|gauge|gauge
route-policy|Policy-based routing|list-filter|filter|filter
route-map|Route map|map|map|map
route-community|BGP community tag|tag|tags|tag
route-lookup|Longest-prefix match|search|magnifying-glass|inspect
# Firewall & NAT
fw-matrix|Zone policy matrix|table|table-cells|table
fw-chain|Rule chain|link|link|chain
fw-rule|Firewall rule|list-ordered|list-ol|list
fw-accept|Accept packet|pass|circle-check|check
fw-drop|Silently drop packet|circle-slash|ban|drop
fw-reject|Reject with response|debug-disconnect|hand|stop
fw-log|Log rule match|output|file-lines|file
fw-counter|Rule hit counter|symbol-numeric|hashtag|counter
fw-inbound|Inbound policy|sign-in|right-to-bracket|login
fw-outbound|Outbound policy|sign-out|right-from-bracket|logout
fw-forward|Forward between zones|arrow-right|arrow-right|right
fw-local|Traffic to router|home|house|home
fw-state-new|New connection|add|plus|plus
fw-state-established|Established connection|link|link|link
fw-state-related|Related connection|references|code-branch|fork
fw-state-invalid|Invalid connection state|error|triangle-exclamation|warning
fw-conntrack|Connection tracking table|list-tree|table-list|table
nat-source|Source translation|export|right-from-bracket|tx
nat-destination|Destination translation|inbox|right-to-bracket|rx
nat-masquerade|Masquerade address|eye-closed|masks-theater|mask
# VPN & identity
vpn-wireguard|WireGuard tunnel|shield|shield-halved|tunnel
vpn-ipsec|IPsec security association|lock|lock|lock
vpn-openvpn|OpenVPN endpoint|key|key|key
vpn-overlay|Overlay mesh|type-hierarchy|circle-nodes|mesh
vpn-peer|Remote peer|remote|user|peer
vpn-endpoint|Tunnel endpoint|location|location-dot|pin
vpn-handshake|Last successful handshake|link|handshake|link
vpn-handshake-stale|Handshake age exceeded|watch|clock|clock
vpn-allowed|Allowed IP prefixes|checklist|list-check|checklist
vpn-keepalive|Persistent keepalive|pulse|heart-pulse|pulse
vpn-rx|Decrypted bytes received|cloud-download|download|rx
vpn-tx|Encrypted bytes sent|cloud-upload|upload|tx
vpn-key|Public key fingerprint|key|key|key
vpn-certificate|Peer certificate|verified|certificate|seal
vpn-expiry|Certificate expiration|calendar|calendar-days|calendar
vpn-rekey|Key rotation|sync|arrows-rotate|sync
vpn-cipher|Encryption algorithm|lock-small|lock|cipher
vpn-auth-failed|Authentication rejected|workspace-untrusted|user-xmark|cross
vpn-ike|IKE control channel|settings|sliders|sliders
vpn-child-sa|Child security association|type-hierarchy-sub|code-branch|fork
# Network services
svc-dhcp|DHCP server|server|server|server
svc-lease|Assigned lease|calendar|calendar-check|calendar
svc-pool|Address pool|symbol-array|cubes|layers
svc-reservation|Fixed address reservation|pin|thumbtack|pin
svc-dns|DNS resolver|globe|globe|globe
svc-cache-hit|DNS cache hit|pass|circle-check|check
svc-cache-miss|DNS cache miss|question|circle-question|question
svc-dnssec|Validated DNS response|verified|shield-halved|seal
svc-ddns|Dynamic DNS update|sync|arrows-rotate|sync
svc-ntp|Network time synchronization|watch|clock|clock
svc-ptp|Precision time reference|target|crosshairs|target
svc-ssh|Secure shell|terminal|terminal|terminal
svc-lldp|Neighbor discovery|broadcast|tower-broadcast|antenna
svc-snmp|Management polling|pulse|chart-line|pulse
svc-container|Podman container|package|cube|box
svc-image|Container image|layers|layer-group|layers
svc-socket|Service control socket|plug|plug|plug
svc-unit|System service unit|server-process|gears|chip
svc-restart|Service restart|debug-restart|rotate-right|sync
svc-listener|Listening port|radio-tower|ear-listen|signal
# QoS & dataplane
qos-ingress|Ingress shaper|arrow-down|down-long|rx
qos-egress|Egress shaper|arrow-up|up-long|tx
qos-cake|CAKE scheduler|layers|layer-group|layers
qos-tin|Diffserv tin|inbox|inbox|tray
qos-queue|Packet queue|list-ordered|bars-staggered|queue
qos-backlog|Queued bytes|archive|boxes-stacked|stack
qos-ecn|ECN mark|tag|tag|tag
qos-drop|AQM discard|exclude|filter-circle-xmark|drop
qos-latency|Queue latency|watch|stopwatch|clock
qos-jitter|Jitter spread|graph-scatter|wave-square|wave
qos-priority|Traffic priority|sort-precedence|ranking-star|bars
qos-limit|Configured rate ceiling|horizontal-rule|ruler-horizontal|limit
dp-fast|Hardware fast path|rocket|bolt|bolt
dp-slow|Software slow path|chip|microchip|chip
dp-ask2|ASK2 acceleration engine|circuit-board|microchip|plc
dp-vpp|Vector packet processing|layers-active|cubes-stacked|parallel
dp-flowtable|Netfilter flowtable|table|table-list|table
dp-xdp|AF_XDP socket|plug|plug|plug
dp-caam|CAAM crypto accelerator|lock|lock|cipher
dp-qat|QuickAssist engine|rocket|bolt-lightning|bolt
# Traffic & charts
metric-rx|Receive throughput|arrow-down|download|rx
metric-tx|Transmit throughput|arrow-up|upload|tx
metric-pps|Packet forwarding rate|dashboard|gauge-high|gauge
metric-bytes|Traffic volume|database|database|database
metric-flows|Active flow count|type-hierarchy|diagram-project|tree
metric-topn|Top talkers|list-ordered|ranking-star|bars
metric-client|Client identity|account|user|person
metric-protocol|Protocol distribution|pie-chart|chart-pie|pie
metric-port|Transport port|plug|plug|plug
metric-peak|Peak rate|triangle-up|mountain|peak
metric-avg|Average rate|horizontal-rule|grip-lines|mean
metric-baseline|Historical baseline|graph-line|chart-line|baseline
metric-anomaly|Outside expected band|warning|triangle-exclamation|warning
chart-live|Live time window|record|tower-broadcast|signal
chart-history|Historical window|history|clock-rotate-left|history
chart-sparkline|Inline trend|graph-line|chart-line|trend
chart-heatmap|Utilization heatmap|table|table-cells|heatmap
chart-histogram|Distribution buckets|graph|chart-column|bars
chart-sankey|Traffic flow distribution|git-merge|diagram-project|fork
chart-crosshair|Synchronized cursor|target|crosshairs|target
# System & storage
sys-cpu|CPU utilization|chip|microchip|chip
sys-core|Individual CPU core|circuit-board|microchip|core
sys-frequency|Clock frequency|pulse|wave-square|wave
sys-temp|SoC temperature|dashboard|temperature-half|thermo
sys-fan|Fan speed|sync|fan|fan
sys-power|Power consumption|plug|bolt|bolt
sys-voltage|Supply voltage|pulse|bolt-lightning|wave
sys-memory|Working memory|circuit-board|memory|memory
sys-swap|Swap usage|arrow-swap|right-left|duplex
sys-pressure|Resource pressure stall|dashboard|gauge-high|gauge
sys-process|Running process|server-process|gears|chip
sys-uptime|Time since boot|watch|stopwatch|clock
sys-boot|Active boot image|rocket|power-off|power
sys-storage|Persistent data store|database|database|database
sys-flash|eMMC flash media|save|sd-card|sd
sys-wear|Flash endurance consumed|percentage|battery-half|battery
sys-read|Storage reads|arrow-circle-down|download|rx
sys-write|Storage writes|arrow-circle-up|upload|tx
sys-retention|History retention horizon|history|clock-rotate-left|history
sys-ring|Ring buffer capacity|circle|circle-notch|ring
# Redundancy & industrial
ha-vrrp|Virtual router group|server-environment|network-wired|router
ha-master|VRRP master|star-full|crown|star
ha-backup|VRRP backup|shield|shield|shield
ha-vip|Floating virtual address|location|location-dot|address4
ha-priority|Election priority|sort-precedence|ranking-star|bars
ha-preempt|Preempt lower priority master|arrow-up|up-long|up
ha-failover|Switch to backup path|arrow-swap|right-left|duplex
ha-failback|Return to primary path|reply|arrow-rotate-left|loop
ha-heartbeat|HA heartbeat|pulse|heart-pulse|pulse
ha-sync|Conntrack state replication|sync|arrows-rotate|sync
ha-split|Split-brain detected|git-compare|code-fork|fork
ha-wan|WAN failover group|globe|globe|globe
ha-track|Tracked interface|eye|eye|eye
ot-manager|MRP ring manager|star-empty|circle-nodes|ring
ot-client|MRP ring client|vm-connect|network-wired|peer
ot-blocked|Ring port blocked|circle-slash|ban|ban
ot-recovery|Ring recovery interval|history|stopwatch|clock
ot-hmi|Operator HMI panel|browser|display|monitor
ot-sensor|Field sensor|radio-tower|satellite-dish|probe
ot-clock|PTP grandmaster|watch|clock|target
# Configuration, logs & alerts
cfg-tree|Configuration hierarchy|list-tree|folder-tree|tree
cfg-diff|Compare revisions|git-compare|code-compare|duplex
cfg-added|Added configuration line|diff-added|square-plus|plus
cfg-removed|Removed configuration line|diff-removed|square-minus|minus
cfg-commit|Configuration commit|git-commit|code-commit|chain
cfg-rollback|Rollback revision|discard|rotate-left|loop
cfg-redacted|Secret value redacted|eye-closed|eye-slash|mask
cfg-audit|Audit trail|history|clock-rotate-left|history
log-journal|System journal|book|book|book
log-tail|Follow journal tail|output|terminal|terminal
log-event|Event timeline marker|milestone|flag|flag
log-debug|Debug severity|bug|bug|bug
log-info|Informational message|info|circle-info|info
log-warning|Warning message|warning|triangle-exclamation|warning
log-critical|Critical alarm|error|circle-exclamation|alarm
alert-active|Active alert|bell-dot|bell|bell
alert-muted|Muted alert|bell-slash|bell-slash|mute
alert-resolved|Resolved alert|check-all|check-double|check
alert-threshold|Alert threshold|settings|sliders|limit
alert-unknown|State unknown|question|circle-question|question
# Review & interface controls
action-search|Search entries|search|magnifying-glass|inspect
action-filter|Filter list|filter|filter|filter
action-sort|Change sort order|arrow-swap|sort|sort
action-expand|Expand details|chevron-down|chevron-down|chevron-down
action-collapse|Collapse details|chevron-up|chevron-up|chevron-up
action-back|Previous view|arrow-left|arrow-left|left
action-forward|Next view|arrow-right|arrow-right|right
action-refresh|Refresh view|refresh|arrows-rotate|sync
action-pause|Pause updates|debug-pause|pause|pause
action-resume|Resume updates|debug-start|play|play
action-copy|Copy value|copy|copy|mirror
action-export|Export snapshot|export|file-export|logout
action-download|Download file|cloud-download|download|rx
action-share|Share feedback|share|share-nodes|mesh
action-zoom-in|Zoom in|zoom-in|magnifying-glass-plus|zoom-in
action-zoom-out|Zoom out|zoom-out|magnifying-glass-minus|zoom-out
action-fullscreen|Enter wall display|screen-full|expand|expand
action-theme|Switch color theme|color-mode|circle-half-stroke|theme
action-pin|Pin to overview|pin|thumbtack|pin
action-close|Close panel|close|xmark|cross
`;

let group;
export const slots = inventory.trim().split('\n').flatMap(line => {
  if (line.startsWith('# ')) {
    group = line.slice(2);
    return [];
  }
  const [id, label, codicon, free, custom, pro = free] = line.split('|');
  return [{ id: `icon-${id}`, label, group, codicon, free, custom, pro }];
});
