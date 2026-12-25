package main

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
	"unicode"

	"golang.org/x/term"
	"golang.org/x/text/width"
)

// stdoutIsTerminal says whether a person reads the output, rather than a file or a program.
var stdoutIsTerminal = func() bool { return term.IsTerminal(int(os.Stdout.Fd())) }

// table lines up tab-separated rows written to it, the first being the headings, by the room each
// character takes: two columns for most of Chinese, Japanese and Korean.
type table struct {
	buf bytes.Buffer
	// none is said, to stderr, when there are only headings.
	none string
}

func newTable(none string) *table { return &table{none: none} }

func (t *table) Write(p []byte) (int, error) { return t.buf.Write(p) }

func (t *table) Flush() error {
	var rows [][]string
	for l := range strings.Lines(t.buf.String()) {
		rows = append(rows, strings.Split(strings.TrimSuffix(l, "\n"), "\t"))
	}

	var widths []int

	for _, r := range rows {
		for i, c := range r {
			if i == len(widths) {
				widths = append(widths, 0)
			}
			widths[i] = max(widths[i], textWidth(c))
		}
	}
	var out strings.Builder

	for _, r := range rows {
		var line strings.Builder
		for i, c := range r {
			line.WriteString(c + strings.Repeat(" ", widths[i]-textWidth(c)+2))
		}
		out.WriteString(strings.TrimRight(line.String(), " ") + "\n")
	}

	if _, err := io.WriteString(os.Stdout, out.String()); err != nil || len(rows) != 1 || t.none == "" {
		return err
	}
	_, err := fmt.Fprintln(os.Stderr, t.none)

	return err
}

func runeWidth(r rune) int {
	if unicode.In(r, unicode.Mn, unicode.Me, unicode.Cf) {
		return 0
	}

	switch width.LookupRune(r).Kind() {
	case width.EastAsianWide, width.EastAsianFullwidth:
		return 2
	}

	return 1
}

func textWidth(s string) (n int) {
	for _, r := range s {
		n += runeWidth(r)
	}

	return n
}

// shorten cuts s to at most limit columns.
func shorten(s string, limit int) string {
	if textWidth(s) <= limit {
		return s
	}
	n := 0

	for i, r := range s {
		if n += runeWidth(r); n > limit-1 {
			return s[:i] + "…"
		}
	}

	return s
}

// when writes a time of the service's in the reader's own zone.
func when(s string) string {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return s
	}

	return t.Local().Format("2006-01-02 15:04")
}

// done says what a command did, on stderr so that a script's output stays empty, unless it failed.
func done(err error, format string, args ...any) error {
	if err == nil {
		fprintf(os.Stderr, format+"\n", args...)
	}

	return err
}

// resultRows reads the rows of a query, keeping the order of the columns: false if it is not rows.
func resultRows(raw json.RawMessage) (cols []string, rows [][]json.RawMessage, ok bool) {
	d := json.NewDecoder(bytes.NewReader(raw))
	if t, err := d.Token(); err != nil || t != json.Delim('[') {
		return nil, nil, false
	}
	at := map[string]int{}

	for d.More() {
		if t, err := d.Token(); err != nil || t != json.Delim('{') {
			return nil, nil, false
		}
		row := make([]json.RawMessage, len(cols))

		for d.More() {
			k, err := d.Token()
			name, isText := k.(string)
			var v json.RawMessage

			if err != nil || !isText || d.Decode(&v) != nil {
				return nil, nil, false
			}
			i, known := at[name]

			if !known {
				i = len(cols)
				at[name] = i
				cols, row = append(cols, name), append(row, nil)
			}
			row[i] = v
		}

		if _, err := d.Token(); err != nil {
			return nil, nil, false
		}
		rows = append(rows, row)
	}

	return cols, rows, true
}

// cellText is a value as it reads: text without its quotes, anything else as JSON.
func cellText(v json.RawMessage) string {
	var s string
	if len(v) > 0 && v[0] == '"' && json.Unmarshal(v, &s) == nil {
		return s
	}

	return string(v)
}

const cellWidth = 60

// printResult writes what a query answered: a table for a person, JSON for a program, unless
// format says which.
func printResult(raw json.RawMessage, format string) error {
	if format == "" {
		format = "json"
		if stdoutIsTerminal() && !asJSON {
			format = "table"
		}
	}

	cols, rows, ok := resultRows(raw)

	switch {
	case format == "json" || (!ok && format == "table"):
		printJSON(raw)
		return nil
	case !ok:
		return errors.New("the answer is not rows, so it cannot be written as " + format)
	case format == "csv":
		w := csv.NewWriter(os.Stdout)
		cell := func(s string) string { return s }

		if stdoutIsTerminal() {
			cell = cleanLines
		}
		line := func(get func(int) string) error {
			out := make([]string, len(cols))
			for i := range cols {
				out[i] = cell(get(i))
			}

			return w.Write(out)
		}

		if len(cols) > 0 {
			if err := line(func(i int) string { return cols[i] }); err != nil {
				return err
			}
		}

		for _, r := range rows {
			if err := line(func(i int) string {
				if i >= len(r) || string(r[i]) == "null" {
					return ""
				}

				return cellText(r[i])
			}); err != nil {
				return err
			}
		}
		w.Flush()

		return w.Error()
	}
	w, cut := newTable(""), false
	heads := make([]string, len(cols))

	for i, c := range cols {
		heads[i] = clean(c)
	}
	fmt.Fprintln(w, strings.Join(heads, "\t"))

	for _, r := range rows {
		cells := make([]string, len(cols))
		for i := range cells {
			cells[i] = "NULL"

			if i < len(r) && len(r[i]) > 0 && string(r[i]) != "null" {
				full := clean(cellText(r[i]))
				cells[i] = shorten(full, cellWidth)
				cut = cut || cells[i] != full
			}
		}
		fmt.Fprintln(w, strings.Join(cells, "\t"))
	}

	if len(cols) > 0 {
		if err := w.Flush(); err != nil {
			return err
		}
	}
	note := ""

	if cut {
		note = "; long values are cut, -o json has them whole"
	}
	fmt.Fprintf(os.Stderr, "(%s%s)\n", count(len(rows), "row"), note)

	return nil
}

func count(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}

	return fmt.Sprintf("%d %ss", n, what)
}
