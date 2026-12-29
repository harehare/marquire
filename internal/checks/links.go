package checks

import (
	"net/url"
	"path"
	"regexp"
	"strings"
)

var (
	schemeRe   = regexp.MustCompile(`(?i)^[a-z][a-z\d+.-]*:`)
	documentRe = regexp.MustCompile(`(?i)\.(md|markdown|txt)$`)
	entryRe    = regexp.MustCompile(`(?i)(^|/)(index|readme)\.[a-z]+$`)
)

// resolve finds the document a link in the document at from leads to, as the console does
// (lib/document.ts). ok is false for a link that is not to a document of the database: to the web, to
// a place in the same document, or to a file that would not have been uploaded. found is empty for a
// document that is not there.
func resolve(link, from string, known map[string]bool) (found string, ok bool) {
	if schemeRe.MatchString(link) || strings.HasPrefix(link, "//") {
		return "", false
	}
	address, _, _ := strings.Cut(link, "#")
	address, _, _ = strings.Cut(address, "?")

	file, err := url.PathUnescape(address)
	if err != nil {
		file = address
	}

	if file == "" {
		return "", false
	}

	if !strings.HasPrefix(file, "/") {
		file = "/" + path.Dir("/"+from) + "/" + file
	}
	to := strings.TrimPrefix(path.Clean("/"+file), "/")

	for _, p := range []string{to, to + ".md", path.Join(to, "index.md"), path.Join(to, "README.md")} {
		if known[p] {
			return p, true
		}
	}

	return "", documentRe.MatchString(to)
}
