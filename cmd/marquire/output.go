package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"reflect"
	"strings"
	"unicode"
)

// What the service answers includes text that other people chose: document paths and content,
// names, error details. Printed as it is, its control characters could rewrite what the terminal
// shows, so everything printed from it goes through here.

// clean makes s safe to print within one line.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case unicode.Is(unicode.Bidi_Control, r):
			return -1
		case unicode.IsControl(r):
			return ' '
		}

		return r
	}, s)
}

// cleanLines is clean for text that is meant to have several lines.
func cleanLines(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = clean(l)
	}

	return strings.Join(lines, "\n")
}

func cleanArgs(args []any) []any {
	for i, a := range args {
		switch v := a.(type) {
		case error:
			args[i] = clean(v.Error())
		case fmt.Stringer:
			args[i] = clean(v.String())
		default:
			if r := reflect.ValueOf(a); r.Kind() == reflect.String {
				args[i] = clean(r.String())
			}
		}
	}

	return args
}

// printf, fprintf and say are fmt's Printf, Fprintf and Println with the strings cleaned.
func printf(format string, args ...any) { fmt.Printf(format, cleanArgs(args)...) }

func fprintf(w io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(w, format, cleanArgs(args)...)
}

func say(args ...any) { fmt.Println(cleanArgs(args)...) }

func printJSON(raw json.RawMessage) {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		fmt.Fprintln(os.Stdout, cleanLines(string(raw)))
		return
	}
	b, _ := json.MarshalIndent(v, "", "  ")
	fmt.Println(escapeControls(string(b)))
}

// asJSON is set by --json: what a command would list in a table is printed as JSON instead.
var asJSON bool

// jsonCommands are the commands --json means something to.
var jsonCommands = map[string]bool{"db": true, "docs": true, "history": true, "search": true, "token": true, "session": true, "backup": true, "op": true, "query": true, "usage": true, "ci": true,
	"member": true, "invite": true, "webhook": true, "activity": true, "ip-allowlist": true, "org": true, "maintenance": true, "whoami": true}

// takeJSONFlag removes --json from a command's arguments, wherever it is before a "--".
func takeJSONFlag(cmd string, args []string) []string {
	if !jsonCommands[cmd] {
		return args
	}

	for i, a := range args {
		if a == "--" {
			break
		}

		if a == "--json" {
			asJSON = true
			return append(args[:i:i], args[i+1:]...)
		}
	}

	return args
}

// writeJSON prints v. An empty list is [], not null.
func writeJSON(v any) error {
	if r := reflect.ValueOf(v); r.Kind() == reflect.Slice && r.IsNil() {
		v = []any{}
	}

	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	fmt.Println(escapeControls(string(b)))

	return nil
}

// escapeControls writes the control characters a JSON encoder leaves as they are as \u escapes,
// which means the same to a program and nothing to a terminal. The newlines of the layout stay.
func escapeControls(s string) string {
	var b strings.Builder

	for _, r := range s {
		if r != '\n' && (unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r)) {
			fmt.Fprintf(&b, `\u%04x`, r)
			continue
		}
		b.WriteRune(r)
	}

	return b.String()
}
