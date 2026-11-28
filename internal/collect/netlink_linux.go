//go:build linux

package collect

import (
	"os"
	"syscall"
)

// CollectInterfaces queries the Linux kernel via read-only RTNetlink dumps
// (RTM_GETLINK, RTM_GETADDR, RTM_GETROUTE), enriches hardware properties from
// /sys/class/net, and optionally reads non-sensitive interface descriptions from
// /config/config.boot if readable.
func CollectInterfaces() (InterfaceSnapshot, error) {
	linkBuf, err := syscall.NetlinkRIB(syscall.RTM_GETLINK, syscall.AF_UNSPEC)
	if err != nil {
		return InterfaceSnapshot{}, err
	}
	links := ParseLinks(linkBuf)

	var addrs map[int][]Address
	if addrBuf, err := syscall.NetlinkRIB(syscall.RTM_GETADDR, syscall.AF_UNSPEC); err == nil {
		addrs = ParseAddrs(addrBuf)
	}

	EnrichFromSysfs(os.DirFS("/"), links)

	var meta map[string]VyOSMeta
	if data, err := os.ReadFile("/config/config.boot"); err == nil {
		meta = ParseVyOSInterfaceMeta(string(data))
	}

	ordered := BuildHierarchy(links, addrs, meta)
	indexToName := make(map[int]string, len(ordered))
	for _, iface := range ordered {
		indexToName[iface.Index] = iface.Name
	}

	var defRoute *DefaultRoute
	if routeBuf, err := syscall.NetlinkRIB(syscall.RTM_GETROUTE, syscall.AF_UNSPEC); err == nil {
		defRoute = ParseDefaultRoute(routeBuf, indexToName)
	}

	return InterfaceSnapshot{
		Interfaces:   ordered,
		DefaultRoute: defRoute,
	}, nil
}
