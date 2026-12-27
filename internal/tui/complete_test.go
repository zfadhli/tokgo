package tui

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"

	"tokgo/internal/app"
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

// typeText sends every rune through the key handler, like a terminal would.
func typeText(m *Model, s string) {
	for _, r := range s {
		m.Update(key(string(r)))
	}
}

// compValues is the dropdown's value pool, for readable assertions.
func compValues(c *completion) []string {
	out := make([]string, 0, len(c.items))
	for _, it := range c.items {
		out = append(out, it.value)
	}
	return out
}

// TestCompOpensCommands proves / lists the commands in table order, typing
// fuzzy-filters them live, the selection lands on the obvious name and no
// match closes.
func TestCompOpensCommands(t *testing.T) {
	m := newModel()
	m.Update(key("/"))
	if m.comp == nil || m.comp.kind != compCommands {
		t.Fatalf("comp = %+v, want the command dropdown", m.comp)
	}
	want := make([]string, 0, len(commands))
	for _, c := range commands {
		want = append(want, c.name)
	}
	if got := compValues(m.comp); !slices.Equal(got, want) {
		t.Fatalf("items = %q, want table order", got)
	}
	if m.comp.sel != 0 {
		t.Fatalf("sel = %d, want 0", m.comp.sel)
	}

	typeText(m, "s")
	if got := compValues(m.comp); !slices.Equal(got, []string{"start", "stop", "restart", "autostart", "cookies"}) {
		t.Fatalf("/s items = %q", got)
	}
	if it := m.comp.items[m.comp.sel]; it.value != "start" {
		t.Fatalf("/s selects %q, want start", it.value)
	}

	typeText(m, "t")
	if it := m.comp.items[m.comp.sel]; it.value != "start" {
		t.Fatalf("/st selects %q, want start", it.value)
	}

	typeText(m, "zz")
	if m.comp != nil {
		t.Fatalf("no match must close, got %+v", m.comp)
	}
}

// TestCompStartArgs proves enter after a typed /start and a typed space both
// open the argument dropdown, listing all and the idle saved names in order.
func TestCompStartArgs(t *testing.T) {
	m := newModel()
	m.list = savedList("alice", "bob")
	m.syncRows()
	typeText(m, "/start")
	if m.comp == nil || m.comp.kind != compCommands {
		t.Fatalf("typed /start must hold the command dropdown, got %+v", m.comp)
	}
	m.Update(key("enter"))
	if m.comp == nil || m.comp.kind != compArgs || m.comp.cmd != "start" {
		t.Fatalf("enter after /start = %+v, want the argument dropdown", m.comp)
	}
	if got := compValues(m.comp); !slices.Equal(got, []string{"all", "alice", "bob"}) {
		t.Fatalf("items = %q, want all plus the idle names", got)
	}
	if m.input.Value() != "/start " {
		t.Fatalf("input = %q, want the filled command", m.input.Value())
	}

	m2 := newModel()
	m2.list = savedList("alice")
	m2.syncRows()
	typeText(m2, "/start ")
	if m2.comp == nil || m2.comp.kind != compArgs {
		t.Fatalf("typed /start  must open the argument dropdown, got %+v", m2.comp)
	}
}

// TestCompArgsSkipBusyNames proves a live run keeps its busy names out of the
// /start dropdown, while all and the idle names stay.
func TestCompArgsSkipBusyNames(t *testing.T) {
	m := newModel()
	m.list = savedList("alice", "bob", "carol")
	m.syncRows()
	m.ctrl = &fakeCtrl{}
	m.applyStatus(app.Status{User: "bob", Phase: app.PhaseRecording})
	typeText(m, "/start ")
	if m.comp == nil || m.comp.kind != compArgs {
		t.Fatalf("comp = %+v, want the argument dropdown", m.comp)
	}
	if got := compValues(m.comp); !slices.Equal(got, []string{"all", "alice", "carol"}) {
		t.Fatalf("items = %q, want all plus the idle names", got)
	}
}

// TestCompArgSelection covers the filtered pool, the wrapped single steps, the
// clamped pages and the two ways an argument fills the line without ever
// submitting on that key.
func TestCompArgSelection(t *testing.T) {
	m := newModel()
	m.list = savedList("alice", "bob", "carol")
	m.syncRows()
	f := &fakeCtrl{}
	m.ctrl = f
	typeText(m, "/start ") // all, alice, bob, carol

	moves := []struct {
		key string
		sel int
	}{
		{"down", 1}, {"down", 2}, {"up", 1},
		{"up", 0}, {"up", 3}, // wraps back past the first row
		{"down", 0},                  // wraps forward past the last row
		{"pgdown", 3}, {"pgdown", 3}, // a page clamps at the end
		{"pgup", 0}, {"pgup", 0}, // and at the start
	}
	for _, mv := range moves {
		m.Update(key(mv.key))
		if m.comp.sel != mv.sel {
			t.Fatalf("%s: sel = %d, want %d", mv.key, m.comp.sel, mv.sel)
		}
	}

	typeText(m, "bo") // filters to bob
	if got := compValues(m.comp); !slices.Equal(got, []string{"bob"}) {
		t.Fatalf("filtered = %q, want [bob]", got)
	}
	_, cmd := m.Update(key("enter"))
	if cmd != nil || m.comp != nil {
		t.Fatalf("the filling enter must not submit: cmd %v comp %+v", cmd, m.comp)
	}
	if m.input.Value() != "/start bob" {
		t.Fatalf("input = %q, want /start bob", m.input.Value())
	}
	if len(f.added) != 0 {
		t.Fatalf("nothing must reach the runner yet, got %q", f.added)
	}

	m.Update(key("enter"))
	if m.input.Value() != "" {
		t.Fatalf("the second enter must submit, input = %q", m.input.Value())
	}
	if !slices.Equal(f.added, []string{"bob"}) {
		t.Fatalf("runner got %q, want [bob]", f.added)
	}

	m2 := newModel()
	m2.list = savedList("alice")
	m2.syncRows()
	f2 := &fakeCtrl{}
	m2.ctrl = f2
	typeText(m2, "/start ali")
	_, cmd = m2.Update(key("tab"))
	if cmd != nil || m2.comp != nil {
		t.Fatalf("the filling tab must not submit: cmd %v comp %+v", cmd, m2.comp)
	}
	if m2.input.Value() != "/start alice" || len(f2.added) != 0 {
		t.Fatalf("input = %q, added %q", m2.input.Value(), f2.added)
	}
}

// TestCompCommandAccept covers the command side: tab fills and moves on to the
// arguments where there are any, tab on a bare command only fills, enter runs
// it.
func TestCompCommandAccept(t *testing.T) {
	m := newModel()
	m.list = savedList("alice")
	m.syncRows()
	typeText(m, "/st")
	if it := m.comp.items[m.comp.sel]; it.value != "start" {
		t.Fatalf("sel = %q, want start", it.value)
	}
	_, cmd := m.Update(key("tab"))
	if cmd != nil || m.input.Value() != "/start " {
		t.Fatalf("tab filled %q cmd %v", m.input.Value(), cmd)
	}
	if m.comp == nil || m.comp.kind != compArgs {
		t.Fatalf("tab on a supported command must open the arguments, got %+v", m.comp)
	}

	m2 := newModel()
	typeText(m2, "/pick")
	_, cmd = m2.Update(key("tab"))
	if cmd != nil || m2.input.Value() != "/pick " || m2.comp != nil {
		t.Fatalf("tab on a bare command = %q comp %+v cmd %v", m2.input.Value(), m2.comp, cmd)
	}

	m3 := newModel()
	typeText(m3, "/hel")
	m3.Update(key("enter"))
	if m3.comp != nil {
		t.Fatalf("enter must close the dropdown, got %+v", m3.comp)
	}
	if len(m3.logs) != len(commands) {
		t.Fatalf("enter must run /help, got %d lines", len(m3.logs))
	}
	if m3.input.Value() != "" {
		t.Fatalf("input = %q, want cleared", m3.input.Value())
	}

	m4 := newModel()
	typeText(m4, "/pic")
	m4.Update(key("enter"))
	if m4.pick == nil {
		t.Fatal("enter must run /pick")
	}
}

// TestCompEscKeepsEverything pins the rule: esc and ctrl+c close only the
// dropdown. The typed line stays and a run in flight is untouched.
func TestCompEscKeepsEverything(t *testing.T) {
	for _, k := range []string{"esc", "ctrl+c"} {
		m := newModel()
		ctx, cancel := context.WithCancel(context.Background())
		m.ctrl = &fakeCtrl{}
		m.cancel = cancel
		m.ctx = ctx
		typeText(m, "/st")
		m.Update(key(k))
		if m.comp != nil {
			t.Fatalf("%s must close the dropdown", k)
		}
		if m.input.Value() != "/st" {
			t.Fatalf("%s kept %q", k, m.input.Value())
		}
		if ctx.Err() != nil || m.finishing {
			t.Fatalf("%s must not stop the run", k)
		}
		cancel()
	}
}

// TestCompBackspaceAndCursor proves typing and deleting keep the dropdown in
// step, and a cursor away from the end closes it.
func TestCompBackspaceAndCursor(t *testing.T) {
	m := newModel()
	m.list = savedList("alice")
	m.syncRows()
	typeText(m, "/start ")
	m.Update(key("backspace")) // back to /start
	if m.comp == nil || m.comp.kind != compCommands {
		t.Fatalf("backspace = %+v, want the command dropdown", m.comp)
	}
	typeText(m, " ") // /start  again
	if m.comp == nil || m.comp.kind != compArgs {
		t.Fatalf("typing the space must reopen the arguments, got %+v", m.comp)
	}
	m.Update(key("left"))
	if m.comp != nil {
		t.Fatal("a cursor away from the end must close the dropdown")
	}
	m.Update(key("right"))
	if m.comp == nil || m.comp.kind != compArgs {
		t.Fatalf("back at the end must reopen, got %+v", m.comp)
	}
	typeText(m, "q")
	if m.comp != nil {
		t.Fatalf("a query with no match must close, got %+v", m.comp)
	}

	m2 := newModel()
	m2.list = savedList("alice")
	m2.syncRows()
	typeText(m2, "/start ,")
	if m2.comp != nil {
		t.Fatalf("a comma query must close, got %+v", m2.comp)
	}
}

// TestCompRender pins the dropdown rows: the window around the selection, the
// overflow row, the full-width selection and the width of every line at three
// frame sizes, with the frame height always h.
func TestCompRender(t *testing.T) {
	users := make([]string, 30)
	for i := range users {
		users[i] = fmt.Sprintf("user%02d", i)
	}
	for _, size := range []struct{ w, h int }{{100, 28}, {80, 24}, {40, 12}} {
		m := newModel()
		m.width, m.height = size.w, size.h
		m.list = savedList(users...)
		m.syncRows()
		typeText(m, "/start ") // all plus 30 users
		rows := m.compView(size.w)
		if len(rows) != compRows+1 {
			t.Fatalf("rows = %d, want %d", len(rows), compRows+1)
		}
		if !strings.Contains(rows[len(rows)-1], "(1/31)") {
			t.Fatalf("overflow row = %q", rows[len(rows)-1])
		}
		for i, row := range rows {
			if got := lipgloss.Width(row); got > size.w {
				t.Fatalf("row %d is %d wide at %d", i, got, size.w)
			}
		}

		m.moveComp(10)
		rows = m.compView(size.w)
		if !strings.Contains(rows[len(rows)-1], "(11/31)") {
			t.Fatalf("overflow row = %q", rows[len(rows)-1])
		}
		if !strings.Contains(rows[0], "@user07") {
			t.Fatalf("window must follow the selection, first row %q", rows[0])
		}
		if got := lipgloss.Width(rows[2]); got != size.w {
			t.Fatalf("selected row is %d wide, want the full %d", got, size.w)
		}

		v := m.View()
		lines := strings.Split(v, "\n")
		if len(lines) != size.h {
			t.Fatalf("view = %d lines, want %d", len(lines), size.h)
		}
		for i, line := range lines {
			if got := lipgloss.Width(line); got > size.w {
				t.Fatalf("line %d is %d wide at %dx%d", i+1, got, size.w, size.h)
			}
		}
	}

	cmds := newModel()
	typeText(cmds, "/")
	rows := cmds.compView(80)
	if len(rows) != compRows+1 || !strings.Contains(rows[len(rows)-1], "(1/19)") {
		t.Fatalf("command rows = %q", rows)
	}

	small := newModel()
	small.list = savedList("alice", "bob")
	small.syncRows()
	typeText(small, "/start ")
	if rows := small.compView(80); len(rows) != 3 {
		t.Fatalf("rows = %d, want 3 without an overflow row", len(rows))
	}
}

// TestCompCompactFrameCommands pins the 40x12 regression: an open command
// dropdown keeps one table row and a valid range instead of collapsing to 1-0.
func TestCompCompactFrameCommands(t *testing.T) {
	users := make([]string, 30)
	for i := range users {
		users[i] = fmt.Sprintf("user%02d", i)
	}
	m := newModel()
	m.width, m.height = 40, 12
	m.list = savedList(users...)
	m.syncRows()
	typeText(m, "/")
	v := m.View()
	lines := strings.Split(v, "\n")
	if len(lines) != 12 {
		t.Fatalf("view = %d lines, want 12", len(lines))
	}
	for i, line := range lines {
		if got := lipgloss.Width(line); got > 40 {
			t.Fatalf("line %d is %d wide at 40x12", i+1, got)
		}
	}
	if strings.Contains(v, "1-0") {
		t.Fatal("compact frame must not show a zero-row range")
	}
	if !strings.Contains(v, "1-1 of 30") {
		t.Fatalf("view must show the one-row range, got:\n%s", v)
	}
	titleAt := -1
	for i, line := range lines {
		if strings.Contains(line, "1-1 of 30") {
			titleAt = i
			break
		}
	}
	if titleAt < 0 || titleAt+2 >= len(lines) {
		t.Fatalf("missing title row:\n%s", v)
	}
	if row := lines[titleAt+1]; !strings.Contains(row, "user00") || !strings.Contains(row, "idle") {
		t.Fatalf("table row = %q, want one user idle row", row)
	}
	if !strings.Contains(lines[titleAt+2], "activity") {
		t.Fatalf("table must have exactly one body row, next = %q", lines[titleAt+2])
	}
	if !strings.Contains(v, "→ /add") {
		t.Fatalf("selected /add row must stay visible:\n%s", v)
	}
	if !strings.Contains(v, "(1/19)") {
		t.Fatalf("overflow row must stay accurate:\n%s", v)
	}
	if got := rangeLabels(0, 1, 30); len(got) == 0 || got[0] != "1-1 of 30 ▾" {
		t.Fatalf("rangeLabels = %q, want the full overflow label first", got)
	}
}

// TestCompCompactFrameArgs pins the same compact frame for an argument pool:
// one table row stays visible, all stays selected and the overflow count is
// accurate.
func TestCompCompactFrameArgs(t *testing.T) {
	users := make([]string, 30)
	for i := range users {
		users[i] = fmt.Sprintf("user%02d", i)
	}
	m := newModel()
	m.width, m.height = 40, 12
	m.list = savedList(users...)
	m.syncRows()
	typeText(m, "/start ")
	v := m.View()
	lines := strings.Split(v, "\n")
	if len(lines) != 12 {
		t.Fatalf("view = %d lines, want 12", len(lines))
	}
	for i, line := range lines {
		if got := lipgloss.Width(line); got > 40 {
			t.Fatalf("line %d is %d wide at 40x12", i+1, got)
		}
	}
	if strings.Contains(v, "1-0") {
		t.Fatal("compact frame must not show a zero-row range")
	}
	if !strings.Contains(v, "1-1 of 30") {
		t.Fatalf("view must show the one-row range, got:\n%s", v)
	}
	titleAt := -1
	for i, line := range lines {
		if strings.Contains(line, "1-1 of 30") {
			titleAt = i
			break
		}
	}
	if titleAt < 0 || titleAt+2 >= len(lines) {
		t.Fatalf("missing title row:\n%s", v)
	}
	if row := lines[titleAt+1]; !strings.Contains(row, "user00") || !strings.Contains(row, "idle") {
		t.Fatalf("table row = %q, want one user idle row", row)
	}
	if !strings.Contains(lines[titleAt+2], "activity") {
		t.Fatalf("table must have exactly one body row, next = %q", lines[titleAt+2])
	}
	if !strings.Contains(v, "→ all") {
		t.Fatalf("selected all row must stay visible:\n%s", v)
	}
	if !strings.Contains(v, "(1/31)") {
		t.Fatalf("overflow row must stay accurate:\n%s", v)
	}
}

// TestCompHint pins the key reminder of each dropdown context.
func TestCompHint(t *testing.T) {
	m := newModel()
	typeText(m, "/st")
	if got := m.hintLine(); !strings.Contains(got, "up/down select · tab fill · enter run · esc close") {
		t.Fatalf("command hint = %q", got)
	}
	m2 := newModel()
	m2.list = savedList("alice")
	m2.syncRows()
	typeText(m2, "/start ")
	if got := m2.hintLine(); !strings.Contains(got, "up/down select · tab/enter fill · esc close") {
		t.Fatalf("argument hint = %q", got)
	}
}

// TestCompClosedKeysKeepTheirMeaning proves history recall and the table scroll
// still own their keys while no dropdown is open.
func TestCompClosedKeysKeepTheirMeaning(t *testing.T) {
	m := newModel()
	m.width, m.height = 40, 12
	m.list = savedList("a", "b", "c", "d", "e", "f", "g", "h", "i", "j")
	m.syncRows()
	if m.comp != nil {
		t.Fatal("the dropdown must start closed")
	}
	submit(m, "alpha")
	m.Update(key("alt+up"))
	if m.input.Value() != "alpha" {
		t.Fatalf("alt+up = %q, want the history line", m.input.Value())
	}
	m.Update(key("alt+down"))
	if m.input.Value() != "" {
		t.Fatalf("down = %q, want empty", m.input.Value())
	}
	m.Update(key("pgdown"))
	if m.top == 0 {
		t.Fatal("pgdown must page the table")
	}
	m.Update(key("pgup"))
	if m.top != 0 {
		t.Fatalf("pgup = %d, want back to the top", m.top)
	}
}
