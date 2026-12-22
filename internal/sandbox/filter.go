package sandbox

import "golang.org/x/net/bpf"

// The system call filter covers what Landlock does not. Every mq-db runs as the same user, so
// without it one that is taken over could signal the others or change their limits, send over UDP,
// talk to the host's Unix sockets, or connect by a way Landlock does not watch.

// syscalls are the numbers, which differ between architectures.
type syscalls struct {
	arch uint32 // AUDIT_ARCH_*
	// maxNumber is the first number that is not this architecture's (x32 on amd64); 0 if none.
	maxNumber uint32

	socket, sendto, sendmsg, sendmmsg     uint32
	kill, tkill, tgkill, prlimit          uint32
	sigqueue, tgsigqueue, pidfdSendSignal uint32
	// denied are refused whatever their arguments.
	denied []uint32
}

// Offsets into struct seccomp_data. Arguments are 64 bits wide; the low half is first on the
// little-endian architectures this is built for.
const (
	offNumber = 0
	offArch   = 4
	offArgs   = 16
)

func offArg(n uint32) uint32 { return offArgs + 8*n }

const (
	retAllow       = 0x7fff0000
	retKillProcess = 0x80000000
	retPermission  = 0x00050000 | 1 // SECCOMP_RET_ERRNO with EPERM

	afInet, afInet6 = 2, 10
	sockStream      = 1
	protoTCP        = 6
	msgFastOpen     = 0x20000000
)

// filter is the program for a process whose pid is pid. It refuses with "operation not permitted":
//   - any socket but a TCP one, including Multipath TCP, which Landlock does not restrict;
//   - sending with TCP Fast Open, which connects without connect;
//   - signalling, or setting the limits of, any process but itself;
//   - the calls in denied.
func filter(s syscalls, pid uint32) []bpf.Instruction {
	load := func(off uint32) bpf.Instruction { return bpf.LoadAbsolute{Off: off, Size: 4} }
	ret := func(v uint32) bpf.Instruction { return bpf.RetConstant{Val: v} }
	// unless skips the next instruction when the loaded value is v.
	unless := func(v uint32) bpf.Instruction { return bpf.JumpIf{Cond: bpf.JumpEqual, Val: v, SkipTrue: 1} }

	p := []bpf.Instruction{
		load(offArch), unless(s.arch), ret(retKillProcess),
		load(offNumber),
	}
	if s.maxNumber != 0 {
		p = append(p, bpf.JumpIf{Cond: bpf.JumpLessThan, Val: s.maxNumber, SkipTrue: 1}, ret(retPermission))
	}

	// on runs body for the call nr. A body always returns, so the number is still loaded after it.
	on := func(nr uint32, body ...bpf.Instruction) {
		p = append(p, bpf.JumpIf{Cond: bpf.JumpEqual, Val: nr, SkipFalse: uint8(len(body))})
		p = append(p, body...)
	}

	on(s.socket,
		load(offArg(0)),
		bpf.JumpIf{Cond: bpf.JumpEqual, Val: afInet, SkipTrue: 2},
		bpf.JumpIf{Cond: bpf.JumpEqual, Val: afInet6, SkipTrue: 1},
		ret(retPermission),
		load(offArg(1)),
		bpf.ALUOpConstant{Op: bpf.ALUOpAnd, Val: 0xf}, // without SOCK_CLOEXEC and SOCK_NONBLOCK
		unless(sockStream), ret(retPermission),
		load(offArg(2)),
		bpf.JumpIf{Cond: bpf.JumpEqual, Val: 0, SkipTrue: 2},
		bpf.JumpIf{Cond: bpf.JumpEqual, Val: protoTCP, SkipTrue: 1},
		ret(retPermission),
		ret(retAllow),
	)

	for _, send := range []struct{ nr, flags uint32 }{{s.sendto, 3}, {s.sendmsg, 2}, {s.sendmmsg, 3}} {
		on(send.nr,
			load(offArg(send.flags)),
			bpf.JumpIf{Cond: bpf.JumpBitsNotSet, Val: msgFastOpen, SkipTrue: 1},
			ret(retPermission),
			ret(retAllow),
		)
	}

	for _, nr := range []uint32{s.kill, s.tgkill} {
		on(nr, load(offArg(0)), unless(pid), ret(retPermission), ret(retAllow))
	}
	// prlimit takes 0 for the caller.
	on(s.prlimit,
		load(offArg(0)),
		bpf.JumpIf{Cond: bpf.JumpEqual, Val: 0, SkipTrue: 2},
		bpf.JumpIf{Cond: bpf.JumpEqual, Val: pid, SkipTrue: 1},
		ret(retPermission),
		ret(retAllow),
	)

	// tkill names a thread only, which cannot be checked; tgkill does the same with its process.
	for _, nr := range append([]uint32{s.tkill, s.sigqueue, s.tgsigqueue, s.pidfdSendSignal}, s.denied...) {
		on(nr, ret(retPermission))
	}

	return append(p, ret(retAllow))
}
