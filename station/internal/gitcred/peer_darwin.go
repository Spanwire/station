//go:build darwin

package gitcred

import (
	"errors"
	"net"

	"golang.org/x/sys/unix"
)

// peerCredPid is the pid of the process at the other end of a unix socket, as the kernel says (LOCAL_PEERPID).
func peerCredPid(c net.Conn) (int, error) {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return 0, errors.New("not a unix socket")
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return 0, err
	}
	pid, serr := 0, error(nil)
	if err := raw.Control(func(fd uintptr) { pid, serr = unix.GetsockoptInt(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERPID) }); err != nil {
		return 0, err
	}
	return pid, serr
}

// peerPid says which process is at the other end of the socket.
var peerPid = peerCredPid
