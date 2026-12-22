// Package sandbox confines mq-db with Landlock and seccomp, so that one that is taken over can
// reach only the files of the database it was started for, can open no connection, and can touch
// no other process.
//
// A process cannot be confined from outside, so Command runs this executable again: init below
// sees the marker, restricts itself and replaces itself with the program. The pid and the standard
// streams stay those of the command that was started. Memory and CPU are not limited here.
package sandbox

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"runtime"
)

// marker is the first argument of an execution that only confines itself and runs another program.
const marker = "__marquire_sandbox"

// Paths are what a confined program may reach besides itself and the system's libraries.
// A directory includes everything below it. Every path must exist.
type Paths struct {
	Read  []string `json:"read,omitempty"`  // files
	Write []string `json:"write,omitempty"` // directories, read and write
	// MaxFileBytes is the size no file may be written past; zero is no limit. A write beyond it
	// fails with "file too large".
	MaxFileBytes int64 `json:"max_file_bytes,omitempty"`
}

type spec struct {
	Bin   string `json:"bin"`
	Paths Paths  `json:"paths"`
}

func init() {
	if len(os.Args) < 3 || os.Args[1] != marker {
		return
	}

	// Returns only on failure: the program must never run unconfined.
	err := confineAndExec(os.Args[2], os.Args[3:])
	fmt.Fprintln(os.Stderr, "sandbox:", err)
	os.Exit(126)
}

// Command is exec.CommandContext for a program confined to p.
func Command(ctx context.Context, p Paths, bin string, args ...string) (*exec.Cmd, error) {
	abs, err := exec.LookPath(bin)
	if err != nil {
		return nil, err
	}

	s, err := json.Marshal(spec{Bin: abs, Paths: p})
	if err != nil {
		return nil, err
	}

	// /proc/self/exe is the running binary even after an upgrade has replaced the file.
	return exec.CommandContext(ctx, "/proc/self/exe", append([]string{marker, string(s)}, args...)...), nil
}

// Enabled says whether to confine mq-db. MARQUIRE_SANDBOX=off turns it off. Where the host cannot
// do it, that is an error if required on Linux, and otherwise a warning.
func Enabled(required bool, log *slog.Logger) (bool, error) {
	if os.Getenv("MARQUIRE_SANDBOX") == "off" {
		log.Warn("mq-db is not sandboxed: MARQUIRE_SANDBOX=off")
		return false, nil
	}

	err := supported()
	if err == nil {
		return true, nil
	}

	if required && runtime.GOOS == "linux" {
		return false, fmt.Errorf("cannot sandbox mq-db: %w (MARQUIRE_SANDBOX=off runs it without, which lets a compromised database read the others)", err)
	}

	log.Warn("mq-db is not sandboxed", "reason", err)

	return false, nil
}
