//go:build linux

package storage

import (
	"bufio"
	"os"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

func fallocateFile(f *os.File, size int64) error {
	return unix.Fallocate(int(f.Fd()), 0, 0, size)
}

// hasSpaceHeadroom verifies that allocating needBytes still leaves at least 20%
// free space on the target partition (protecting VyOS image upgrades).
func hasSpaceHeadroom(dir string, needBytes uint64) (ok bool, availBytes, totalBytes uint64) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil || st.Blocks == 0 {
		return true, 0, 0
	}
	bsize := uint64(max(st.Bsize, 0))
	totalBytes = st.Blocks * bsize
	availBytes = st.Bavail * bsize
	if availBytes <= needBytes {
		return false, availBytes, totalBytes
	}
	after := availBytes - needBytes
	return after*5 >= totalBytes, availBytes, totalBytes // after >= 20% of total
}

func readSelfWriteBytes() uint64 {
	f, err := os.Open("/proc/self/io")
	if err != nil {
		return 0
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "write_bytes:") {
			v, err := strconv.ParseUint(strings.TrimSpace(strings.TrimPrefix(line, "write_bytes:")), 10, 64)
			if err == nil {
				return v
			}
		}
	}
	return 0
}
