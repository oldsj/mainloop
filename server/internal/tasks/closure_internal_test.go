package tasks

import "testing"

func TestSupersededBy(t *testing.T) {
	for name, tc := range map[string]struct {
		text string
		want int
	}{
		"plain":                {"Superseded by #10.", 10},
		"with PR":              {"closing: replaced by PR #10 after review", 10},
		"qualified same repo":  {"Replaced by O/P1#12", 12},
		"url":                  {"in favor of https://github.com/o/p1/pull/13", 13},
		"another repository":   {"superseded by other/repo#10", 0},
		"url in another repo":  {"superseded by https://github.com/other/repo/pull/10", 0},
		"itself":               {"superseded by #7", 0},
		"first usable is used": {"replaced by other/repo#3, superseded by #11", 11},
		"unrelated mention":    {"See #10 for context", 0},
		"supersedes is not it": {"Supersedes #4", 0},
		"empty":                {"", 0},
	} {
		t.Run(name, func(t *testing.T) {
			if got := supersededBy(tc.text, "o/p1", 7); got != tc.want {
				t.Fatalf("supersededBy(%q) = %d, want %d", tc.text, got, tc.want)
			}
		})
	}
}

func TestMentions(t *testing.T) {
	for text, want := range map[string]bool{
		"Supersedes #7":                      true,
		"replaces #7, which was closed":      true,
		"#7":                                 true,
		"see https://github.com/o/p1/pull/7": true,
		"closes #70":                         false,
		"issue #17":                          false,
		"PR 7":                               false,
		"https://github.com/o/p1/pull/78 and others": false,
	} {
		if got := mentions(text, 7); got != want {
			t.Errorf("mentions(%q, 7) = %v, want %v", text, got, want)
		}
	}
}
