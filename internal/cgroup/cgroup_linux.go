package cgroup

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"math"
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
	// maxPids is how many processes and threads one mq-db may have. It is a guard against a fork
	// bomb, not a tuning knob: mq-db's own worker and blocking-task threads (several hundred at
	// most) stay far below it.
	maxPids = 2048
)

// Manager starts processes in cgroups of their own.
type Manager struct {
	parent   string // under the mount point: /system.slice/marquire.service
	root     *cgroup2.Manager
	defaults Limits // for what a caller leaves at zero
	pids     bool   // the pids controller is available, so a group's process count is limited
	log      *slog.Logger
	seq      atomic.Uint64
	// noSwapLimit is set once the kernel turns out not to account swap (no memory.swap.max).
	noSwapLimit atomic.Bool
}

// Group is the cgroup of one process.
type Group struct {
	m     *Manager
	child *cgroup2.Manager
	label string
	dir   *os.File
	limit atomic.Pointer[Limits]
	once  atomic.Bool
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

	root, err := cgroup2.Load(parent)
	if err != nil {
		return nil, err
	}

	have, err := root.Controllers()
	if err != nil {
		return nil, err
	}

	for _, c := range []string{"memory", "cpu"} {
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

	// Optional: a host without it still limits memory and CPU.
	pids := contains(have, "pids")
	if !pids {
		log.Warn("the number of processes of a database is not limited: the pids controller is not available (systemd: Delegate=yes)")
	}

	return &Manager{parent: parent, root: root, defaults: l, pids: pids, log: log}, nil
}

// resources are the cgroup settings for l, with the manager's defaults where l has none.
func (m *Manager) resources(l Limits) (*cgroup2.Resources, Limits) {
	if l.Memory <= 0 {
		l.Memory = m.defaults.Memory
	}

	if l.CPUs <= 0 {
		l.CPUs = m.defaults.CPUs
	}

	mem, high, quota := int64(math.MaxInt64), int64(math.MaxInt64), int64(math.MaxInt64)
	if l.Memory > 0 {
		mem, high = l.Memory, l.Memory/10*9 // slowed down before it is killed
	}

	const period = uint64(100000)

	max := cgroup2.NewCPUMax(nil, ptr(period))
	if l.CPUs > 0 {
		quota = int64(l.CPUs * float64(period))
		max = cgroup2.NewCPUMax(&quota, ptr(period))
	}

	mem2 := &cgroup2.Memory{Max: &mem, High: &high}
	if l.Memory > 0 && !m.noSwapLimit.Load() {
		// Memory over the limit would otherwise go to swap: the process would not be killed, but
		// would slow the whole host down.
		mem2.Swap = ptr(int64(0))
	}

	r := &cgroup2.Resources{Memory: mem2, CPU: &cgroup2.CPU{Max: max}}
	if m.pids {
		r.Pids = &cgroup2.Pids{Max: maxPids}
	}

	return r, l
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

// Attach makes cmd start inside a new cgroup with the limits l, where zero is the manager's
// default. Call Release once the process has been waited for. A nil Manager attaches nothing and
// returns a nil Group, which is safe to use.
func (m *Manager) Attach(cmd *exec.Cmd, name string, l Limits) (*Group, error) {
	if m == nil {
		return nil, nil
	}

	label := fmt.Sprintf("mq-db-%s-%d", name, m.seq.Add(1))
	res, eff := m.resources(l)

	child, err := m.root.NewChild(label, res)
	if m.swapNotAccounted(err) {
		res, eff = m.resources(l)
		child, err = m.root.NewChild(label, res)
	}

	if err != nil {
		return nil, fmt.Errorf("cannot make a cgroup: %w", err)
	}

	dir, err := os.Open(filepath.Join(mount, m.parent, label))
	if err != nil {
		_ = child.Delete()
		return nil, err
	}

	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.UseCgroupFD, cmd.SysProcAttr.CgroupFD = true, int(dir.Fd())

	g := &Group{m: m, child: child, label: label, dir: dir}
	g.limit.Store(&eff)

	return g, nil
}

// Update changes the limits of a running process. Memory the process already uses above a lowered
// limit is reclaimed, or the process is killed.
func (g *Group) Update(l Limits) error {
	if g == nil {
		return nil
	}

	res, eff := g.m.resources(l)
	if *g.limit.Load() == eff {
		return nil
	}

	err := g.child.Update(res)
	if g.m.swapNotAccounted(err) {
		res, eff = g.m.resources(l)
		err = g.child.Update(res)
	}

	if err != nil {
		return err
	}
	g.limit.Store(&eff)

	return nil
}

// Limits are what the group is limited to now, with defaults filled in.
func (g *Group) Limits() Limits {
	if g == nil {
		return Limits{}
	}

	return *g.limit.Load()
}

// Stats reads what the group uses now. It reports false for a nil group or when the kernel
// cannot say.
func (g *Group) Stats() (Stats, bool) {
	if g == nil {
		return Stats{}, false
	}

	m, err := g.child.StatFiltered(cgroup2.StatCPU | cgroup2.StatMemory)
	if err != nil || m == nil || m.Memory == nil || m.CPU == nil {
		return Stats{}, false
	}

	return Stats{MemoryBytes: int64(m.Memory.Usage), CPUMicros: int64(m.CPU.UsageUsec)}, true
}

// Release removes the cgroup, and says if its process was killed for its memory.
func (g *Group) Release() {
	if g == nil || !g.once.CompareAndSwap(false, true) {
		return
	}
	defer g.dir.Close()

	if s, err := g.child.StatFiltered(cgroup2.StatMemoryEvents); err == nil && s.MemoryEvents != nil && s.MemoryEvents.OomKill > 0 {
		g.m.log.Warn("mq-db was killed for using more memory than its limit", "cgroup", g.label, "limit_bytes", g.limit.Load().Memory)
	}
	_ = g.child.Kill() // whatever the process left behind

	var err error
	// The kernel empties the group a moment after the process is gone.
	for i := 0; i < 50; i++ {
		if err = g.child.Delete(); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	g.m.log.Warn("cannot remove a cgroup", "cgroup", g.label, "error", err)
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
