package system

import (
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

// Sockets are kept by systemd while the agent restarts, so that connections
// and queries wait for a moment instead of failing. Without systemd they are
// opened as usual.
type Sockets struct {
	mu   sync.Mutex
	kept map[string]*os.File // from before the restart, by name
}

// KeptSockets takes over what systemd kept. It may only be called once.
func KeptSockets() *Sockets {
	s := &Sockets{kept: map[string]*os.File{}}
	pid, _ := strconv.Atoi(os.Getenv("LISTEN_PID"))
	n, _ := strconv.Atoi(os.Getenv("LISTEN_FDS"))
	names := strings.Split(os.Getenv("LISTEN_FDNAMES"), ":")
	for _, v := range []string{"LISTEN_PID", "LISTEN_FDS", "LISTEN_FDNAMES"} {
		_ = os.Unsetenv(v) // not for the programs that the agent starts
	}
	if pid != os.Getpid() || len(names) != n {
		return s
	}
	for i, name := range names {
		fd := 3 + i
		syscall.CloseOnExec(fd)
		if s.kept[name] != nil {
			_ = syscall.Close(fd)
			continue
		}
		s.kept[name] = os.NewFile(uintptr(fd), name)
	}
	return s
}

func (s *Sockets) take(name string) *os.File {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.kept[name]
	delete(s.kept, name)
	return f
}

// Listen opens a TCP port, or continues with the one from before the restart.
func (s *Sockets) Listen(name, address string) (net.Listener, error) {
	if f := s.take(name); f != nil {
		l, err := net.FileListener(f)
		_ = f.Close()
		if err == nil {
			return l, nil
		}
		s.Forget(name)
	}
	l, err := net.Listen("tcp", address)
	if err == nil {
		keep(name, l.(syscall.Conn))
	}
	return l, err
}

// ListenPacket does the same for UDP.
func (s *Sockets) ListenPacket(name, address string) (net.PacketConn, error) {
	if f := s.take(name); f != nil {
		c, err := net.FilePacketConn(f)
		_ = f.Close()
		if err == nil {
			return c, nil
		}
		s.Forget(name)
	}
	c, err := net.ListenPacket("udp", address)
	if err == nil {
		keep(name, c.(syscall.Conn))
	}
	return c, err
}

// Forget closes a socket that is not needed any more. Otherwise connections to
// it would wait forever.
func (s *Sockets) Forget(name string) {
	if f := s.take(name); f != nil {
		_ = f.Close()
	}
	_ = notify("FDSTOREREMOVE=1\nFDNAME=" + name)
}

// keep fails without systemd, or with an old one. Then a restart is noticed.
// It must not use File().Fd(), which makes the socket block for everyone.
func keep(name string, l syscall.Conn) {
	c, err := l.SyscallConn()
	if err == nil {
		failed := c.Control(func(fd uintptr) {
			err = notify("FDSTORE=1\nFDPOLL=0\nFDNAME="+name, int(fd)) //nolint:gosec // file descriptors are small
		})
		err = errors.Join(err, failed)
	}
	if err != nil {
		log.Printf("%s is not kept during restarts: %v", name, err)
	}
}

func notify(text string, fds ...int) error {
	to := os.Getenv("NOTIFY_SOCKET")
	if to == "" {
		return nil // not started by systemd
	}
	// The net package cannot send file descriptors to a named socket without
	// having a name itself.
	from, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_DGRAM, 0)
	if err != nil {
		return fmt.Errorf("systemd: %w", err)
	}
	defer func() { _ = syscall.Close(from) }()
	syscall.CloseOnExec(from)
	var rights []byte
	if len(fds) > 0 {
		rights = syscall.UnixRights(fds...)
	}
	if err := syscall.Sendmsg(from, []byte(text), rights, &syscall.SockaddrUnix{Name: to}, 0); err != nil {
		return fmt.Errorf("systemd: %w", err)
	}
	return nil
}
