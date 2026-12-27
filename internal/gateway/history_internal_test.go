package gateway

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestVersionsAreKeptFromWhenTheyWereReplaced(t *testing.T) {
	now := time.Now()
	v := func(kind string, daysAgo int) version {
		return version{ID: newVersionID(now.AddDate(0, 0, -daysAgo).UnixMicro()), Kind: kind}
	}

	for name, c := range map[string]struct {
		vs   []version
		most int
		want int
	}{
		"the newest stays however old":                    {[]version{v("write", 400)}, 20, 1},
		"one that stood for a year and was just replaced": {[]version{v("write", 1), v("write", 400)}, 20, 2},
		"replaced long ago":                               {[]version{v("write", 40), v("write", 41)}, 20, 1},
		"deleted lately":                                  {[]version{v("delete", 1), v("write", 90)}, 20, 2},
		"deleted long ago":                                {[]version{v("delete", 31), v("write", 32)}, 20, 0},
		"too many":                                        {[]version{v("write", 1), v("write", 2), v("write", 3)}, 2, 2},
	} {
		if keep, past := kept(c.vs, c.most, now); len(keep) != c.want || len(keep)+len(past) != len(c.vs) {
			t.Errorf("%s: kept %d, dropped %d", name, len(keep), len(past))
		}
	}
}

func TestSplitTextKeepsCharactersWhole(t *testing.T) {
	for _, s := range []string{"", "abc", "abcdefgh", strings.Repeat("日本🙂", 9)} {
		parts := splitText(s, 7)
		if strings.Join(parts, "") != s {
			t.Errorf("%q became %q", s, parts)
		}

		for _, p := range parts {
			if len(p) > 7 || !utf8.ValidString(p) {
				t.Errorf("%q has the part %q", s, p)
			}
		}
	}
}
