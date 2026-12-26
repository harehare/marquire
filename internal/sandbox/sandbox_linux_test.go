package sandbox

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// The test binary is also the confined program: with PROBE set it tries each thing and says what worked.
func TestMain(m *testing.M) {
	if os.Getenv("PROBE") == "" {
		os.Exit(m.Run())
	}

	report := func(name string, err error) {
		if err == nil {
			os.Stdout.WriteString(name + " ok\n")
		} else {
			os.Stdout.WriteString(name + " denied\n")
		}
	}
	_, err := os.ReadFile(os.Getenv("OWN") + "/f")
	report("read-own", err)
	report("write-own", os.WriteFile(os.Getenv("OWN")+"/g", nil, 0o600))
	_, err = os.ReadFile(os.Getenv("OTHER") + "/f")
	report("read-other", err)
	report("write-other", os.WriteFile(os.Getenv("OTHER")+"/g", nil, 0o600))
	// mq-db builds a replacement in a directory of its own and moves it into place.
	stage := os.Getenv("OWN") + "/stage"
	_ = os.Mkdir(stage, 0o700)
	_ = os.WriteFile(stage+"/new", nil, 0o600)
	report("move-to-other", os.Rename(stage+"/new", os.Getenv("OTHER")+"/new"))
	report("move-within-own", os.Rename(stage+"/new", os.Getenv("OWN")+"/g"))
	_, err = os.ReadFile(os.Getenv("KEY"))
	report("read-granted-file", err)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	report("listen", err)
	if l != nil {
		l.Close()
	}
	c, err := net.Dial("tcp", os.Getenv("ADDR"))
	report("connect", err)
	if c != nil {
		c.Close()
	}

	// What Landlock does not cover, and the system call filter does.
	u, err := net.ListenPacket("udp", "127.0.0.1:0")
	report("udp", err)
	if u != nil {
		u.Close()
	}
	x, err := net.Listen("unix", os.Getenv("OWN")+"/s")
	report("unix-socket", err)
	if x != nil {
		x.Close()
	}
	// Signal 0 only asks whether it may.
	report("signal-self", syscall.Kill(os.Getpid(), 0))
	report("signal-parent", syscall.Kill(os.Getppid(), 0))

	var nofile syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &nofile); err == nil {
		os.Stdout.WriteString("nofile " + strconv.FormatUint(nofile.Cur, 10) + " " + strconv.FormatUint(nofile.Max, 10) + "\n")
	}
	// The limit is an error from the write, not a signal that ends the program.
	report("write-within-size", os.WriteFile(os.Getenv("OWN")+"/small", make([]byte, fileLimit), 0o600))
	report("write-past-size", os.WriteFile(os.Getenv("OWN")+"/big", make([]byte, fileLimit+1), 0o600))
}

const fileLimit = 4096

func TestConfinement(t *testing.T) {
	if err := supported(); err != nil {
		t.Skip(err)
	}

	own, other := t.TempDir(), t.TempDir()
	key := filepath.Join(t.TempDir(), "key")
	for _, f := range []string{own + "/f", other + "/f", key} {
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	cmd, err := Command(context.Background(), Paths{Read: []string{key}, Write: []string{own}, MaxFileBytes: fileLimit}, self)
	if err != nil {
		t.Fatal(err)
	}
	cmd.Env = []string{"PROBE=1", "OWN=" + own, "OTHER=" + other, "KEY=" + key, "ADDR=" + l.Addr().String()}

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}

	want := "read-own ok\nwrite-own ok\nread-other denied\nwrite-other denied\nmove-to-other denied\nmove-within-own ok\nread-granted-file ok\nlisten ok\nconnect denied\nudp denied\nunix-socket denied\nsignal-self ok\nsignal-parent denied\n"
	// The limit is the smaller of ours and the host's, and cannot be raised again.
	var host syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &host); err != nil {
		t.Fatal(err)
	}

	n := strconv.FormatUint(min(uint64(maxOpenFiles), host.Max), 10)
	want += "nofile " + n + " " + n + "\nwrite-within-size ok\nwrite-past-size denied\n"

	if got := strings.TrimPrefix(string(out), "PASS\n"); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

// A path that cannot be granted stops the program from running at all.
func TestMissingPathDoesNotRunUnconfined(t *testing.T) {
	if err := supported(); err != nil {
		t.Skip(err)
	}

	cmd, err := Command(context.Background(), Paths{Write: []string{filepath.Join(t.TempDir(), "absent")}}, "/bin/echo", "ran")
	if err != nil {
		t.Fatal(err)
	}

	out, err := cmd.CombinedOutput()
	if err == nil || strings.HasPrefix(string(out), "ran") {
		t.Fatalf("ran: %v: %s", err, out)
	}
}
