package tui

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/charmbracelet/lipgloss"

	tea "github.com/charmbracelet/bubbletea"
)

// This file ports pi's dist/fuzzy.js: a subsequence matcher whose score rewards
// word boundaries and consecutive runs, so short queries land on the obvious
// name first. Lower score ranks better; ties keep input order.

var (
	// fuzzyAnchorRe picks the leading word or digit run used to re-align the
	// greedy match at later occurrences.
	fuzzyAnchorRe = regexp.MustCompile(`^(?:[a-z]{2,}|[0-9]{2,})`)
	// fuzzyLetterDigitRe matches a query that is a word plus digits or the
	// reverse, so "file20" also tries "20file".
	fuzzyLetterDigitRe = []*regexp.Regexp{
		regexp.MustCompile(`^([a-z]+)([0-9]+)$`),
		regexp.MustCompile(`^([0-9]+)([a-z]+)$`),
	}
)

// fuzzyBoundary are the runes that start a word for scoring purposes.
const fuzzyBoundary = " -_./:"

// scorePositions scores one alignment: boundaries and early matches help,
// gaps cost, consecutive runs earn a compounding bonus.
func scorePositions(text []rune, positions []int) float64 {
	score := 0.0
	last := -1
	consecutive := 0
	for _, i := range positions {
		if last == i-1 {
			consecutive++
			score -= float64(consecutive * 5)
		} else {
			consecutive = 0
			if last >= 0 {
				score += float64(i-last-1) * 2
			}
		}
		if i == 0 || strings.ContainsRune(fuzzyBoundary, text[i-1]) {
			score -= 10
		}
		score += float64(i) * 0.1
		last = i
	}
	return score
}

// alignFrom greedily aligns every query rune to the next text rune at or after
// start. It reports false when a rune has no place left.
func alignFrom(query, text []rune, start int) ([]int, bool) {
	var positions []int
	next := start
	for _, r := range query {
		i := slices.Index(text[next:], r)
		if i < 0 {
			return positions, false
		}
		positions = append(positions, next+i)
		next += i + 1
	}
	return positions, true
}

// indexRunes is the rune-slice equivalent of strings.Index.
func indexRunes(text, sub []rune, from int) int {
	if from < 0 {
		return -1
	}
	for i := from; i+len(sub) <= len(text); i++ {
		if slices.Equal(text[i:i+len(sub)], sub) {
			return i
		}
	}
	return -1
}

// matchQuery scores one query against one already lowercased text: the greedy
// alignment, then every re-alignment on a later anchor, keeping the best.
func matchQuery(query, text []rune) (bool, float64) {
	if len(query) == 0 {
		return true, 0
	}
	if len(query) > len(text) {
		return false, 0
	}
	positions, ok := alignFrom(query, text, 0)
	if !ok {
		return false, 0
	}
	score := scorePositions(text, positions)
	anchor := query
	if a := fuzzyAnchorRe.FindString(string(query)); a != "" {
		anchor = []rune(a)
	}
	for start := indexRunes(text, anchor, positions[0]+1); start >= 0; start = indexRunes(text, anchor, start+1) {
		pos, ok := alignFrom(query, text, start)
		if !ok {
			break
		}
		score = min(score, scorePositions(text, pos))
	}
	if slices.Equal(query, text) {
		score -= 100
	}
	return true, score
}

// fuzzyMatch reports whether query matches text, case-insensitively, and how
// well: lower score is better. A query that is letters plus digits (or the
// reverse) also tries the swapped form, so one mistyped order still matches.
func fuzzyMatch(query, text string) (bool, float64) {
	lower := strings.ToLower(query)
	q := []rune(lower)
	t := []rune(strings.ToLower(text))
	matches, score := matchQuery(q, t)

	swapped := ""
	for _, re := range fuzzyLetterDigitRe {
		if m := re.FindStringSubmatch(lower); m != nil {
			swapped = m[2] + m[1]
			break
		}
	}
	if swapped == "" {
		return matches, score
	}
	swappedMatches, swappedScore := matchQuery([]rune(swapped), t)
	if !swappedMatches {
		return matches, score
	}
	swappedScore += 5
	if matches && score <= swappedScore {
		return matches, score
	}
	return true, swappedScore
}

// fuzzyFilter ranks the items whose text matches every query token, best score
// first and ties in input order. Tokens split on whitespace or "/", and a
// blank query keeps the input order.
func fuzzyFilter[T any](items []T, query string, getText func(T) string) []T {
	if strings.TrimSpace(query) == "" {
		return items
	}
	tokens := strings.FieldsFunc(query, func(r rune) bool {
		return r == '/' || unicode.IsSpace(r)
	})
	if len(tokens) == 0 {
		return items
	}
	type scored struct {
		item  T
		score float64
	}
	var hits []scored
	for _, item := range items {
		text := getText(item)
		total := 0.0
		all := true
		for _, token := range tokens {
			matches, score := fuzzyMatch(token, text)
			if !matches {
				all = false
				break
			}
			total += score
		}
		if all {
			hits = append(hits, scored{item: item, score: total})
		}
	}
	slices.SortStableFunc(hits, func(a, b scored) int { return cmp.Compare(a.score, b.score) })
	out := make([]T, len(hits))
	for i, h := range hits {
		out[i] = h.item
	}
	return out
}

// compKind is which pool the open dropdown draws from.
type compKind int

const (
	compCommands compKind = iota
	compArgs
)

// compRows is how many dropdown rows are visible at once.
const compRows = 5

// compItem is one dropdown row. value is both the token the accept inserts and
// the text the filter searches, label is what the row shows, args the command's
// argument hint and desc its one-line help.
type compItem struct {
	value string
	label string
	args  string
	desc  string
}

// completion is the open dropdown: kind the pool, cmd the command whose
// arguments are listed (no slash), items the filtered rows and sel the
// selected one. A nil *Model field means closed.
type completion struct {
	kind  compKind
	cmd   string
	items []compItem
	sel   int
}

// supportsArgComp reports whether the command completes an argument.
func (m *Model) supportsArgComp(cmd string) bool {
	switch cmd {
	case "start", "stop", "restart", "remove", "drop", "add", "autostart", "telegram":
		return true
	}
	return false
}

// argValues is one command's argument pool in source order: the all keyword,
// then the names the command accepts. /start only offers what can still be
// started.
func (m *Model) argValues(cmd string) []string {
	switch cmd {
	case "start":
		return append([]string{"all"}, m.idleNames()...)
	case "stop":
		return append([]string{"all"}, m.usernames()...)
	case "restart", "remove", "drop", "add", "autostart":
		return m.usernames()
	case "telegram":
		return []string{"on", "off"}
	}
	return nil
}

// idleNames is the saved list without the names a run is already busy with, so
// the /start dropdown only offers what can still start. With no run every
// saved name qualifies.
func (m *Model) idleNames() []string {
	saved := m.savedNames()
	if m.ctrl == nil {
		return saved
	}
	busy := make(map[string]bool, len(m.targets))
	for _, t := range m.targets {
		if t.user != "" && !t.idle {
			busy[t.user] = true
		}
	}
	out := make([]string, 0, len(saved))
	for _, user := range saved {
		if !busy[user] {
			out = append(out, user)
		}
	}
	return out
}

// commandCompItems is the command pool in table order.
func (m *Model) commandCompItems() []compItem {
	out := make([]compItem, 0, len(commands))
	for _, c := range commands {
		out = append(out, compItem{value: c.name, label: "/" + c.name, args: c.args, desc: c.help})
	}
	return out
}

// argCompItems dresses the argument pool for the dropdown: the all keyword
// with its description, usernames behind an @ label, modes as themselves.
func (m *Model) argCompItems(cmd string) []compItem {
	var out []compItem
	for _, v := range m.argValues(cmd) {
		it := compItem{value: v, label: v}
		switch {
		case v == "all":
			it.desc = "every saved target"
		case cmd != "telegram":
			it.label = "@" + v
		}
		out = append(out, it)
	}
	return out
}

// refreshComp rebuilds the dropdown from the input line and its cursor. The
// command pool lives before the first space, the argument pool after it; a
// context that cannot complete closes instead.
func (m *Model) refreshComp() {
	value := m.input.Value()
	if m.input.Position() != len([]rune(value)) || !strings.HasPrefix(value, "/") {
		m.comp = nil
		return
	}
	head, arg, hasArg := strings.Cut(value, " ")
	if !hasArg {
		query := strings.TrimPrefix(head, "/")
		items := fuzzyFilter(m.commandCompItems(), query, compItemValue)
		if len(items) == 0 {
			m.comp = nil
			return
		}
		m.comp = &completion{kind: compCommands, items: items, sel: compSelect(items, query)}
		return
	}
	cmd := strings.TrimPrefix(head, "/")
	if !m.supportsArgComp(cmd) || strings.ContainsAny(arg, " ,") {
		m.comp = nil
		return
	}
	items := fuzzyFilter(m.argCompItems(cmd), arg, compItemValue)
	if len(items) == 0 {
		m.comp = nil
		return
	}
	m.comp = &completion{kind: compArgs, cmd: cmd, items: items, sel: compSelect(items, arg)}
}

// compItemValue is the text a dropdown filter searches.
func compItemValue(it compItem) string { return it.value }

// compSelect picks the row after a filter refresh: the exact value, else the
// first value the query is a prefix of, else the first row.
func compSelect(items []compItem, query string) int {
	for i, it := range items {
		if it.value == query {
			return i
		}
	}
	for i, it := range items {
		if strings.HasPrefix(it.value, query) {
			return i
		}
	}
	return 0
}

// moveComp moves the selection: one step wraps at both ends, a page clamps to
// the ends.
func (m *Model) moveComp(delta int) {
	if m.comp == nil || len(m.comp.items) == 0 {
		return
	}
	n := len(m.comp.items)
	if delta == 1 || delta == -1 {
		m.comp.sel = (m.comp.sel + delta + n) % n
		return
	}
	m.comp.sel = min(max(m.comp.sel+delta, 0), n-1)
}

// compAccept fills the input from the selected row. An argument lands as one
// whole line and never submits. A command gets its trailing space: with
// arguments the dropdown moves on to them, without them enter runs the command
// and tab only fills.
func (m *Model) compAccept(enter bool) tea.Cmd {
	if m.comp == nil || m.comp.sel >= len(m.comp.items) {
		m.comp = nil
		return nil
	}
	c := m.comp
	it := c.items[c.sel]
	if c.kind == compArgs {
		m.input.SetValue("/" + c.cmd + " " + it.value)
		m.input.CursorEnd()
		m.comp = nil
		return nil
	}
	m.input.SetValue("/" + it.value + " ")
	m.input.CursorEnd()
	if m.supportsArgComp(it.value) {
		m.refreshComp()
		return nil
	}
	m.comp = nil
	if enter {
		return m.submit()
	}
	return nil
}

// compHint is the key reminder while a dropdown is open.
func (m *Model) compHint() string {
	if m.comp.kind == compArgs {
		return "up/down select · tab/enter fill · esc close"
	}
	return "up/down select · tab fill · enter run · esc close"
}

// compView renders the open dropdown at its normal height: up to compRows rows
// windowed around the selection, plus a ghost overflow row when the pool is
// longer.
func (m *Model) compView(w int) []string {
	return m.compLines(w, compRows+1)
}

// compHeight is the most dropdown rows a frame of h lines can spend while
// leaving room for the table body and the rest of the skeleton.
func compHeight(h int) int {
	return max(1, min(compRows+1, h-8))
}

// compLines renders at most limit dropdown rows: the full window when it fits,
// else a window around the selection plus an overflow row, or just the selected
// row when only one line is left.
func (m *Model) compLines(w, limit int) []string {
	if m.comp == nil || len(m.comp.items) == 0 || limit < 1 {
		return nil
	}
	items := m.comp.items
	sel := m.comp.sel
	full := min(compRows, len(items))
	if len(items) > compRows {
		full++
	}
	if limit >= full {
		start := min(max(sel-2, 0), max(len(items)-compRows, 0))
		rows := make([]string, 0, compRows+1)
		for i := start; i < len(items) && i < start+compRows; i++ {
			rows = append(rows, compRow(items[i], i == sel, w))
		}
		if len(items) > compRows {
			rows = append(rows, compOverflow(sel, len(items), w))
		}
		return rows
	}
	if limit == 1 {
		return []string{compRow(items[sel], true, w)}
	}
	visible := limit - 1
	start := min(max(sel-visible/2, 0), max(len(items)-visible, 0))
	rows := make([]string, 0, limit)
	for i := start; i < len(items) && i < start+visible; i++ {
		rows = append(rows, compRow(items[i], i == sel, w))
	}
	return append(rows, compOverflow(sel, len(items), w))
}

// compOverflow is the ghost row that keeps the selection count visible when
// the pool is windowed.
func compOverflow(sel, n, w int) string {
	row := fmt.Sprintf("  (%d/%d)", sel+1, n)
	return cut(ghostStyle.Render(row), w)
}

// compRow is one dropdown line: the marker, the label, then the argument hint
// and the description while they fit. The selected line reverses the whole
// width.
func compRow(it compItem, sel bool, w int) string {
	prefix := "  "
	if sel {
		prefix = "→ "
	}
	line := prefix + it.label
	if avail := w - lipgloss.Width(line); it.args != "" && avail > 3 {
		line += "  " + clip(it.args, avail-2)
	}
	if avail := w - lipgloss.Width(line); it.desc != "" && avail > 3 {
		line += "  " + hintStyle.Render(clip(it.desc, avail-2))
	}
	line = cut(line, w)
	if sel {
		line = cursorStyle.Render(padRight(line, w))
	}
	return line
}
