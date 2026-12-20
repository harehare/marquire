// Package insights turns the SQL that databases receive into figures a person can act on: which
// statements are slow, which are many, which fail. A statement is reduced to its shape first, so
// "WHERE path = 'a.md'" and "WHERE path = 'b.md'" count as one, and nothing a caller put in a
// literal is kept.
package insights

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"unicode"
)

// MaxShape is the longest normalized statement kept; a longer one is cut, so a generated query
// of a megabyte does not become a row of that size.
const MaxShape = 2048

// Normalize returns the statement's shape: whitespace collapsed, keywords and names folded to
// lower case, every string, number and blob literal replaced by ?, and a list of placeholders
// (IN (?, ?, ?)) reduced to one (IN (?)). Comments are dropped. It does not parse SQL, so it is
// only as exact as the lexical rules below, which is enough to group statements.
func Normalize(sql string) string {
	var b strings.Builder

	rs := []rune(sql)
	space := false

	emit := func(s string) {
		if space && b.Len() > 0 {
			b.WriteByte(' ')
		}
		space = false
		b.WriteString(s)
	}

	for i := 0; i < len(rs); {
		c := rs[i]

		switch {
		case unicode.IsSpace(c):
			space = true
			i++
		case c == '-' && i+1 < len(rs) && rs[i+1] == '-': // line comment
			for i < len(rs) && rs[i] != '\n' {
				i++
			}

			space = true
		case c == '/' && i+1 < len(rs) && rs[i+1] == '*': // block comment
			i += 2
			for i+1 < len(rs) && !(rs[i] == '*' && rs[i+1] == '/') {
				i++
			}

			i = min(i+2, len(rs))
			space = true
		case c == '\'': // string literal; '' is an escaped quote
			i++

			for i < len(rs) {
				if rs[i] == '\'' {
					if i+1 < len(rs) && rs[i+1] == '\'' {
						i += 2
						continue
					}

					i++

					break
				}
				i++
			}

			emit("?")
		case c == '"' || c == '`' || c == '[': // quoted name: kept, it is the schema, not data
			end := map[rune]rune{'"': '"', '`': '`', '[': ']'}[c]
			j := i + 1

			for j < len(rs) && rs[j] != end {
				j++
			}

			j = min(j+1, len(rs))
			emit(strings.ToLower(string(rs[i:j])))
			i = j
		case unicode.IsDigit(c) || (c == '.' && i+1 < len(rs) && unicode.IsDigit(rs[i+1])):
			// A number, including 1.5, 1e-3 and 0x1F. A digit inside a name never reaches here: names are consumed whole below.
			i++

			for i < len(rs) && (unicode.IsLetter(rs[i]) || unicode.IsDigit(rs[i]) || rs[i] == '.' ||
				((rs[i] == '+' || rs[i] == '-') && (rs[i-1] == 'e' || rs[i-1] == 'E'))) {
				i++
			}

			emit("?")
		case unicode.IsLetter(c) || c == '_':
			j := i

			for j < len(rs) && (unicode.IsLetter(rs[j]) || unicode.IsDigit(rs[j]) || rs[j] == '_' || rs[j] == '$') {
				j++
			}

			word := strings.ToLower(string(rs[i:j]))
			// x'ABCD' is a blob literal.
			if (word == "x" || word == "b") && j < len(rs) && rs[j] == '\'' {
				i = j

				continue // the quote starts a string literal, which becomes ?
			}

			emit(word)

			i = j
		default:
			emit(string(c))

			i++
		}
	}

	return collapse(cut(b.String()))
}

func cut(s string) string {
	if len(s) <= MaxShape {
		return s
	}

	return strings.ToValidUTF8(s[:MaxShape], "") + " ..."
}

// collapse reduces "?, ?, ?" to "?" so a list of any length is one shape, and drops a trailing
// semicolon.
func collapse(s string) string {
	for strings.Contains(s, "?, ?") {
		s = strings.ReplaceAll(s, "?, ?", "?")
	}

	return strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(s), ";"))
}

// ID is a short stable name for a shape.
func ID(shape string) string {
	h := sha256.Sum256([]byte(shape))

	return hex.EncodeToString(h[:8])
}

// RetentionDays is how long the figures are kept.
const RetentionDays = 30
