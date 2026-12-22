//go:build linux && (amd64 || arm64)

package sandbox

import (
	"os"
	"runtime"
	"unsafe"

	"golang.org/x/net/bpf"
	"golang.org/x/sys/unix"
)

func hostSyscalls() syscalls {
	s := syscalls{
		arch:   unix.AUDIT_ARCH_AARCH64,
		socket: unix.SYS_SOCKET, sendto: unix.SYS_SENDTO, sendmsg: unix.SYS_SENDMSG, sendmmsg: unix.SYS_SENDMMSG,
		kill: unix.SYS_KILL, tkill: unix.SYS_TKILL, tgkill: unix.SYS_TGKILL, prlimit: unix.SYS_PRLIMIT64,
		sigqueue: unix.SYS_RT_SIGQUEUEINFO, tgsigqueue: unix.SYS_RT_TGSIGQUEUEINFO, pidfdSendSignal: unix.SYS_PIDFD_SEND_SIGNAL,
		// io_uring makes sockets without the socket call. The rest are of no use to a database and
		// are where kernel privilege escalations tend to be found.
		denied: []uint32{
			unix.SYS_IO_URING_SETUP, unix.SYS_PTRACE, unix.SYS_PROCESS_VM_READV, unix.SYS_PROCESS_VM_WRITEV,
			unix.SYS_BPF, unix.SYS_PERF_EVENT_OPEN, unix.SYS_USERFAULTFD, unix.SYS_KEYCTL, unix.SYS_ADD_KEY,
			unix.SYS_REQUEST_KEY, unix.SYS_UNSHARE, unix.SYS_SETNS, unix.SYS_MOUNT, unix.SYS_UMOUNT2,
		},
	}
	if runtime.GOARCH == "amd64" {
		s.arch, s.maxNumber = unix.AUDIT_ARCH_X86_64, 0x40000000
	}

	return s
}

// filterSyscalls installs the filter on the calling thread, which keeps it through exec; exec
// ends the other threads. The caller has locked itself to the thread.
func filterSyscalls() error {
	raw, err := bpf.Assemble(filter(hostSyscalls(), uint32(os.Getpid())))
	if err != nil {
		return err
	}

	prog := make([]unix.SockFilter, len(raw))
	for i, r := range raw {
		prog[i] = unix.SockFilter{Code: r.Op, Jt: r.Jt, Jf: r.Jf, K: r.K}
	}

	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return err
	}

	fprog := unix.SockFprog{Len: uint16(len(prog)), Filter: &prog[0]}

	return unix.Prctl(unix.PR_SET_SECCOMP, unix.SECCOMP_MODE_FILTER, uintptr(unsafe.Pointer(&fprog)), 0, 0)
}
