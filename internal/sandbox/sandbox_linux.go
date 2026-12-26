package sandbox

import (
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"runtime"
	"syscall"

	"github.com/landlock-lsm/go-landlock/landlock"
	ll "github.com/landlock-lsm/go-landlock/landlock/syscall"
	"golang.org/x/sys/unix"
)

// maxOpenFiles is how many file descriptors a confined program may hold. mq-db keeps a store, a
// log and a socket per request, and the gateway lets 64 requests through at once, so this leaves
// a wide margin while stopping one that leaks descriptors from using up the host's.
const maxOpenFiles = 4096

// limitOpenFiles lowers the limit for this process, which the program keeps after exec and cannot
// raise. A host that already allows fewer is left alone.
func limitOpenFiles(n uint64) error {
	var cur unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_NOFILE, &cur); err != nil {
		return err
	}

	n = min(n, cur.Max)

	return unix.Setrlimit(unix.RLIMIT_NOFILE, &unix.Rlimit{Cur: n, Max: n})
}

// limitFileSize lowers the size any file of this process may reach, which the program keeps after
// exec and cannot raise. SIGXFSZ is ignored, which exec keeps too, so that a write past the limit
// is an error the program reports instead of the end of it.
func limitFileSize(n uint64) error {
	var cur unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_FSIZE, &cur); err != nil {
		return err
	}
	signal.Ignore(syscall.SIGXFSZ)

	n = min(n, cur.Max)

	return unix.Setrlimit(unix.RLIMIT_FSIZE, &unix.Rlimit{Cur: n, Max: n})
}

// minABI is the first that can refuse TCP connections (Linux 6.7).
const minABI = 4

func supported() error {
	v, err := ll.LandlockGetABIVersion()
	if err != nil {
		return fmt.Errorf("this kernel has no Landlock: %w", err)
	}

	if v < minABI {
		return fmt.Errorf("this kernel has Landlock ABI %d, and %d (Linux 6.7) is needed", v, minABI)
	}

	return nil
}

func confineAndExec(encoded string, args []string) error {
	var s spec
	if err := json.Unmarshal([]byte(encoded), &s); err != nil {
		return err
	}

	rules := []landlock.Rule{
		landlock.ROFiles(s.Bin),
		// What a dynamically linked program and name resolution read.
		landlock.RODirs("/lib", "/lib64", "/usr/lib", "/usr/lib64").IgnoreIfMissing(),
		landlock.ROFiles("/etc/ld.so.cache", "/etc/hosts", "/etc/resolv.conf", "/etc/nsswitch.conf", "/dev/urandom").IgnoreIfMissing(),
		landlock.RWFiles("/dev/null"),
	}
	if len(s.Paths.Read) > 0 {
		rules = append(rules, landlock.ROFiles(s.Paths.Read...))
	}

	if len(s.Paths.Write) > 0 {
		rules = append(rules, landlock.RWDirs(s.Paths.Write...).WithRefer())
	}

	// Files and the network in one ruleset. Each ruleset refuses moves between directories unless it
	// grants them itself, so a second one for the network alone would undo WithRefer above.
	config := landlock.V4
	config.HandledAccessNet = ll.AccessNetConnectTCP // only connecting: mq-db has to listen
	if err := config.Restrict(rules...); err != nil {
		return fmt.Errorf("restrict files and the network: %w", err)
	}

	if err := limitOpenFiles(maxOpenFiles); err != nil {
		return fmt.Errorf("limit open files: %w", err)
	}

	if n := s.Paths.MaxFileBytes; n > 0 {
		if err := limitFileSize(uint64(n)); err != nil {
			return fmt.Errorf("limit file size: %w", err)
		}
	}

	// Last: the filter would refuse what comes before it.
	runtime.LockOSThread()
	if err := filterSyscalls(); err != nil {
		return fmt.Errorf("filter system calls: %w", err)
	}

	return syscall.Exec(s.Bin, append([]string{s.Bin}, args...), os.Environ())
}
