//go:build linux

package collect

import (
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

var (
	cfgCacheMu    sync.Mutex
	cfgCacheMtime time.Time
	cfgCacheSize  int64
	cfgCacheMeta  map[string]VyOSMeta
)

// CollectInterfaces queries the Linux kernel via read-only RTNetlink dumps
// (RTM_GETLINK, RTM_GETADDR, RTM_GETROUTE), enriches hardware properties from
// /sys/class/net, and caches non-sensitive interface descriptions from
// /config/config.boot by mtime so unchanged config is not reparsed every second.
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
	for i := range links {
		if links[i].Driver == "" {
			if target, err := os.Readlink(filepath.Join("/sys/class/net", links[i].Name, "device", "driver")); err == nil {
				links[i].Driver = filepath.Base(target)
			}
		}
	}

	meta := cachedVyOSMeta("/config/config.boot")

	ordered := BuildHierarchy(links, addrs, meta)
	indexToName := make(map[int]string, len(ordered))
	for _, iface := range ordered {
		indexToName[iface.Index] = iface.Name
	}

	var defRoute *DefaultRoute
	if routeBuf, err := syscall.NetlinkRIB(syscall.RTM_GETROUTE, syscall.AF_UNSPEC); err == nil {
		defRoute = ParseDefaultRoute(routeBuf, indexToName)
	}

	neighs, _ := CollectNeighbors(indexToName)

	return InterfaceSnapshot{
		Interfaces:   ordered,
		DefaultRoute: defRoute,
		Neighbors:    neighs,
	}, nil
}

func cachedVyOSMeta(cfgPath string) map[string]VyOSMeta {
	info, err := os.Stat(cfgPath)
	if err != nil {
		return nil
	}
	cfgCacheMu.Lock()
	defer cfgCacheMu.Unlock()
	if cfgCacheMeta != nil && info.ModTime().Equal(cfgCacheMtime) && info.Size() == cfgCacheSize {
		return cfgCacheMeta
	}
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		return cfgCacheMeta
	}
	cfgCacheMeta = ParseVyOSInterfaceMeta(string(data))
	cfgCacheMtime = info.ModTime()
	cfgCacheSize = info.Size()
	return cfgCacheMeta
}
