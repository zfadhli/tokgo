package tui

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
	"unicode"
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
