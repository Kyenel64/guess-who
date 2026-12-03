package game

import (
	"strings"

	"guesswho/cards"
)

// GuessMatches is a forgiving comparison between a guess and a card:
// case, accents, punctuation, a leading "the" and small typos are ignored,
// aliases count, and a person's surname alone is accepted. Anything it
// misses can be accepted by another player ("close enough").
func GuessMatches(guess string, card cards.Card) bool {
	g := cards.Normalize(guess)
	if g == "" {
		return false
	}
	for _, target := range append([]string{card.Name}, card.Aliases...) {
		t := cards.Normalize(target)
		if t == "" {
			continue
		}
		if g == t || strings.ReplaceAll(g, " ", "") == strings.ReplaceAll(t, " ", "") {
			return true
		}
		if levenshtein(g, t) <= typoBudget(t) {
			return true
		}
	}
	// "Einstein" for "Albert Einstein": accept the last word of a 2-3 word
	// name when it is long enough to be distinctive.
	words := strings.Fields(cards.Normalize(card.Name))
	if n := len(words); n >= 2 && n <= 3 {
		last := words[n-1]
		if len(last) >= 4 && (g == last || (len(last) >= 6 && levenshtein(g, last) <= 1)) {
			return true
		}
	}
	return false
}

func typoBudget(s string) int {
	switch n := len(s); {
	case n <= 4:
		return 0
	case n <= 8:
		return 1
	default:
		return 2
	}
}

// levenshtein is the optimal-string-alignment edit distance: insertions,
// deletions, substitutions and swapped neighbours ("ie" for "ei") cost 1.
func levenshtein(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	d := make([][]int, len(ra)+1)
	for i := range d {
		d[i] = make([]int, len(rb)+1)
		d[i][0] = i
	}
	for j := range d[0] {
		d[0][j] = j
	}
	for i := 1; i <= len(ra); i++ {
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			d[i][j] = min(d[i-1][j]+1, d[i][j-1]+1, d[i-1][j-1]+cost)
			if i > 1 && j > 1 && ra[i-1] == rb[j-2] && ra[i-2] == rb[j-1] {
				d[i][j] = min(d[i][j], d[i-2][j-2]+1)
			}
		}
	}
	return d[len(ra)][len(rb)]
}
