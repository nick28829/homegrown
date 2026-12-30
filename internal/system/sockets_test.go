package system

import (
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestMain also plays the agent after a restart.
func TestMain(m *testing.M) {
	if os.Getenv("SOCKETS_TEST") != "" {
		_ = os.Setenv("LISTEN_PID", itoa(os.Getpid()))
		s := KeptSockets()
		l, err := s.Listen("web", "127.0.0.1:1") // cannot be opened again
		if err != nil {
			panic(err)
		}
		c, err := l.Accept()
		if err != nil {
			panic(err)
		}
		_, _ = io.WriteString(c, "after the restart")
		_ = c.Close()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func itoa(n int) string {
	if n < 10 {
		return string(rune('0' + n))
	}
	return itoa(n/10) + itoa(n%10)
}

// Connections that come between two agents wait for the second one.
func TestSocketsSurviveARestart(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "hg") // names of sockets must be short
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	path := filepath.Join(dir, "notify")
	systemd, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: path, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("NOTIFY_SOCKET", path)
	s := KeptSockets()
	l, err := s.Listen("web", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	text, control := make([]byte, 200), make([]byte, 200)
	_ = systemd.SetReadDeadline(time.Now().Add(5 * time.Second))
	n, c, _, _, err := systemd.ReadMsgUnix(text, control)
	if err != nil || !strings.Contains(string(text[:n]), "FDSTORE=1") || !strings.Contains(string(text[:n]), "FDNAME=web") {
		t.Fatalf("%q %v", text[:n], err)
	}
	messages, err := syscall.ParseSocketControlMessage(control[:c])
	if err != nil {
		t.Fatal(err)
	}
	fds, err := syscall.ParseUnixRights(&messages[0])
	if err != nil {
		t.Fatal(err)
	}
	address := l.Addr().String()
	_ = l.Close() // the first agent ends

	waiting, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatalf("a connection during the restart: %v", err)
	}
	next := exec.Command(os.Args[0])
	next.Env = append(os.Environ(), "SOCKETS_TEST=1", "LISTEN_FDS=1", "LISTEN_FDNAMES=web")
	next.ExtraFiles = []*os.File{os.NewFile(uintptr(fds[0]), "web")}
	next.Stderr = os.Stderr
	if err := next.Start(); err != nil {
		t.Fatal(err)
	}
	_ = waiting.SetReadDeadline(time.Now().Add(20 * time.Second))
	if b, err := io.ReadAll(waiting); string(b) != "after the restart" {
		t.Errorf("%q %v", b, err)
	}
	if err := next.Wait(); err != nil {
		t.Error(err)
	}
	s.Forget("web")
	if n, _, _, _, err = systemd.ReadMsgUnix(text, control); err != nil || !strings.Contains(string(text[:n]), "FDSTOREREMOVE=1") {
		t.Errorf("%q %v", text[:n], err)
	}
}

// Handing a socket to systemd must not make it block, or the agent would only
// stop once somebody connects.
func TestQuietSocketsClose(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "hg")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	path := filepath.Join(dir, "notify")
	systemd, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: path, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = systemd.Close() }()
	t.Setenv("NOTIFY_SOCKET", path)
	s := KeptSockets()
	l, err := s.Listen("web", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p, err := s.ListenPacket("dns", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{}, 2)
	go func() { _, _ = l.Accept(); done <- struct{}{} }()
	go func() { _, _, _ = p.ReadFrom(make([]byte, 10)); done <- struct{}{} }()
	time.Sleep(100 * time.Millisecond) // both wait now
	go func() { _ = l.Close(); done <- struct{}{} }()
	go func() { _ = p.Close(); done <- struct{}{} }()
	for range 4 {
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("a socket does not close")
		}
	}
}
