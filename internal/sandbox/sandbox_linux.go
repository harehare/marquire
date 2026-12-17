package sandbox

import (
	"encoding/json"
	"fmt"
	"os"
	"syscall"

	"github.com/landlock-lsm/go-landlock/landlock"
	ll "github.com/landlock-lsm/go-landlock/landlock/syscall"
)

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

	if err := landlock.V4.RestrictPaths(rules...); err != nil {
		return fmt.Errorf("restrict files: %w", err)
	}

	// Only connecting is restricted: mq-db has to listen.
	connect := landlock.MustConfig(landlock.AccessNetSet(ll.AccessNetConnectTCP))
	if err := connect.RestrictNet(); err != nil {
		return fmt.Errorf("restrict the network: %w", err)
	}

	return syscall.Exec(s.Bin, append([]string{s.Bin}, args...), os.Environ())
}
