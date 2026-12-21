// Package cgroup limits the memory and CPU of each mq-db with cgroup v2, so that one database
// cannot take the host from the others. It does nothing to confine what a process can reach: see
// package sandbox for that.
//
// The service must own its cgroup: under systemd, Delegate=yes. It moves itself into a leaf of
// that cgroup (a cgroup with processes cannot hand controllers to its children) and starts every
// mq-db in a cgroup of its own beside it.
package cgroup

import (
	"fmt"
	"log/slog"
	"os"
	"runtime"
	"strconv"
	"strings"
)

// Limits are what one mq-db may use. A zero value is no limit.
type Limits struct {
	Memory int64   // bytes; the process is killed above it
	CPUs   float64 // CPU time, in cores
}

// Stats is what one group has used: the memory it holds now, and the CPU time it has used since it
// started (it only grows, and starts again at zero with a new process).
type Stats struct {
	MemoryBytes int64
	CPUMicros   int64
}

// Open prepares the limits, which are the defaults of what is started with none of its own, or returns nil (which Attach accepts) when
// MARQUIRE_CGROUP=off, or the host cannot do it and required is false. On Linux a host that cannot
// is an error when required.
func Open(l Limits, required bool, log *slog.Logger) (*Manager, error) {
	if os.Getenv("MARQUIRE_CGROUP") == "off" {
		log.Warn("mq-db has no memory or CPU limit: MARQUIRE_CGROUP=off")
		return nil, nil
	}

	m, err := open(l, log)
	if err == nil {
		return m, nil
	}

	if required && runtime.GOOS == "linux" {
		return nil, fmt.Errorf("cannot limit mq-db: %w (MARQUIRE_CGROUP=off runs it without limits)", err)
	}

	log.Warn("mq-db has no memory or CPU limit", "reason", err)

	return nil, nil
}

// ParseBytes reads a size such as 512MiB, 2GiB, 1G or a plain number of bytes.
func ParseBytes(s string) (int64, error) {
	s = strings.TrimSpace(s)
	units := []struct {
		suffix string
		n      int64
	}{{"KiB", 1 << 10}, {"MiB", 1 << 20}, {"GiB", 1 << 30}, {"TiB", 1 << 40}, {"K", 1 << 10}, {"M", 1 << 20}, {"G", 1 << 30}, {"T", 1 << 40}, {"B", 1}}
	mult := int64(1)

	for _, u := range units {
		if strings.HasSuffix(s, u.suffix) {
			s, mult = strings.TrimSpace(strings.TrimSuffix(s, u.suffix)), u.n
			break
		}
	}

	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 || n > (1<<62)/mult {
		return 0, fmt.Errorf("%q is not a size such as 512MiB or 2GiB", s)
	}

	return n * mult, nil
}
