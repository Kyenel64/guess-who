package cards

import (
	"context"
	crand "crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"sort"
	"strings"
	"sync"
)

// VisionMode controls when the vision check runs.
type VisionMode string

const (
	VisionOff      VisionMode = "off"
	VisionFallback VisionMode = "fallback" // only for images not from Wikipedia
	VisionAll      VisionMode = "all"
)

func ParseVisionMode(s string) VisionMode {
	switch VisionMode(strings.ToLower(strings.TrimSpace(s))) {
	case VisionOff:
		return VisionOff
	case VisionAll:
		return VisionAll
	}
	return VisionFallback
}

// Pipeline runs topic -> candidates -> images -> deck.
type Pipeline struct {
	LLM        CandidateGenerator // nil: AI generation disabled
	Finders    []ImageFinder      // tried in order
	Verifier   ImageVerifier      // nil: no vision check
	VisionMode VisionMode
	Cache      *Cache
	// Concurrency is how many candidates are looked up at once (default 4).
	Concurrency int
}

var ErrAIDisabled = errors.New("AI card generation isn't set up on this server (no ANTHROPIC_API_KEY); use the test deck")

func (p *Pipeline) Enabled() bool { return p != nil && p.LLM != nil }

// Generate builds a deck of req.Count cards, with the leftover candidates
// kept as spares for rerolls. progress receives short status lines.
func (p *Pipeline) Generate(ctx context.Context, req Request, progress func(string)) (*Deck, error) {
	if progress == nil {
		progress = func(string) {}
	}
	topic := strings.TrimSpace(req.Topic)
	if topic == "" {
		return nil, errors.New("topic is empty")
	}
	want := max(2*req.Count, req.Count+4)

	pool := p.Cache.Topic(topic)
	if len(pool) > 0 {
		progress("Using saved cards for this topic…")
	}
	ordered := order(pool, req.Difficulty)
	if countAtLeast(ordered, req.Difficulty.MinFame()) < req.Count+2 {
		if p.LLM == nil {
			if len(ordered) < req.Count {
				return nil, ErrAIDisabled
			}
		} else {
			progress("Asking the AI for ideas…")
			more, err := p.LLM.Candidates(ctx, topic, want, req.Difficulty, names(pool))
			if err != nil {
				return nil, err
			}
			p.Cache.AddTopic(topic, more)
			pool = append(pool, more...)
			ordered = order(pool, req.Difficulty)
		}
	}

	deck := newDeck(topic, req.Difficulty)
	idx := p.fill(ctx, deck, ordered, req.Count, progress)

	if len(deck.Cards) < req.Count && p.LLM != nil && ctx.Err() == nil {
		progress("Some pictures were missing; asking for more ideas…")
		more, err := p.LLM.Candidates(ctx, topic, 2*(req.Count-len(deck.Cards))+2, req.Difficulty, deck.usedNames())
		if err == nil {
			p.Cache.AddTopic(topic, more)
			extra := order(more, req.Difficulty)
			deck.addSpares(ordered[idx:])
			ordered = extra
			idx = p.fill(ctx, deck, ordered, req.Count, progress)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(deck.Cards) < req.Count {
		return nil, fmt.Errorf("only found pictures for %d of %d cards; try a broader topic", len(deck.Cards), req.Count)
	}
	deck.addSpares(ordered[idx:])
	return deck, nil
}

// fill resolves candidates in small parallel batches until the deck has
// count cards. It returns how far into list it got.
func (p *Pipeline) fill(ctx context.Context, deck *Deck, list []Candidate, count int, progress func(string)) int {
	idx := 0
	for len(deck.Cards) < count && idx < len(list) && ctx.Err() == nil {
		need := count - len(deck.Cards)
		end := min(idx+need+1, len(list)) // one extra absorbs a miss
		batch := list[idx:end]
		idx = end
		imgs := p.resolveAll(ctx, batch)
		for i, c := range batch {
			if deck.isUsed(c.Name) {
				continue
			}
			deck.markUsed(c.Name)
			if imgs[i] == nil {
				continue
			}
			card := cardFrom(c, imgs[i])
			if len(deck.Cards) < count {
				deck.Cards = append(deck.Cards, card)
			} else {
				deck.mu.Lock()
				deck.spareCards = append(deck.spareCards, card)
				deck.mu.Unlock()
			}
		}
		progress(fmt.Sprintf("Found pictures for %d of %d cards…", len(deck.Cards), count))
	}
	return idx
}

func (p *Pipeline) resolveAll(ctx context.Context, batch []Candidate) []*Image {
	conc := p.Concurrency
	if conc <= 0 {
		conc = 4
	}
	sem := make(chan struct{}, conc)
	out := make([]*Image, len(batch))
	var wg sync.WaitGroup
	for i, c := range batch {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			out[i] = p.resolve(ctx, c)
		}()
	}
	wg.Wait()
	return out
}

func imageKey(c Candidate) string {
	return Normalize(c.Name) + "|" + Normalize(c.ImageSearchQuery)
}

// resolve finds a picture for c, trying each finder in order and running
// the vision check where configured. Results are cached.
func (p *Pipeline) resolve(ctx context.Context, c Candidate) *Image {
	key := imageKey(c)
	if e := p.Cache.Image(key); e != nil {
		if e.Image != nil {
			return e.Image
		}
		if e.NotFound {
			return nil
		}
	}
	var rejected []string
	hadErr := false
	for _, f := range p.Finders {
		img, err := f.Find(ctx, c)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			log.Printf("image: %s for %q: %v", f.Name(), c.Name, err)
			hadErr = true
			continue
		}
		if img == nil {
			continue
		}
		if p.shouldVerify(img) {
			ok, err := p.Verifier.Verify(ctx, *img, c)
			if err != nil {
				// A flaky check shouldn't cost us the card.
				log.Printf("vision check for %q failed, keeping image: %v", c.Name, err)
			} else if !ok {
				log.Printf("vision check rejected %s image for %q", f.Name(), c.Name)
				rejected = append(rejected, img.URL)
				continue
			}
		}
		p.Cache.PutImage(key, ImageEntry{Image: img, Rejected: rejected})
		return img
	}
	if !hadErr && ctx.Err() == nil {
		p.Cache.PutImage(key, ImageEntry{NotFound: true, Rejected: rejected})
	}
	return nil
}

func (p *Pipeline) shouldVerify(img *Image) bool {
	if p.Verifier == nil {
		return false
	}
	switch p.VisionMode {
	case VisionAll:
		return true
	case VisionFallback:
		return img.Source != "wikipedia"
	}
	return false
}

// Reroll returns a replacement card from the deck's spares, asking the LLM
// for more ideas when the spares run out.
func (p *Pipeline) Reroll(ctx context.Context, deck *Deck) (Card, error) {
	if c, ok := deck.popSpareCard(); ok {
		c.ID = NewID()
		return c, nil
	}
	askedLLM := false
	for attempts := 0; attempts < 8; attempts++ {
		cand, ok := deck.popSpare()
		if !ok {
			if p.LLM == nil || askedLLM {
				return Card{}, errors.New("no more spare cards for this topic")
			}
			askedLLM = true
			more, err := p.LLM.Candidates(ctx, deck.Topic, 6, deck.Difficulty, deck.usedNames())
			if err != nil {
				return Card{}, err
			}
			p.Cache.AddTopic(deck.Topic, more)
			deck.addSpares(order(more, deck.Difficulty))
			continue
		}
		if img := p.resolve(ctx, cand); img != nil {
			return cardFrom(cand, img), nil
		}
	}
	return Card{}, errors.New("couldn't find a replacement with a picture")
}

// Custom makes a card for a name the host typed. It keeps the card even
// when no picture is found.
func (p *Pipeline) Custom(ctx context.Context, name string) (Card, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return Card{}, errors.New("name is empty")
	}
	c := Candidate{Name: name, ImageSearchQuery: name, Fame: 3}
	return cardFrom(c, p.resolve(ctx, c)), nil
}

func cardFrom(c Candidate, img *Image) Card {
	card := Card{ID: NewID(), Name: c.Name, Description: c.ShortDescription, Fame: c.Fame, Aliases: c.Aliases}
	if img != nil {
		card.ImageURL, card.ImagePage, card.ImageSource = img.URL, img.PageURL, img.Source
	}
	return card
}

// order dedupes candidates and returns those at or above the difficulty's
// minimum fame (shuffled, so a cached topic plays differently each time),
// followed by the rest from most to least famous as a fallback.
func order(pool []Candidate, d Difficulty) []Candidate {
	seen := map[string]bool{}
	var ok, rest []Candidate
	for _, c := range pool {
		c.Name = strings.TrimSpace(c.Name)
		k := Normalize(c.Name)
		if k == "" || seen[k] {
			continue
		}
		seen[k] = true
		if c.Fame >= d.MinFame() {
			ok = append(ok, c)
		} else {
			rest = append(rest, c)
		}
	}
	rand.Shuffle(len(ok), func(i, j int) { ok[i], ok[j] = ok[j], ok[i] })
	sort.SliceStable(rest, func(i, j int) bool { return rest[i].Fame > rest[j].Fame })
	return append(ok, rest...)
}

func countAtLeast(cs []Candidate, minFame int) int {
	n := 0
	for _, c := range cs {
		if c.Fame >= minFame {
			n++
		}
	}
	return n
}

func names(cs []Candidate) []string {
	out := make([]string, len(cs))
	for i, c := range cs {
		out[i] = c.Name
	}
	return out
}

func NewID() string {
	b := make([]byte, 6)
	_, _ = crand.Read(b)
	return hex.EncodeToString(b)
}
