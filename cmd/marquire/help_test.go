package main

import (
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/harehare/marquire/client"
)

func TestEveryCommandHasHelp(t *testing.T) {
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}

	_, body, _ := strings.Cut(string(src), "func main()")
	body, _, _ = strings.Cut(body, "\n}\n")

	for _, m := range regexp.MustCompile(`(?m)^\tcase (".*"):$`).FindAllStringSubmatch(body, -1) {
		for _, name := range strings.Split(m[1], ", ") {
			name = strings.Trim(name, `"`)
			if _, ok := findCommand(allCommands(), name); !ok && name != "help" {
				t.Errorf("%s runs and has no help", name)
			}
		}
	}

	d, _ := findCommand(allCommands(), "db")
	for name := range dbCommands {
		if _, ok := findCommand(d.subs, name); !ok {
			t.Errorf("db %s runs and has no help", name)
		}
	}

	if len(d.subs) != len(dbCommands) {
		t.Errorf("%d db commands have help, %d run", len(d.subs), len(dbCommands))
	}
}

func TestNothingStartsWithoutACommand(t *testing.T) {
	for in, want := range map[string]string{"": "marquire serve", "--data d": "marquire serve --data d"} {
		_, errOut, err := run(t, func(args []string) error {
			_, _, err := parseCall(args)
			return err
		}, strings.Fields(in)...)
		wantErr(t, err, want)

		if (in == "") != strings.Contains(errOut, "usage: marquire <command>") {
			t.Errorf("%q: %q", in, errOut)
		}
	}

	for in, want := range map[string]string{"serve --data d": "serve", "-h": "help", "--version": "version", "help-user": "help", "db ls": "db"} {
		if cmd, _, err := parseCall(strings.Fields(in)); cmd != want || err != nil {
			t.Errorf("%q: %q %v", in, cmd, err)
		}
	}
}

func TestHelpNeedsNoService(t *testing.T) {
	t.Setenv("MARQUIRE_URL", "")
	t.Setenv("MARQUIRE_TOKEN", "")
	t.Setenv("MARQUIRE_CONFIG", t.TempDir()+"/none")

	for _, c := range allCommands() {
		for _, sub := range append([]command{{}}, c.subs...) {
			args := []string{c.name}
			if sub.name != "" {
				args = append(args, sub.name)
			} else {
				sub = c
			}
			out, errOut, err := run(t, helpCmd, args...)

			if err != nil || errOut != "" || !strings.Contains(out, c.name) || (sub.flags != nil && !strings.Contains(out, "Flags:\n  -")) {
				t.Errorf("help %v: %v %q %q", args, err, out, errOut)
			}
		}
	}
}

func TestAMistypedCommandIsToldBeforeSigningIn(t *testing.T) {
	for in, want := range map[string]string{"dbb": "did you mean marquire db?", "db list": "did you mean marquire db ls?", "db insight x": "did you mean marquire db insights?",
		"token delete 1": "did you mean marquire token rm?", "xyzzy": "marquire help lists them", "backup xyzzy": "marquire help backup lists them"} {
		args := strings.Fields(in)
		handled, err := checkCall(args[0], args[1:])

		if !handled {
			t.Fatalf("%s was let through", in)
		}
		wantErr(t, err, want)
	}

	for _, in := range []string{"db ls", "query docs x -p -h", "serve -h", "upload -- -h"} {
		args := strings.Fields(in)
		if handled, err := checkCall(args[0], args[1:]); handled || err != nil {
			t.Errorf("%s: %v %v", in, handled, err)
		}
	}
}

func TestErrorsSayWhatToDo(t *testing.T) {
	c := client.New("http://127.0.0.1:1", "")
	c.AllowPlaintext = true
	_, err := c.Login(t.Context(), "a@example.com", "x", "", "")

	if got := describe(err); !strings.HasPrefix(got, "cannot reach http://127.0.0.1:1: ") || strings.Contains(got, "redacted") {
		t.Errorf("unreachable: %q", got)
	}

	for want, e := range map[string]error{
		"no database x\n  marquire db ls lists the databases": &client.Error{Status: 404, Title: "Not Found", Detail: "no database x"},
		"busy; try again in 5 s":                              &client.Error{Status: 429, Title: "Too Many", Detail: "busy", RetryAfter: 5},
		"Bad Gateway (HTTP 502)":                              &client.Error{Status: 502, Title: "Bad Gateway"},
		"plain":                                               errors.New("plain"),
	} {
		if got := describe(e); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	wantHint := describe(&client.Error{Status: 401, Type: problemPrefix + "unauthorized", Detail: "missing or invalid token"})

	if !strings.Contains(wantHint, "marquire login") {
		t.Error(wantHint)
	}
}

func TestResultFormats(t *testing.T) {
	const raw = `[{"path":"日本.md","n":1,"x":null},{"path":"a,\"b\u001b[2J","n":20,"extra":{"k":1}}]`
	show := func(format string) string {
		t.Helper()
		out, _, err := run(t, func([]string) error { return printResult(json.RawMessage(raw), format) })

		if err != nil {
			t.Fatal(err)
		}

		return out
	}

	if got, want := show("table"), "path      n   x     extra\n日本.md   1   NULL  NULL\na,\"b [2J  20  NULL  {\"k\":1}\n"; got != want {
		t.Errorf("table:\n%s\nwant\n%s", got, want)
	}

	if got, want := show("csv"), "path,n,x,extra\n日本.md,1,,\n\"a,\"\"b\x1b[2J\",20,,\"{\"\"k\"\":1}\"\n"; got != want {
		t.Errorf("csv: %q", got)
	}

	if !json.Valid([]byte(show(""))) {
		t.Error("what is not a terminal gets JSON")
	}
	_, _, err := run(t, func([]string) error { return printResult(json.RawMessage(`{"results":1}`), "csv") })
	wantErr(t, err, "not rows")

	if got := shorten("日本語です", 5); got != "日本…" {
		t.Errorf("%q", got)
	}
}
