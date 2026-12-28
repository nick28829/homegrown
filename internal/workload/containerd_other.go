//go:build !linux

package workload

import "errors"

// NewContainerd only works on Linux.
func NewContainerd() (Runtime, error) { return nil, errors.New("containers need Linux") }
