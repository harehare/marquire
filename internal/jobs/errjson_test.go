package jobs

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestAnOperationErrorKeepsPathsAndURLsOut(t *testing.T) {
	for in, want := range map[string]string{
		"mq-db restore: Storage error: /srv/data/agent/backups/a/b: bad page": "mq-db restore: Storage error: <path>: bad page",
		`upload: put "s3://bucket/prefix/x": denied`:                          `upload: put "<path>": denied`,
		"open /var/lib/marquire/store.mq-db.tmp: no space left":               "open <path>: no space left",
		"agent a1 has not finished the backup yet":                            "agent a1 has not finished the backup yet",
		"read/write/delete is refused for /sql":                               "read/write/delete is refused for /sql",
	} {
		var got struct{ Detail string }
		if err := json.Unmarshal(errJSON("s", 1, errors.New(in)), &got); err != nil || got.Detail != want {
			t.Errorf("%q: got %q, %v", in, got.Detail, err)
		}
	}
}
