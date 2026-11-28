//go:build !linux

package collect

import (
	"fmt"
	"net"
	"net/netip"
)

// CollectInterfaces provides a portable best-effort snapshot via Go's net package
// when running `-mode live` on non-Linux development hosts (e.g. macOS).
func CollectInterfaces() (InterfaceSnapshot, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return InterfaceSnapshot{}, err
	}
	links := make([]Interface, 0, len(ifaces))
	addrs := make(map[int][]Address, len(ifaces))
	for _, ni := range ifaces {
		var flags uint32
		if ni.Flags&net.FlagUp != 0 {
			flags |= iffUp
		}
		if ni.Flags&net.FlagRunning != 0 {
			flags |= iffRunning | iffLowerUp
		}
		if ni.Flags&net.FlagLoopback != 0 {
			flags |= iffLoopback
		}
		if ni.Flags&net.FlagPointToPoint != 0 {
			flags |= iffPointToPoint
		}
		mac := ni.HardwareAddr.String()
		if mac == "" {
			mac = "n/a"
		}
		linkUp := ni.Flags&net.FlagUp != 0 && (ni.Flags&net.FlagRunning != 0 || ni.Flags&net.FlagLoopback != 0)
		state, sl := "Down", "A/D"
		if linkUp {
			state, sl = "Up", "u/u"
		} else if ni.Flags&net.FlagUp != 0 {
			sl = "u/D"
		}
		links = append(links, Interface{
			Index:   ni.Index,
			Name:    ni.Name,
			AdminUp: ni.Flags&net.FlagUp != 0,
			LinkUp:  linkUp,
			State:   state,
			SL:      sl,
			MTU:     ni.MTU,
			MAC:     mac,
			Flags:   flags,
			VRF:     "default",
		})
		if list, err := ni.Addrs(); err == nil {
			for _, a := range list {
				if ipNet, ok := a.(*net.IPNet); ok {
					if addr, ok := netip.AddrFromSlice(ipNet.IP); ok {
						addr = addr.Unmap()
						ones, _ := ipNet.Mask.Size()
						addrs[ni.Index] = append(addrs[ni.Index], Address{
							CIDR:  fmt.Sprintf("%s/%d", addr.String(), ones),
							Scope: classifyIPScope(addr),
						})
					}
				}
			}
		}
	}
	return InterfaceSnapshot{
		Interfaces: BuildHierarchy(links, addrs, nil),
	}, nil
}
