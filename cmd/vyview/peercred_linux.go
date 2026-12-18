//go:build linux

package main

import (
	"bufio"
	"log"
	"net"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// peerCredListener wraps a Unix domain listener and rejects connections whose
// SO_PEERCRED UID is not root, the current process UID, or an allowed local
// reverse-proxy user (www-data / nginx).
type peerCredListener struct {
	net.Listener
	allowedUIDs map[uint32]struct{}
}

func wrapUnixPeerCheck(ln net.Listener) net.Listener {
	allowed := map[uint32]struct{}{0: {}}
	if euid := os.Geteuid(); euid >= 0 {
		allowed[uint32(euid)] = struct{}{} //nolint:gosec // G115: POSIX UID fits in uint32
	}
	for _, name := range []string{"www-data", "nginx"} {
		if uid, ok := lookupPasswdUID(name); ok {
			allowed[uid] = struct{}{}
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
		log.Printf("rejected unix socket peer uid=%d gid=%d pid=%d", cred.Uid, cred.Gid, cred.Pid)
		return false
	}
	return true
}

func lookupPasswdUID(username string) (uint32, bool) {
	f, err := os.Open("/etc/passwd")
	if err != nil {
		return 0, false
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		parts := strings.Split(sc.Text(), ":")
		if len(parts) >= 3 && parts[0] == username {
			v, err := strconv.ParseUint(parts[2], 10, 32)
			if err == nil {
				return uint32(v), true
			}
			return 0, false
		}
	}
	return 0, false
}
