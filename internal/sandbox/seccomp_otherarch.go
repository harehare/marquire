//go:build linux && !amd64 && !arm64

package sandbox

import "errors"

func filterSyscalls() error { return errors.New("no system call filter for this architecture") }
