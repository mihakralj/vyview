//go:build linux

package collect

import "syscall"

// CollectNeighbors queries the Linux ARP/NDP neighbor cache via read-only RTM_GETNEIGH.
func CollectNeighbors(indexToName map[int]string) ([]Neighbor, error) {
	buf, err := syscall.NetlinkRIB(syscall.RTM_GETNEIGH, syscall.AF_UNSPEC)
	if err != nil {
		return nil, err
	}
	return ParseNeighbors(buf, indexToName), nil
}
