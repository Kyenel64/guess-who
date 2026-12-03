// Package cards turns a topic into a deck of playable cards: an LLM proposes
// candidates, image finders look up a picture for each one, an optional
// vision check rejects wrong pictures, and results are cached on disk.
package cards

import (
	"context"
	"regexp"
	"strings"
	"sync"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// Candidate is what the LLM proposes. It never contains an image URL.
type Candidate struct {
	Name             string   `json:"name"`
	ShortDescription string   `json:"short_description"`
	ImageSearchQuery string   `json:"image_search_query"`
	Fame             int      `json:"fame"`
	Aliases          []string `json:"aliases,omitempty"`
	// FandomWiki is the subdomain of a Fandom wiki that covers this
	// candidate (e.g. "minecraft"), or empty.
	FandomWiki string `json:"fandom_wiki,omitempty"`
}

// Card is a candidate with a resolved image, ready to be dealt.
type Card struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	ImageURL    string   `json:"imageUrl,omitempty"`
	ImagePage   string   `json:"imagePage,omitempty"`
	ImageSource string   `json:"imageSource,omitempty"`
	Emoji       string   `json:"emoji,omitempty"`
	Fame        int      `json:"fame,omitempty"`
	Aliases     []string `json:"aliases,omitempty"`
}

// Image is a picture found for a candidate.
type Image struct {
	URL     string `json:"url"`
	PageURL string `json:"pageUrl,omitempty"`
	Source  string `json:"source"`
}

type Difficulty string

const (
	Easy   Difficulty = "easy"
	Medium Difficulty = "medium"
	Hard   Difficulty = "hard"
)

func ParseDifficulty(s string) Difficulty {
	switch Difficulty(s) {
	case Easy, Hard:
		return Difficulty(s)
	}
	return Medium
}

// MinFame is the lowest fame (1-5) a candidate may have at this difficulty.
func (d Difficulty) MinFame() int {
	switch d {
	case Easy:
		return 4
	case Hard:
		return 1
	}
	return 3
}

// Request asks for Count cards about Topic.
type Request struct {
	Topic      string
	Count      int
	Difficulty Difficulty
}

// Deck is the result of a generation. Cards is owned by the caller (the
// game room); the spare pool is guarded by the deck's own mutex so that a
// reroll running outside the room lock never races with the room.
type Deck struct {
	Topic      string
	Difficulty Difficulty
	Cards      []Card

	mu         sync.Mutex
	spareCards []Card          // already resolved (static decks)
	spares     []Candidate     // not yet resolved
	used       map[string]bool // normalized names already dealt or tried
}

func newDeck(topic string, d Difficulty) *Deck {
	return &Deck{Topic: topic, Difficulty: d, used: map[string]bool{}}
}

// NewStaticDeck wraps a fixed list of cards (used for the test deck and for
// tests). It has no spares unless provided.
func NewStaticDeck(topic string, cards []Card, spares []Card) *Deck {
	d := newDeck(topic, Medium)
	d.Cards = cards
	for _, c := range cards {
		d.used[Normalize(c.Name)] = true
	}
	d.spareCards = spares
	return d
}

func (d *Deck) SpareCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.spareCards) + len(d.spares)
}

// popSpareCard returns a pre-resolved spare, if any.
func (d *Deck) popSpareCard() (Card, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.spareCards) == 0 {
		return Card{}, false
	}
	c := d.spareCards[0]
	d.spareCards = d.spareCards[1:]
	d.used[Normalize(c.Name)] = true
	return c, true
}

// popSpare removes and returns the next spare not already used.
func (d *Deck) popSpare() (Candidate, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for len(d.spares) > 0 {
		c := d.spares[0]
		d.spares = d.spares[1:]
		k := Normalize(c.Name)
		if d.used[k] {
			continue
		}
		d.used[k] = true
		return c, true
	}
	return Candidate{}, false
}

func (d *Deck) addSpares(cs []Candidate) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, c := range cs {
		if !d.used[Normalize(c.Name)] {
			d.spares = append(d.spares, c)
		}
	}
}

func (d *Deck) isUsed(name string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.used[Normalize(name)]
}

func (d *Deck) markUsed(name string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.used[Normalize(name)] = true
}

func (d *Deck) usedNames() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]string, 0, len(d.used))
	for k := range d.used {
		out = append(out, k)
	}
	return out
}

// CandidateGenerator is the LLM step: topic -> candidates.
type CandidateGenerator interface {
	Candidates(ctx context.Context, topic string, n int, d Difficulty, exclude []string) ([]Candidate, error)
}

// ImageFinder looks up one picture for a candidate. It returns (nil, nil)
// when it simply found nothing.
type ImageFinder interface {
	Name() string
	Find(ctx context.Context, c Candidate) (*Image, error)
}

// ImageVerifier answers "is this image X?".
type ImageVerifier interface {
	Verify(ctx context.Context, img Image, c Candidate) (bool, error)
}

var (
	parenRe   = regexp.MustCompile(`\s*\([^)]*\)`)
	nonWordRe = regexp.MustCompile(`[^a-z0-9]+`)
)

// Normalize lowercases, strips accents, parentheticals, punctuation and a
// leading article, so "The Beatles", "beatles" and "Beatles!" compare equal.
func Normalize(s string) string {
	s = parenRe.ReplaceAllString(s, "")
	var b strings.Builder
	for _, r := range norm.NFD.String(strings.ToLower(s)) {
		if unicode.Is(unicode.Mn, r) {
			continue
		}
		b.WriteRune(r)
	}
	s = strings.TrimSpace(nonWordRe.ReplaceAllString(b.String(), " "))
	for _, art := range []string{"the ", "a ", "an "} {
		if strings.HasPrefix(s, art) && len(s) > len(art)+2 {
			s = s[len(art):]
			break
		}
	}
	return s
}
