package main

import (
	"encoding/binary"
	"log"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// The fencer is a separate process that kills Postgres when the agent stops
// extending its deadline, for example because the agent hangs. It touches only
// this database, unlike a hardware watchdog that resets the machine.

const fenceSock = "/data/fence.sock"

// bootNow uses CLOCK_BOOTTIME: comparable across processes, unaffected by
// clock changes, and it advances during suspend.
func bootNow() int64 {
	var ts unix.Timespec
	_ = unix.ClockGettime(unix.CLOCK_BOOTTIME, &ts)
	return ts.Nano()
}

// setFence arms the fencer for the given time from now, or disarms it with 0.
func setFence(d time.Duration) error {
	c, err := net.Dial("unixgram", fenceSock)
	if err != nil {
		return err
	}
	defer c.Close()
	var deadline int64
	if d > 0 {
		deadline = bootNow() + int64(d)
	}
	_, err = c.Write(binary.LittleEndian.AppendUint64(nil, uint64(deadline)))
	return err
}

func runFencer() {
	_ = os.Remove(fenceSock)
	c, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: fenceSock, Net: "unixgram"})
	if err != nil {
		log.Fatal(err)
	}
	var deadline atomic.Int64
	go func() {
		buf := make([]byte, 8)
		for {
			if n, err := c.Read(buf); err == nil && n == 8 {
				deadline.Store(int64(binary.LittleEndian.Uint64(buf)))
			}
		}
	}()
	for range time.Tick(50 * time.Millisecond) {
		if d := deadline.Load(); d != 0 && bootNow() > d {
			log.Printf("FENCE: deadline passed, killing Postgres")
			killPostgres()
			deadline.CompareAndSwap(d, 0)
		}
	}
}

// killPostgres kills the postmaster and all its children. In production this
// would be a single write to cgroup.kill.
func killPostgres() {
	pid := postmasterPID()
	if pid == 0 {
		return
	}
	victims := []int{pid}
	stats, _ := filepath.Glob("/proc/[0-9]*/stat")
	for _, p := range stats {
		s, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		f := strings.Fields(string(s[strings.LastIndexByte(string(s), ')')+1:]))
		if len(f) > 1 && f[1] == strconv.Itoa(pid) {
			child, _ := strconv.Atoi(strings.Split(p, "/")[2])
			victims = append(victims, child)
		}
	}
	for _, v := range victims {
		_ = syscall.Kill(v, syscall.SIGKILL)
	}
}
