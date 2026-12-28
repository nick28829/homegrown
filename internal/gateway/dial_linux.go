package gateway

import (
	"syscall"

	"golang.org/x/sys/unix"
)

// giveUp ends connections whose data nobody confirms for 5 s.
func giveUp(_, _ string, c syscall.RawConn) error {
	var err error
	if e := c.Control(func(fd uintptr) {
		err = unix.SetsockoptInt(int(fd), unix.IPPROTO_TCP, unix.TCP_USER_TIMEOUT, 5000)
	}); e != nil {
		return e
	}
	return err
}
