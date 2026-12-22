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
	fmt.Println(cleanLines(string(b)))
}
