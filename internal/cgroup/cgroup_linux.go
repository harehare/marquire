package cgroup

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/containerd/cgroups/v3/cgroup2"
	"golang.org/x/sys/unix"
)

const (
	mount = "/sys/fs/cgroup"
	// leaf is where this process lives, so that the group above it can give controllers to the
	// groups of the databases.
	leaf = "supervisor"
)

// Manager starts processes in cgroups of their own.
type Manager struct {
	parent string // under the mount point: /system.slice/marquire.service
	root   *cgroup2.Manager
	res    *cgroup2.Resources
	log    *slog.Logger
	seq    atomic.Uint64
	// noSwapLimit is set once the kernel turns out not to account swap (no memory.swap.max).
	noSwapLimit atomic.Bool
}

func open(l Limits, log *slog.Logger) (*Manager, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(mount, &st); err != nil || st.Type != unix.CGROUP2_SUPER_MAGIC {
		return nil, errors.New("cgroup v2 is not mounted at " + mount)
	}

	own, err := cgroup2.PidGroupPath(os.Getpid())
	if err != nil {
		return nil, err
	}

	parent := strings.TrimSuffix(own, "/"+leaf)
	dir := filepath.Join(mount, parent)

	if err := unix.Access(dir, unix.W_OK); err != nil {
		return nil, fmt.Errorf("cannot write %s: the service needs its own cgroup (systemd: Delegate=yes): %w", dir, err)
	}

	res := &cgroup2.Resources{}
	if l.Memory > 0 {
		high := l.Memory / 10 * 9 // slowed down before it is killed
		res.Memory = &cgroup2.Memory{Max: &l.Memory, High: &high}
	}

	if l.CPUs > 0 {
		const period = uint64(100000)
		quota := int64(l.CPUs * float64(period))
		res.CPU = &cgroup2.CPU{Max: cgroup2.NewCPUMax(&quota, ptr(period))}
	}

	root, err := cgroup2.Load(parent)
	if err != nil {
		return nil, err
	}

	have, err := root.Controllers()
	if err != nil {
		return nil, err
	}

	for _, c := range res.EnabledControllers() {
		if !contains(have, c) {
			return nil, fmt.Errorf("the %s controller is not available in %s (it must be enabled in the cgroup above, which systemd does for Delegate=yes)", c, dir)
		}
	}

	if own == parent { // not yet moved
		me, err := cgroup2.NewManager(mount, parent+"/"+leaf, &cgroup2.Resources{})
		if err != nil {
			return nil, err
		}

		if err := me.AddProc(uint64(os.Getpid())); err != nil {
			return nil, fmt.Errorf("cannot move into %s/%s: %w", parent, leaf, err)
		}
	}

	return &Manager{parent: parent, root: root, res: res, log: log}, nil
}

// resources are the settings of a new cgroup. Memory over the limit must not go to swap, or the
// process would not be killed, only slow the whole host down.
func (m *Manager) resources() *cgroup2.Resources {
	r := *m.res
	if r.Memory != nil && !m.noSwapLimit.Load() {
		mem := *r.Memory
		mem.Swap = ptr(int64(0))
		r.Memory = &mem
	}

	return &r
}

// swapNotAccounted says whether err is the kernel saying it has no limit for swap, and from now
// on leaves it out.
func (m *Manager) swapNotAccounted(err error) bool {
	if !errors.Is(err, fs.ErrNotExist) || m.noSwapLimit.Load() {
		return false
	}

	m.noSwapLimit.Store(true)
	m.log.Warn("this kernel does not account swap, so a database over its memory limit may use swap before it is killed (boot with swapaccount=1)")

	return true
}

// Attach makes cmd start inside a new cgroup with the limits. Call release once the process has
// been waited for: it removes the cgroup and says if the process was killed for its memory.
// A nil Manager attaches nothing.
func (m *Manager) Attach(cmd *exec.Cmd, name string) (release func(), err error) {
	if m == nil {
		return func() {}, nil
	}

	label := fmt.Sprintf("mq-db-%s-%d", name, m.seq.Add(1))

	child, err := m.root.NewChild(label, m.resources())
	if m.swapNotAccounted(err) {
		child, err = m.root.NewChild(label, m.resources())
	}

	if err != nil {
		return nil, fmt.Errorf("cannot make a cgroup: %w", err)
	}

	path := filepath.Join(mount, m.parent, label)

	dir, err := os.Open(path)
	if err != nil {
		_ = child.Delete()
		return nil, err
	}

	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.UseCgroupFD, cmd.SysProcAttr.CgroupFD = true, int(dir.Fd())

	var once atomic.Bool

	return func() {
		if !once.CompareAndSwap(false, true) {
			return
		}
		defer dir.Close()

		if s, err := child.StatFiltered(cgroup2.StatMemoryEvents); err == nil && s.MemoryEvents != nil && s.MemoryEvents.OomKill > 0 {
			m.log.Warn("mq-db was killed for using more memory than its limit", "cgroup", label, "limit_bytes", *m.res.Memory.Max)
		}
		_ = child.Kill() // whatever the process left behind

		// The kernel empties the group a moment after the process is gone.
		for i := 0; i < 50; i++ {
			if err = child.Delete(); err == nil {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		m.log.Warn("cannot remove a cgroup", "cgroup", label, "error", err)
	}, nil
}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}

	return false
}

func ptr[T any](v T) *T { return &v }
