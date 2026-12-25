package problem

import "regexp"

// hostPaths finds file paths and URLs, which say how the service is laid out.
var hostPaths = regexp.MustCompile(`(^|[\s'"(=\[])(?:[a-z][a-z0-9+.-]*:)?(?:/+[^/\s'":,;()\]]+){2,}/?`)

// Scrub makes the words of a failure fit for an organization to read. Log it whole.
func Scrub(s string) string { return hostPaths.ReplaceAllString(s, "${1}<path>") }
