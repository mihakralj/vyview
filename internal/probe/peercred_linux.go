//go:build linux

package probe

import (
	"bufio"
	"log"
	"net"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

type peerCredListener struct {
	net.Listener
	allowedUIDs map[uint32]struct{}
}

func wrapProbePeerCheck(ln net.Listener, explicit []uint32) net.Listener {
	allowed := map[uint32]struct{}{0: {}}
	if euid := os.Geteuid(); euid >= 0 {
		allowed[uint32(euid)] = struct{}{} //nolint:gosec // G115: POSIX UID fits in uint32
	}
	if len(explicit) > 0 {
		allowed = make(map[uint32]struct{}, len(explicit))
		for _, uid := range explicit {
			allowed[uid] = struct{}{}
		}
	} else {
		for _, name := range []string{"vyos", "vyview"} {
			if uid, ok := lookupUID(name); ok {
				allowed[uid] = struct{}{}
			}
		}
	}
	return &peerCredListener{Listener: ln, allowedUIDs: allowed}
}

func (l *peerCredListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if uc, ok := c.(*net.UnixConn); ok {
			if !l.peerAllowed(uc) {
				_ = c.Close()
				continue
			}
		}
		return c, nil
	}
}

func (l *peerCredListener) peerAllowed(uc *net.UnixConn) bool {
	raw, err := uc.SyscallConn()
	if err != nil {
		return false
	}
	var cred *unix.Ucred
	var credErr error
	if err := raw.Control(func(fd uintptr) {
		cred, credErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil || credErr != nil || cred == nil {
		return false
	}
	if _, ok := l.allowedUIDs[cred.Uid]; !ok {
		log.Printf("vyview-probe: rejected peer uid=%d gid=%d pid=%d", cred.Uid, cred.Gid, cred.Pid)
		return false
	}
	return true
}

func lookupUID(username string) (uint32, bool) {
	f, err := os.Open("/etc/passwd")
	if err != nil {
		return 0, false
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		parts := strings.Split(sc.Text(), ":")
		if len(parts) >= 3 && parts[0] == username {
			if v, err := strconv.ParseUint(parts[2], 10, 32); err == nil {
				return uint32(v), true
			}
			return 0, false
		}
	}
	return 0, false
}
