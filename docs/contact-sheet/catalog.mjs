// ID | operator-facing meaning | Codicon | FA Free Solid | Tabler | Carbon | custom glyph | FA Pro (if different)
const inventory = `
# Hardware & topology
router|Flat router chassis|server-environment|hard-drive|router|router|router|router
port-ethernet|RJ45 socket|plug|ethernet|network|network-interface|ethernet
port-sfp|SFP / SFP+ cage|extensions|plug|plug-connected|port-input|sfp
firewall|Firewall appliance|shield|shield-halved|wall|firewall|firewall|block-brick-fire
ring|MRP ring topology|circle|circle-nodes|topology-ring|chart-ring|ring
plc|PLC with discrete I/O|chip|microchip|cpu-2|industry|plc
switch|Network switch|server|network-wired|server-2|switch-layer-2|switch
access-point|Wireless access point|radio-tower|tower-broadcast|access-point|router-wifi|antenna
host|Client workstation|vm|desktop|device-desktop|screen|monitor
phone|Mobile endpoint|device-mobile|mobile-screen|device-mobile|mobile|phone
camera|IP camera|device-camera-video|video|device-cctv|camera|camera
cloud|WAN cloud|cloud|cloud|cloud|cloud|cloud
subnet|Subnet boundary|group-by-ref-type|object-group|border-corners|ibm-cloud-subnets|boundary
zone|Security zone|workspace-trusted|shield|shield|security|shield
neighbor|Discovered LLDP neighbor|organization|people-arrows|affiliate|network-1|peer
link|Physical link|link|link|link|link|link
uplink|Uplink to core|arrow-up|up-long|arrow-up|arrow-up|up
downlink|Downlink to access layer|arrow-down|down-long|arrow-down|arrow-down|down
trunk|Tagged trunk link|layers|layer-group|stack-2|layers|layers
lag|Aggregated link group|combine|grip-lines|arrows-join|join-node|parallel
# Navigation
nav-overview|Overview dashboard|dashboard|gauge-high|layout-dashboard|dashboard|gauge|gauge-max
nav-interfaces|Interface inventory|plug|ethernet|network|network-interface|ethernet
nav-interface-detail|Inspect one port|inspect|magnifying-glass|zoom-scan|zoom-in|inspect
nav-traffic|Traffic and clients|graph-line|chart-line|chart-area-line|chart-line|trend
nav-routing|Routing tables|source-control|route|route|direction-straight-right|route
nav-firewall|Firewall and NAT|shield|shield-halved|wall|firewall|firewall|block-brick-fire
nav-vpn|VPN tunnels|lock|lock|lock|vpn-connection|lock|lock-keyhole
nav-services|Network services|server-process|server|server-cog|cloud-services|server
nav-qos|Quality of service|settings|sliders|gauge|meter|sliders
nav-dataplane|Packet processing and offload|circuit-board|microchip|cpu-2|chip|chip
nav-system|System resources|chip|computer|server|bare-metal-server|monitor
nav-config|Router configuration|file-code|file-code|file-settings|document-configuration|file
nav-logs|Logs and events|output|list|logs|catalog|list|list-timeline
nav-health|Health and alerts|pulse|heart-pulse|activity-heartbeat|activity|pulse
nav-diagnostics|Diagnostic probes|tools|stethoscope|stethoscope|stethoscope|probe|radar
nav-topology|Network topology|type-hierarchy|diagram-project|topology-star-3|network-3|tree
nav-settings|Display preferences|settings-gear|gear|settings|settings|sliders
nav-redundancy|High availability|mirror|clone|server-2|data-backup|mirror
nav-palette|Command palette|terminal|terminal|command|terminal|terminal
nav-home|Return to landing page|home|house|home|home|home
# Interfaces
if-physical|Physical interface|plug|ethernet|network|network-interface|ethernet
if-vlan|VLAN subinterface|tag|tag|tag|vlan|tag
if-bridge|Bridge interface|git-merge|bridge|building-bridge-2|wifi-bridge|bridge
if-bond|Bond interface|combine|link|link|connect|parallel
if-loopback|Loopback interface|reply|arrow-rotate-left|repeat|repeat|loop
if-tunnel|Tunnel interface|remote|archway|building-tunnel|network-overlay|tunnel
if-veth|Virtual Ethernet pair|arrow-both|right-left|arrows-left-right|arrows-horizontal|peer
if-pppoe|PPPoE session|sign-in|right-to-bracket|login|login|login
if-wireless|Wireless interface|radio-tower|wifi|wifi|wifi|antenna
if-mac|MAC address|symbol-key|fingerprint|fingerprint|fingerprint-recognition|tag
if-ipv4|IPv4 address|symbol-numeric|address-card|number-4|ip|address4
if-ipv6|IPv6 address|symbol-array|address-card|number-6|ip|address6
if-mtu|Maximum transmission unit|symbol-ruler|ruler-horizontal|ruler|ruler|ruler
if-duplex|Full duplex link|arrow-swap|right-left|arrows-exchange|arrows-horizontal|duplex
if-autoneg|Speed negotiation|sync|arrows-rotate|refresh|renew|sync
if-carrier|Carrier detected|pulse|signal|antenna-bars-5|connection-signal|signal
if-crc|Frame CRC error|error|circle-xmark|circle-x|error|cross
if-drops|Interface packet drops|exclude|filter-circle-xmark|filter-x|filter-remove|drop
if-optical-rx|Received optical power|arrow-circle-down|down-long|circle-arrow-down|arrow-down|rx
if-optical-tx|Transmitted optical power|arrow-circle-up|up-long|circle-arrow-up|arrow-up|tx
# Routing
route-rib|Routing information base|book|book|book|book|book
route-fib|Forwarding information base|table|table|table|data-table|table
route-vrf|Virtual routing instance|layers|layer-group|stack-2|layers|layers
route-prefix|Destination prefix|symbol-array|network-wired|network|ibm-cloud-subnets|boundary
route-next-hop|Next hop|arrow-right|arrow-right|arrow-right|arrow-right|right
route-default|Default route|globe|globe|world|earth|globe
route-static|Static route|pin|thumbtack|pin|pin|pin
route-connected|Connected route|plug|plug|plug-connected|plug|plug
route-blackhole|Blackhole route|circle-slash|ban|ban|misuse|ban
route-ecmp|Equal-cost paths|type-hierarchy-sub|code-branch|arrows-split|fork|fork
route-bgp|BGP session|arrow-swap|right-left|arrows-exchange|arrows-horizontal|duplex
route-as-path|Autonomous system path|git-commit|diagram-project|timeline|flow|chain
route-ospf|OSPF adjacency|organization|circle-nodes|topology-complex|network-2|ring
route-bfd|BFD liveliness|pulse|heart-pulse|heartbeat|activity|pulse
route-distance|Administrative distance|symbol-ruler|ruler|ruler-measure|ruler-alt|ruler
route-metric|Route metric|dashboard|gauge|gauge|meter|gauge
route-policy|Policy-based routing|list-filter|filter|filter-cog|filter-edit|filter
route-map|Route map|map|map|map|map|map
route-community|BGP community tag|tag|tags|tags|tag-group|tag
route-lookup|Longest-prefix match|search|magnifying-glass|search|search|inspect
# Firewall & NAT
fw-matrix|Zone policy matrix|table|table-cells|layout-grid|grid|table
fw-chain|Rule chain|link|link|link|link|chain
fw-rule|Firewall rule|list-ordered|list-ol|list-numbers|subnet-acl-rules|list
fw-accept|Accept packet|pass|circle-check|circle-check|checkmark-outline|check
fw-drop|Silently drop packet|circle-slash|ban|ban|misuse|drop
fw-reject|Reject with response|debug-disconnect|hand|hand-stop|error|stop
fw-log|Log rule match|output|file-lines|file-text|document|file
fw-counter|Rule hit counter|symbol-numeric|hashtag|hash|hashtag|counter
fw-inbound|Inbound policy|sign-in|right-to-bracket|login|login|login
fw-outbound|Outbound policy|sign-out|right-from-bracket|logout|logout|logout
fw-forward|Forward between zones|arrow-right|arrow-right|arrow-right|arrow-right|right
fw-local|Traffic to router|home|house|home|home|home
fw-state-new|New connection|add|plus|plus|add|plus
fw-state-established|Established connection|link|link|link|link|link
fw-state-related|Related connection|references|code-branch|git-branch|branch|fork
fw-state-invalid|Invalid connection state|error|triangle-exclamation|alert-triangle|warning-alt|warning
fw-conntrack|Connection tracking table|list-tree|table-list|list-details|data-table|table
nat-source|Source translation|export|right-from-bracket|transfer-out|export|tx
nat-destination|Destination translation|inbox|right-to-bracket|transfer-in|import-export|rx
nat-masquerade|Masquerade address|eye-closed|masks-theater|mask|view-off|mask
# VPN & identity
vpn-wireguard|WireGuard tunnel|shield|shield-halved|lock-square|vpn-connection|tunnel
vpn-ipsec|IPsec security association|lock|lock|lock|gateway-vpn|lock
vpn-openvpn|OpenVPN endpoint|key|key|brand-openvpn|vpn|key
vpn-overlay|Overlay mesh|type-hierarchy|circle-nodes|topology-full|network-overlay|mesh
vpn-peer|Remote peer|remote|user|user|user|peer
vpn-endpoint|Tunnel endpoint|location|location-dot|map-pin|location|pin
vpn-handshake|Last successful handshake|link|handshake|heart-handshake|partnership|link
vpn-handshake-stale|Handshake age exceeded|watch|clock|clock-exclamation|time|clock
vpn-allowed|Allowed IP prefixes|checklist|list-check|list-check|list-checked|checklist
vpn-keepalive|Persistent keepalive|pulse|heart-pulse|heartbeat|activity|pulse
vpn-rx|Decrypted bytes received|cloud-download|download|download|download|rx
vpn-tx|Encrypted bytes sent|cloud-upload|upload|upload|upload|tx
vpn-key|Public key fingerprint|key|key|key|password|key
vpn-certificate|Peer certificate|verified|certificate|certificate|certificate|seal
vpn-expiry|Certificate expiration|calendar|calendar-days|calendar-event|calendar|calendar
vpn-rekey|Key rotation|sync|arrows-rotate|rotate-clockwise|rotate-clockwise|sync
vpn-cipher|Encryption algorithm|lock-small|lock|lock-code|encryption|cipher
vpn-auth-failed|Authentication rejected|workspace-untrusted|user-xmark|user-x|user-access-locked|cross
vpn-ike|IKE control channel|settings|sliders|adjustments-horizontal|settings-adjust|sliders
vpn-child-sa|Child security association|type-hierarchy-sub|code-branch|git-branch|branch|fork
# Network services
svc-dhcp|DHCP server|server|server|server|bare-metal-server|server
svc-lease|Assigned lease|calendar|calendar-check|calendar-check|calendar|calendar
svc-pool|Address pool|symbol-array|cubes|box-multiple|group-resource|layers
svc-reservation|Fixed address reservation|pin|thumbtack|pin|pin|pin
svc-dns|DNS resolver|globe|globe|world-www|server-dns|globe
svc-cache-hit|DNS cache hit|pass|circle-check|circle-check|checkmark-outline|check
svc-cache-miss|DNS cache miss|question|circle-question|help-circle|help|question
svc-dnssec|Validated DNS response|verified|shield-halved|shield-check|certificate-check|seal
svc-ddns|Dynamic DNS update|sync|arrows-rotate|refresh|renew|sync
svc-ntp|Network time synchronization|watch|clock|clock|server-time|clock
svc-ptp|Precision time reference|target|crosshairs|target|center-circle|target
svc-ssh|Secure shell|terminal|terminal|terminal-2|terminal|terminal
svc-lldp|Neighbor discovery|broadcast|tower-broadcast|broadcast|radio|antenna
svc-snmp|Management polling|pulse|chart-line|chart-line|chart-line|pulse
svc-container|Podman container|package|cube|container|container-software|box
svc-image|Container image|layers|layer-group|box|container-image|layers
svc-socket|Service control socket|plug|plug|plug|plug|plug
svc-unit|System service unit|server-process|gears|server-cog|application|chip
svc-restart|Service restart|debug-restart|rotate-right|rotate-clockwise|restart|sync
svc-listener|Listening port|radio-tower|ear-listen|ear|hearing|signal
# QoS & dataplane
qos-ingress|Ingress shaper|arrow-down|down-long|arrow-bar-to-down|arrow-down|rx
qos-egress|Egress shaper|arrow-up|up-long|arrow-bar-to-up|arrow-up|tx
qos-cake|CAKE scheduler|layers|layer-group|stack-3|layers|layers
qos-tin|Diffserv tin|inbox|inbox|inbox|box|tray
qos-queue|Packet queue|list-ordered|bars-staggered|list|list|queue
qos-backlog|Queued bytes|archive|boxes-stacked|packages|stacked-scrolling-1|stack
qos-ecn|ECN mark|tag|tag|tag|tag|tag
qos-drop|AQM discard|exclude|filter-circle-xmark|filter-x|filter-remove|drop
qos-latency|Queue latency|watch|stopwatch|stopwatch|timer|clock
qos-jitter|Jitter spread|graph-scatter|wave-square|chart-dots|chart-scatter|wave
qos-priority|Traffic priority|sort-precedence|ranking-star|chevrons-up|upgrade|bars
qos-limit|Configured rate ceiling|horizontal-rule|ruler-horizontal|arrow-bar-up|threshold|limit
dp-fast|Hardware fast path|rocket|bolt|bolt|flash|bolt
dp-slow|Software slow path|chip|microchip|cpu|chip|chip
dp-ask2|ASK2 acceleration engine|circuit-board|microchip|cpu-2|chip|plc
dp-vpp|Vector packet processing|layers-active|cubes-stacked|versions|batch-job|parallel
dp-flowtable|Netfilter flowtable|table|table-list|table|data-table|table
dp-xdp|AF_XDP socket|plug|plug|plug-connected|connect|plug
dp-caam|CAAM crypto accelerator|lock|lock|lock-bolt|encryption|cipher
dp-qat|QuickAssist engine|rocket|bolt-lightning|rocket|rocket|bolt
# Traffic & charts
metric-rx|Receive throughput|arrow-down|download|download|download|rx
metric-tx|Transmit throughput|arrow-up|upload|upload|upload|tx
metric-pps|Packet forwarding rate|dashboard|gauge-high|gauge|meter|gauge
metric-bytes|Traffic volume|database|database|database|data-base|database
metric-flows|Active flow count|type-hierarchy|diagram-project|arrows-split-2|flow|tree
metric-topn|Top talkers|list-ordered|ranking-star|chart-bar-popular|chart-bar|bars
metric-client|Client identity|account|user|user|user|person
metric-protocol|Protocol distribution|pie-chart|chart-pie|chart-pie|chart-pie|pie
metric-port|Transport port|plug|plug|plug|port-definition|plug
metric-peak|Peak rate|triangle-up|mountain|mountain|chart-high-low|peak
metric-avg|Average rate|horizontal-rule|grip-lines|math-avg|chart-average|mean
metric-baseline|Historical baseline|graph-line|chart-line|chart-line|chart-line-data|baseline
metric-anomaly|Outside expected band|warning|triangle-exclamation|alert-triangle|warning-alt|warning
chart-live|Live time window|record|tower-broadcast|live-view|recording|signal
chart-history|Historical window|history|clock-rotate-left|history|recently-viewed|history
chart-sparkline|Inline trend|graph-line|chart-line|trending-up|chart-line-smooth|trend
chart-heatmap|Utilization heatmap|table|table-cells|grid-dots|heat-map|heatmap
chart-histogram|Distribution buckets|graph|chart-column|chart-histogram|chart-histogram|bars
chart-sankey|Traffic flow distribution|git-merge|diagram-project|chart-sankey|flow|fork
chart-crosshair|Synchronized cursor|target|crosshairs|crosshair|center-circle|target
# System & storage
sys-cpu|CPU utilization|chip|microchip|cpu|chip|chip
sys-core|Individual CPU core|circuit-board|microchip|cpu-2|chip|core
sys-frequency|Clock frequency|pulse|wave-square|wave-sine|waveform|wave
sys-temp|SoC temperature|dashboard|temperature-half|temperature|temperature|thermo
sys-fan|Fan speed|sync|fan|propeller|rotate-360|fan
sys-power|Power consumption|plug|bolt|bolt|lightning|bolt
sys-voltage|Supply voltage|pulse|bolt-lightning|wave-square|waveform|wave
sys-memory|Working memory|circuit-board|memory|memory|data-base-alt|memory
sys-swap|Swap usage|arrow-swap|right-left|switch-horizontal|arrows-horizontal|duplex
sys-pressure|Resource pressure stall|dashboard|gauge-high|gauge|meter-alt|gauge
sys-process|Running process|server-process|gears|subtask|process|chip
sys-uptime|Time since boot|watch|stopwatch|clock-up|time|clock
sys-boot|Active boot image|rocket|power-off|power|power|power
sys-storage|Persistent data store|database|database|database|data-base|database
sys-flash|eMMC flash media|save|sd-card|device-sd-card|sim-card|sd
sys-wear|Flash endurance consumed|percentage|battery-half|battery-2|battery-half|battery
sys-read|Storage reads|arrow-circle-down|download|database-export|document-export|rx
sys-write|Storage writes|arrow-circle-up|upload|database-import|document-import|tx
sys-retention|History retention horizon|history|clock-rotate-left|history|hourglass|history
sys-ring|Ring buffer capacity|circle|circle-notch|rotate-360|rotate-360|ring
# Redundancy & industrial
ha-vrrp|Virtual router group|server-environment|network-wired|server-2|virtual-machine|router
ha-master|VRRP master|star-full|crown|star|star-filled|star
ha-backup|VRRP backup|shield|shield|star-half|star-half|shield
ha-vip|Floating virtual address|location|location-dot|map-pin-share|ip|address4
ha-priority|Election priority|sort-precedence|ranking-star|sort-descending-numbers|sort-descending|bars
ha-preempt|Preempt lower priority master|arrow-up|up-long|arrow-big-up|upgrade|up
ha-failover|Switch to backup path|arrow-swap|right-left|arrow-fork|direction-fork|duplex
ha-failback|Return to primary path|reply|arrow-rotate-left|arrow-back-up|reset|loop
ha-heartbeat|HA heartbeat|pulse|heart-pulse|heartbeat|activity|pulse
ha-sync|Conntrack state replication|sync|arrows-rotate|refresh|renew|sync
ha-split|Split-brain detected|git-compare|code-fork|git-fork|split|fork
ha-wan|WAN failover group|globe|globe|world|earth|globe
ha-track|Tracked interface|eye|eye|eye|view|eye
ot-manager|MRP ring manager|star-empty|circle-nodes|topology-ring|chart-ring|ring
ot-client|MRP ring client|vm-connect|network-wired|topology-ring-2|network-4|peer
ot-blocked|Ring port blocked|circle-slash|ban|ban|misuse|ban
ot-recovery|Ring recovery interval|history|stopwatch|stopwatch|timer|clock
ot-hmi|Operator HMI panel|browser|display|device-desktop|screen|monitor
ot-sensor|Field sensor|radio-tower|satellite-dish|temperature-sun|sensor|probe
ot-clock|PTP grandmaster|watch|clock|clock-star|network-time-protocol|target
# Configuration, logs & alerts
cfg-tree|Configuration hierarchy|list-tree|folder-tree|list-tree|tree-view-alt|tree
cfg-diff|Compare revisions|git-compare|code-compare|git-compare|compare|duplex
cfg-added|Added configuration line|diff-added|square-plus|square-plus|add-alt|plus
cfg-removed|Removed configuration line|diff-removed|square-minus|square-minus|subtract-alt|minus
cfg-commit|Configuration commit|git-commit|code-commit|git-commit|commit|chain
cfg-rollback|Rollback revision|discard|rotate-left|history|reset|loop
cfg-redacted|Secret value redacted|eye-closed|eye-slash|eye-off|view-off|mask
cfg-audit|Audit trail|history|clock-rotate-left|list-search|document-view|history
log-journal|System journal|book|book|notebook|notebook|book
log-tail|Follow journal tail|output|terminal|terminal|terminal|terminal
log-event|Event timeline marker|milestone|flag|flag|flag|flag
log-debug|Debug severity|bug|bug|bug|debug|bug
log-info|Informational message|info|circle-info|info-circle|information|info
log-warning|Warning message|warning|triangle-exclamation|alert-triangle|warning-alt|warning
log-critical|Critical alarm|error|circle-exclamation|alert-octagon|error|alarm
alert-active|Active alert|bell-dot|bell|bell-ringing|notification|bell
alert-muted|Muted alert|bell-slash|bell-slash|bell-off|notification-off|mute
alert-resolved|Resolved alert|check-all|check-double|checks|checkmark-filled|check
alert-threshold|Alert threshold|settings|sliders|adjustments|threshold|limit
alert-unknown|State unknown|question|circle-question|help-circle|unknown|question
# Review & interface controls
action-search|Search entries|search|magnifying-glass|search|search|inspect
action-filter|Filter list|filter|filter|filter|filter|filter
action-sort|Change sort order|arrow-swap|sort|arrows-sort|arrows-vertical|sort
action-expand|Expand details|chevron-down|chevron-down|chevron-down|chevron-down|chevron-down
action-collapse|Collapse details|chevron-up|chevron-up|chevron-up|chevron-up|chevron-up
action-back|Previous view|arrow-left|arrow-left|arrow-left|arrow-left|left
action-forward|Next view|arrow-right|arrow-right|arrow-right|arrow-right|right
action-refresh|Refresh view|refresh|arrows-rotate|refresh|renew|sync
action-pause|Pause updates|debug-pause|pause|player-pause|pause|pause
action-resume|Resume updates|debug-start|play|player-play|play|play
action-copy|Copy value|copy|copy|copy|copy|mirror
action-export|Export snapshot|export|file-export|file-export|export|logout
action-download|Download file|cloud-download|download|download|download|rx
action-share|Share feedback|share|share-nodes|share|share|mesh
action-zoom-in|Zoom in|zoom-in|magnifying-glass-plus|zoom-in|zoom-in|zoom-in
action-zoom-out|Zoom out|zoom-out|magnifying-glass-minus|zoom-out|zoom-out|zoom-out
action-fullscreen|Enter wall display|screen-full|expand|maximize|maximize|expand
action-theme|Switch color theme|color-mode|circle-half-stroke|sun-moon|brightness-contrast|theme
action-pin|Pin to overview|pin|thumbtack|pin|pin|pin
action-close|Close panel|close|xmark|x|close|cross
`;

let group;
export const slots = inventory.trim().split('\n').flatMap(line => {
  if (line.startsWith('# ')) {
    group = line.slice(2);
    return [];
  }
  const [id, label, codicon, free, tabler, carbon, custom, pro = free] = line.split('|');
  return [{ id: `icon-${id}`, label, group, codicon, free, tabler, carbon, custom, pro }];
});
