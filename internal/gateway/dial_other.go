//go:build !linux

package gateway

import "syscall"

func giveUp(_, _ string, _ syscall.RawConn) error { return nil }
