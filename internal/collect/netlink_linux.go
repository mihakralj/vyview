//go:build linux

package collect

import (
	"io"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

const slowNetlinkTTL = 10 * time.Second

var (
	cfgCacheMu    sync.Mutex
	cfgCacheMtime time.Time
	cfgCacheSize  int64
	cfgCacheMeta  map[string]VyOSMeta

	slowNetMu     sync.Mutex
	slowNetAt     time.Time
	cachedRoute   *DefaultRoute
	cachedRoute6  *DefaultRoute
	cachedNeighs  []Neighbor
)

// CollectInterfaces queries the Linux kernel via read-only RTNetlink dumps
// (RTM_GETLINK, RTM_GETADDR, RTM_GETROUTE), enriches hardware properties from
// /sys/class/net, and caches non-sensitive interface descriptions from
// /config/config.boot by mtime so unchanged config is not reparsed every second.
// Full routing and neighbor table dumps are cached for 10 s so large BGP/ARP
// tables are not walked at 1 Hz.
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

	var defRoute, defRoute6 *DefaultRoute
	var neighs []Neighbor
	now := time.Now()
	slowNetMu.Lock()
	refreshSlow := slowNetAt.IsZero() || now.Sub(slowNetAt) >= slowNetlinkTTL
	if !refreshSlow {
		defRoute, defRoute6, neighs = cachedRoute, cachedRoute6, cachedNeighs
	}
	slowNetMu.Unlock()

	if refreshSlow {
		if routeBuf, err := syscall.NetlinkRIB(syscall.RTM_GETROUTE, syscall.AF_UNSPEC); err == nil {
			defRoute, defRoute6 = ParseDefaultRoutes(routeBuf, indexToName)
			if defRoute == nil {
				defRoute = defRoute6
			}
		}
		neighs, _ = CollectNeighbors(indexToName)
		slowNetMu.Lock()
		cachedRoute, cachedRoute6, cachedNeighs = defRoute, defRoute6, neighs
		slowNetAt = now
		slowNetMu.Unlock()
	}

	return InterfaceSnapshot{
		Interfaces:    ordered,
		DefaultRoute:  defRoute,
		DefaultRoute6: defRoute6,
		Neighbors:     neighs,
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
	f, err := os.Open(cfgPath) //nolint:gosec // G304: VyOS config.boot path from trusted probe config
	if err != nil {
		return cfgCacheMeta
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, 16<<20))
	if err != nil {
		return cfgCacheMeta
	}
	cfgCacheMeta = ParseVyOSInterfaceMeta(string(data))
	cfgCacheMtime = info.ModTime()
	cfgCacheSize = info.Size()
	return cfgCacheMeta
}
