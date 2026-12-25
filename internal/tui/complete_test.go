package tui

import (
	"slices"
	"testing"
)

// filterNames is the completion pool of the command table, for readable
// ranking assertions.
func filterNames(query string) []string {
	names := make([]string, 0, len(commands))
	for _, c := range commands {
		names = append(names, c.name)
	}
	return fuzzyFilter(names, query, func(s string) string { return s })
}

// TestFuzzyCommandRankings pins the measured ranking on the tokgo commands:
// the obvious name first, its neighbours behind it, in table order on a tie.
func TestFuzzyCommandRankings(t *testing.T) {
	cases := []struct {
		query string
		want  []string
		full  bool // assert the whole filtered list, not just the leading rank
	}{
		{query: "s", want: []string{"start", "stop", "restart", "autostart", "cookies"}, full: true},
		{query: "st", want: []string{"start", "stop", "restart", "autostart"}, full: true},
		{query: "re", want: []string{"restart", "remove"}, full: true},
		{query: "p", want: []string{"pick", "proxy", "drop", "output", "stop"}},
	}
	for _, tc := range cases {
		t.Run(tc.query, func(t *testing.T) {
			got := filterNames(tc.query)
			if len(got) < len(tc.want) {
				t.Fatalf("fuzzyFilter(%q) = %q, want at least %q", tc.query, got, tc.want)
			}
			if !slices.Equal(got[:len(tc.want)], tc.want) {
				t.Fatalf("fuzzyFilter(%q) = %q, want leading %q", tc.query, got, tc.want)
			}
			if tc.full && len(got) != len(tc.want) {
				t.Fatalf("fuzzyFilter(%q) = %q, want exactly %q", tc.query, got, tc.want)
			}
		})
	}
}

// TestFuzzyFilterUsers covers multi-token queries over usernames and the blank
// query that keeps source order.
func TestFuzzyFilterUsers(t *testing.T) {
	users := []string{"alice", "allan", "bob", "carla"}
	get := func(s string) string { return s }
	if got := fuzzyFilter(users, "al", get); !slices.Equal(got, []string{"alice", "allan", "carla"}) {
		t.Fatalf("al = %q", got)
	}
	if got := fuzzyFilter(users, "al an", get); !slices.Equal(got, []string{"allan"}) {
		t.Fatalf("al an = %q, want allan", got)
	}
	if got := fuzzyFilter(users, "a/l", get); !slices.Equal(got, []string{"alice", "allan", "carla"}) {
		t.Fatalf("a/l = %q", got)
	}
	for _, blank := range []string{"", " ", "\t"} {
		if got := fuzzyFilter(users, blank, get); !slices.Equal(got, users) {
			t.Fatalf("blank %q = %q, want source order", blank, got)
		}
	}
}

// TestFuzzyMatch pins the matcher itself: case folding, the exact-name bonus
// and the swapped letter+digit query.
func TestFuzzyMatch(t *testing.T) {
	if ok, _ := fuzzyMatch("ALICE", "alice"); !ok {
		t.Fatal("the match must fold case")
	}
	if ok, _ := fuzzyMatch("4abc", "abc4"); !ok {
		t.Fatal("a letter+digit query must match the swapped order")
	}
	okExact, scoreExact := fuzzyMatch("start", "start")
	okSub, scoreSub := fuzzyMatch("star", "start")
	if !okExact || !okSub {
		t.Fatal("both queries match start")
	}
	if scoreExact >= scoreSub {
		t.Fatalf("exact %v must outrank the prefix %v", scoreExact, scoreSub)
	}
	if ok, _ := fuzzyMatch("xyz", "start"); ok {
		t.Fatal("missing runes must not match")
	}
}
