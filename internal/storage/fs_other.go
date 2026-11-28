//go:build !linux

package storage

func hasSpaceHeadroom(_ string, _ uint64) (bool, uint64, uint64) {
	return true, 0, 0
}

func readSelfWriteBytes() uint64 {
	return 0
}
