//go:build !linux

package collect

// CollectNeighbors returns nil on non-Linux hosts.
func CollectNeighbors(_ map[int]string) ([]Neighbor, error) {
	return nil, nil
}
