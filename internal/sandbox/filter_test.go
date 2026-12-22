package sandbox

import (
	"encoding/binary"
	"testing"

	"golang.org/x/net/bpf"
)

// The program is run by the BPF interpreter, so that what it lets through is tested on any system.
// The interpreter reads big-endian words, and the kernel native ones, so each word of seccomp_data
// is written big-endian here.
func TestFilter(t *testing.T) {
	s := syscalls{
		arch: 7, maxNumber: 1000,
		socket: 1, sendto: 2, sendmsg: 3, sendmmsg: 4, kill: 5, tkill: 6, tgkill: 7, prlimit: 8,
		sigqueue: 9, tgsigqueue: 10, pidfdSendSignal: 11, denied: []uint32{12, 13},
	}
	const self = 4242
	vm, err := bpf.NewVM(filter(s, self))
	if err != nil {
		t.Fatal(err)
	}

	run := func(arch, nr uint32, args ...uint32) uint32 {
		t.Helper()
		data := make([]byte, 64)
		binary.BigEndian.PutUint32(data[offNumber:], nr)
		binary.BigEndian.PutUint32(data[offArch:], arch)

		for i, a := range args {
			binary.BigEndian.PutUint32(data[offArg(uint32(i)):], a)
		}

		n, err := vm.Run(data)
		if err != nil {
			t.Fatal(err)
		}

		return uint32(n)
	}

	const cloexec, nonblock = 0o2000000, 0o4000
	for _, c := range []struct {
		name string
		nr   uint32
		args []uint32
		want uint32
	}{
		{"tcp", 1, []uint32{afInet, sockStream | cloexec | nonblock, 0}, retAllow},
		{"tcp6", 1, []uint32{afInet6, sockStream, protoTCP}, retAllow},
		{"udp", 1, []uint32{afInet, 2, 0}, retPermission},
		{"multipath tcp", 1, []uint32{afInet, sockStream, 262}, retPermission},
		{"unix", 1, []uint32{1, sockStream, 0}, retPermission},
		{"netlink", 1, []uint32{16, 3, 0}, retPermission},
		{"send", 2, []uint32{3, 0, 0, 0x4000}, retAllow},
		{"fast open sendto", 2, []uint32{3, 0, 0, msgFastOpen}, retPermission},
		{"fast open sendmsg", 3, []uint32{3, 0, msgFastOpen | 0x4000}, retPermission},
		{"fast open sendmmsg", 4, []uint32{3, 0, 0, msgFastOpen}, retPermission},
		{"signal itself", 7, []uint32{self, 1, 6}, retAllow},
		{"signal another", 7, []uint32{self + 1, 1, 9}, retPermission},
		{"kill itself", 5, []uint32{self, 15}, retAllow},
		{"kill everything", 5, []uint32{0xffffffff, 9}, retPermission},
		{"kill the group", 5, []uint32{0, 9}, retPermission},
		{"tkill", 6, []uint32{self, 9}, retPermission},
		{"own limits", 8, []uint32{0}, retAllow},
		{"own limits by pid", 8, []uint32{self}, retAllow},
		{"another's limits", 8, []uint32{self - 1}, retPermission},
		{"sigqueue", 9, nil, retPermission},
		{"tgsigqueue", 10, nil, retPermission},
		{"pidfd signal", 11, nil, retPermission},
		{"denied", 12, nil, retPermission},
		{"denied last", 13, nil, retPermission},
		{"anything else", 500, nil, retAllow},
		{"x32", 1000, nil, retPermission},
	} {
		if got := run(s.arch, c.nr, c.args...); got != c.want {
			t.Errorf("%s: %#x, want %#x", c.name, got, c.want)
		}
	}

	if got := run(s.arch+1, 500); got != retKillProcess {
		t.Errorf("another architecture: %#x", got)
	}
}
