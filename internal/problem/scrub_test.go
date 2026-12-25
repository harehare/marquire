package problem

import "testing"

func TestScrubKeepsPathsAndURLsOut(t *testing.T) {
	for in, want := range map[string]string{
		"mq-db restore: Storage error: /srv/data/agent/backups/a/b: bad page": "mq-db restore: Storage error: <path>: bad page",
		`upload: put "s3://bucket/prefix/x": denied`:                          `upload: put "<path>": denied`,
		"open /var/lib/marquire/store.mq-db.tmp: no space left":               "open <path>: no space left",
		"agent a1 has not finished the backup yet":                            "agent a1 has not finished the backup yet",
		"read/write/delete is refused for /sql":                               "read/write/delete is refused for /sql",
	} {
		if got := Scrub(in); got != want {
			t.Errorf("%q: got %q", in, got)
		}
	}
}
