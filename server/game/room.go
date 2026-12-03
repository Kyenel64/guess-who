// Package game holds rooms, players and the round state machine:
//
//	lobby → topic → generating → host_preview → playing → round_over → (topic | lobby)
//
// All room state is guarded by Room.mu. Every change ends with a broadcast
// that sends each client its own filtered view (see view.go): a player's
// own card never leaves the server while they are still guessing.
package game

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"guesswho/cards"
)

type Phase string

const (
	PhaseLobby       Phase = "lobby"
	PhaseTopic       Phase = "topic"
	PhaseGenerating  Phase = "generating"
	PhaseHostPreview Phase = "host_preview"
	PhasePlaying     Phase = "playing"
	PhaseRoundOver   Phase = "round_over"
)

const (
	MaxPlayers      = 12
	MinPlayers      = 2
	maxNameLen      = 20
	maxTextLen      = 200
	maxTopicLen     = 100
	hostGracePeriod = 60 * time.Second
	// genCooldown stops a host from looping generate → cancel → generate.
	genCooldown = 10 * time.Second
)

// DeckSource is the card pipeline as seen by a room.
type DeckSource interface {
	Enabled() bool
	Generate(ctx context.Context, req cards.Request, progress func(string)) (*cards.Deck, error)
	Reroll(ctx context.Context, deck *cards.Deck) (cards.Card, error)
	Custom(ctx context.Context, name string) (cards.Card, error)
}

type Player struct {
	ID        string
	Token     string
	Name      string
	client    *Client
	Connected bool
	LastSeen  time.Time

	InRound  bool // dealt a card this round (false = spectator)
	CardID   string
	Finished bool
	Place    int
}

// LogEntry is one typed guess. Questions and answers happen out loud on the
// voice call, so guesses are the only thing the game records.
type LogEntry struct {
	ID       int    `json:"id"`
	PlayerID string `json:"playerId"`
	Text     string `json:"text"`
	Correct  bool   `json:"correct,omitempty"`
	Accepted bool   `json:"accepted,omitempty"` // wrong guess accepted by another player
	Turn     int    `json:"turn"`
}

type Room struct {
	Code    string
	created time.Time
	source  DeckSource

	mu      sync.Mutex
	phase   Phase
	hostID  string
	players []*Player

	// Round setup.
	topic       string
	difficulty  cards.Difficulty
	withPreview bool
	status      string // progress or last error, shown to the host
	deck        *cards.Deck
	deckBusy    bool // a reroll/replace is running outside the lock
	genID       int
	cancelGen   context.CancelFunc
	lastGenAt   time.Time
	round       int

	// Play.
	cards     map[string]cards.Card // card ID -> card
	turnOrder []string              // player IDs
	turnID    string                // player whose turn it is
	turnNum   int
	log       []*LogEntry
	nextEntry int
	places    int
}

func newRoom(code string, src DeckSource) *Room {
	return &Room{Code: code, created: time.Now(), source: src, phase: PhaseLobby, difficulty: cards.Medium, withPreview: true}
}

// ---- connection lifecycle ----

// Join attaches c to an existing player (token match) or adds a new one.
func (r *Room) Join(c *Client, name, token string) (*Player, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var p *Player
	if token != "" {
		for _, q := range r.players {
			if q.Token == token {
				p = q
				break
			}
		}
	}
	if p == nil {
		name = cleanText(name, maxNameLen)
		if name == "" {
			return nil, errors.New("pick a nickname")
		}
		if len(r.players) >= MaxPlayers {
			return nil, fmt.Errorf("room is full (%d players)", MaxPlayers)
		}
		p = &Player{ID: cards.NewID(), Token: cards.NewID() + cards.NewID(), Name: r.uniqueName(name)}
		r.players = append(r.players, p)
		if r.hostID == "" {
			r.hostID = p.ID
		}
	}
	if old := p.client; old != nil && old != c {
		old.Close()
	}
	p.client = c
	p.Connected = true
	p.LastSeen = time.Now()
	c.send(mustJSON(map[string]any{"type": "joined", "playerId": p.ID, "token": p.Token, "code": r.Code}))
	r.broadcastLocked()
	return p, nil
}

// Disconnect marks the player offline if c is still their connection.
func (r *Room) Disconnect(c *Client, playerID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p := r.player(playerID)
	if p == nil || p.client != c {
		return
	}
	p.client = nil
	p.Connected = false
	p.LastSeen = time.Now()
	r.broadcastLocked()
}

// Tick runs housekeeping: hand the host role on if the host has been
// offline too long. It reports whether the room is abandoned.
func (r *Room) Tick(now time.Time, abandonAfter time.Duration) (abandoned bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	anyOnline, lastSeen := false, r.created
	for _, p := range r.players {
		if p.Connected {
			anyOnline = true
		}
		if p.LastSeen.After(lastSeen) {
			lastSeen = p.LastSeen
		}
	}
	if !anyOnline {
		return now.Sub(lastSeen) > abandonAfter
	}
	if h := r.player(r.hostID); h == nil || (!h.Connected && now.Sub(h.LastSeen) > hostGracePeriod) {
		for _, p := range r.players {
			if p.Connected {
				r.hostID = p.ID
				r.broadcastLocked()
				break
			}
		}
	}
	return false
}

// ---- message dispatch ----

type inbound struct {
	Type       string `json:"type"`
	Text       string `json:"text"`
	Topic      string `json:"topic"`
	Difficulty string `json:"difficulty"`
	Preview    *bool  `json:"preview"`
	Index      int    `json:"index"`
	Name       string `json:"name"`
	EntryID    int    `json:"entryId"`
	PlayerID   string `json:"playerId"`
}

// Handle applies one client message from player pid.
func (r *Room) Handle(pid string, raw []byte) error {
	var m inbound
	if err := json.Unmarshal(raw, &m); err != nil {
		return errors.New("bad message")
	}
	switch m.Type {
	case "reroll":
		return r.reroll(pid, m.Index)
	case "replace_card":
		return r.replaceCard(pid, m.Index, m.Name)
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	p := r.player(pid)
	if p == nil {
		return errors.New("you are not in this room")
	}
	var err error
	switch m.Type {
	case "ping":
		return nil
	case "choose_topic":
		err = r.chooseTopic(p)
	case "generate":
		err = r.generate(p, m.Topic, m.Difficulty, m.Preview)
	case "test_deck":
		err = r.useTestDeck(p, m.Preview)
	case "back_to_topic":
		err = r.backToTopic(p)
	case "start_round":
		err = r.startRound(p)
	case "end_turn":
		err = r.endTurn(p)
	case "guess":
		err = r.guess(p, m.Text)
	case "accept_guess":
		err = r.acceptGuess(p, m.EntryID)
	case "end_round":
		err = r.endRound(p)
	case "next_round":
		err = r.chooseTopic(p)
	case "to_lobby":
		err = r.toLobby(p)
	case "kick":
		err = r.kick(p, m.PlayerID)
	case "make_host":
		err = r.makeHost(p, m.PlayerID)
	case "leave":
		r.removePlayer(p.ID)
		if p.client != nil {
			p.client.Close()
		}
	default:
		err = fmt.Errorf("unknown message %q", m.Type)
	}
	if err == nil {
		r.broadcastLocked()
	}
	return err
}

// ---- host: setup ----

func (r *Room) requireHost(p *Player) error {
	if p.ID != r.hostID {
		return errors.New("only the host can do that")
	}
	return nil
}

func (r *Room) chooseTopic(p *Player) error {
	if err := r.requireHost(p); err != nil {
		return err
	}
	switch r.phase {
	case PhaseLobby, PhaseRoundOver, PhaseHostPreview:
	default:
		return fmt.Errorf("can't pick a topic during %s", r.phase)
	}
	r.resetRound()
	r.phase = PhaseTopic
	r.status = ""
	return nil
}

func (r *Room) backToTopic(p *Player) error {
	if err := r.requireHost(p); err != nil {
		return err
	}
	if r.phase != PhaseGenerating && r.phase != PhaseHostPreview {
		return errors.New("nothing to cancel")
	}
	if r.deckBusy {
		return errors.New("wait for the current reroll to finish")
	}
	r.resetRound()
	r.phase = PhaseTopic
	return nil
}

func (r *Room) toLobby(p *Player) error {
	if err := r.requireHost(p); err != nil {
		return err
	}
	if r.deckBusy {
		return errors.New("wait for the current reroll to finish")
	}
	r.resetRound()
	r.phase = PhaseLobby
	r.status = ""
	return nil
}

// resetRound clears all per-round state and cancels any generation.
func (r *Room) resetRound() {
	if r.cancelGen != nil {
		r.cancelGen()
		r.cancelGen = nil
	}
	r.genID++
	r.deck = nil
	r.cards = nil
	r.turnOrder = nil
	r.turnID = ""
	r.turnNum = 0
	r.log = nil
	r.places = 0
	for _, q := range r.players {
		q.InRound, q.CardID, q.Finished, q.Place = false, "", false, 0
	}
}

func (r *Room) roundPlayerCount() int {
	n := 0
	for _, q := range r.players {
		if q.Connected {
			n++
		}
	}
	return n
}

func (r *Room) generate(p *Player, topic, difficulty string, preview *bool) error {
	if err := r.requireHost(p); err != nil {
		return err
	}
	if r.phase != PhaseTopic {
		return errors.New("not choosing a topic right now")
	}
	topic = cleanText(topic, maxTopicLen)
	if topic == "" {
		return errors.New("enter a topic")
	}
	n := r.roundPlayerCount()
	if n < MinPlayers {
		return fmt.Errorf("need at least %d players online", MinPlayers)
	}
	if wait := genCooldown - time.Since(r.lastGenAt); wait > 0 {
		return fmt.Errorf("wait %d more seconds before making new cards", int(wait.Seconds())+1)
	}
	r.lastGenAt = time.Now()
	r.topic = topic
	r.difficulty = cards.ParseDifficulty(difficulty)
	if preview != nil {
		r.withPreview = *preview
	}
	r.phase = PhaseGenerating
	r.status = "Starting…"
	r.genID++
	id := r.genID
	ctx, cancel := context.WithTimeout(cards.WithRoom(context.Background(), r.Code), 3*time.Minute)
	r.cancelGen = cancel
	req := cards.Request{Topic: topic, Count: n, Difficulty: r.difficulty}
	go func() {
		defer cancel()
		deck, err := r.source.Generate(ctx, req, func(msg string) {
			r.mu.Lock()
			defer r.mu.Unlock()
			if r.genID == id && r.phase == PhaseGenerating {
				r.status = msg
				r.broadcastLocked()
			}
		})
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.genID != id || r.phase != PhaseGenerating {
			return // cancelled or superseded
		}
		r.cancelGen = nil
		if err != nil {
			r.phase = PhaseTopic
			r.status = "Couldn't make cards: " + err.Error()
			r.broadcastLocked()
			return
		}
		r.deckReady(deck)
		r.broadcastLocked()
	}()
	return nil
}

func (r *Room) useTestDeck(p *Player, preview *bool) error {
	if err := r.requireHost(p); err != nil {
		return err
	}
	if r.phase != PhaseTopic {
		return errors.New("not choosing a topic right now")
	}
	n := r.roundPlayerCount()
	if n < MinPlayers {
		return fmt.Errorf("need at least %d players online", MinPlayers)
	}
	if preview != nil {
		r.withPreview = *preview
	}
	r.genID++
	deck := cards.TestDeck(n)
	r.topic = deck.Topic
	r.deckReady(deck)
	return nil
}

// deckReady moves to host preview, or straight into play when the host
// chose not to preview.
func (r *Room) deckReady(deck *cards.Deck) {
	r.deck = deck
	r.status = ""
	r.phase = PhaseHostPreview
	if !r.withPreview {
		if err := r.dealAndStart(); err != nil {
			r.status = err.Error()
		}
	}
}

// reroll replaces preview card i with a spare. The lookup can hit the
// network, so it runs without the room lock; deckBusy serializes it.
func (r *Room) reroll(pid string, i int) error {
	return r.swapCard(pid, i, func(ctx context.Context, d *cards.Deck) (cards.Card, error) {
		return r.source.Reroll(ctx, d)
	})
}

func (r *Room) replaceCard(pid string, i int, name string) error {
	name = cleanText(name, maxTopicLen)
	if name == "" {
		return errors.New("type a name for the card")
	}
	return r.swapCard(pid, i, func(ctx context.Context, _ *cards.Deck) (cards.Card, error) {
		c, err := r.source.Custom(ctx, name)
		if err != nil {
			// Keep the host's card even if the picture lookup failed.
			return cards.Card{ID: cards.NewID(), Name: name}, nil
		}
		return c, nil
	})
}

func (r *Room) swapCard(pid string, i int, fetch func(context.Context, *cards.Deck) (cards.Card, error)) error {
	r.mu.Lock()
	p := r.player(pid)
	switch {
	case p == nil:
		r.mu.Unlock()
		return errors.New("you are not in this room")
	case p.ID != r.hostID:
		r.mu.Unlock()
		return errors.New("only the host can do that")
	case r.phase != PhaseHostPreview || r.deck == nil:
		r.mu.Unlock()
		return errors.New("cards can only be changed during the preview")
	case i < 0 || i >= len(r.deck.Cards):
		r.mu.Unlock()
		return errors.New("no such card")
	case r.deckBusy:
		r.mu.Unlock()
		return errors.New("already changing a card")
	}
	r.deckBusy = true
	deck, id := r.deck, r.genID
	r.status = "Finding a new card…"
	r.broadcastLocked()
	r.mu.Unlock()

	ctx, cancel := context.WithTimeout(cards.WithRoom(context.Background(), r.Code), 90*time.Second)
	defer cancel()
	card, err := fetch(ctx, deck)

	r.mu.Lock()
	defer r.mu.Unlock()
	r.deckBusy = false
	r.status = ""
	if r.genID != id || r.deck != deck || r.phase != PhaseHostPreview {
		r.broadcastLocked()
		return nil
	}
	if err != nil {
		r.status = err.Error()
		r.broadcastLocked()
		return err
	}
	deck.Cards[i] = card
	r.broadcastLocked()
	return nil
}

func (r *Room) startRound(p *Player) error {
	if err := r.requireHost(p); err != nil {
		return err
	}
	if r.phase != PhaseHostPreview {
		return errors.New("no deck to start with")
	}
	if r.deckBusy {
		return errors.New("wait for the current reroll to finish")
	}
	return r.dealAndStart()
}

// dealAndStart shuffles the deck onto the online players. The host saw the
// deck in preview but not who gets which card.
func (r *Room) dealAndStart() error {
	var dealt []*Player
	for _, q := range r.players {
		if q.Connected {
			dealt = append(dealt, q)
		}
	}
	if len(dealt) < MinPlayers {
		return fmt.Errorf("need at least %d players online", MinPlayers)
	}
	deckCards := append([]cards.Card(nil), r.deck.Cards...)
	if len(deckCards) < len(dealt) {
		return fmt.Errorf("deck has %d cards but %d players are online; go back and regenerate", len(deckCards), len(dealt))
	}
	rand.Shuffle(len(deckCards), func(i, j int) { deckCards[i], deckCards[j] = deckCards[j], deckCards[i] })
	r.cards = map[string]cards.Card{}
	r.turnOrder = nil
	for i, q := range dealt {
		c := deckCards[i]
		r.cards[c.ID] = c
		q.InRound, q.CardID, q.Finished, q.Place = true, c.ID, false, 0
		r.turnOrder = append(r.turnOrder, q.ID)
	}
	// Start from a random player, then go round in join order.
	k := rand.IntN(len(r.turnOrder))
	r.turnOrder = append(r.turnOrder[k:], r.turnOrder[:k]...)
	r.log, r.places, r.turnNum = nil, 0, 0
	r.round++
	r.deck = nil
	r.phase = PhasePlaying
	r.status = ""
	r.setTurn(r.turnOrder[0])
	return nil
}

// ---- play ----

func (r *Room) setTurn(id string) {
	r.turnID = id
	r.turnNum++
	r.emit("your_turn", id, "")
}

func (r *Room) requireTurn(p *Player) error {
	if r.phase != PhasePlaying {
		return errors.New("the round isn't running")
	}
	if p.ID != r.turnID {
		return errors.New("it's not your turn")
	}
	return nil
}

func (r *Room) endTurn(p *Player) error {
	if r.phase != PhasePlaying {
		return errors.New("the round isn't running")
	}
	if p.ID != r.turnID && p.ID != r.hostID {
		return errors.New("it's not your turn")
	}
	r.advance()
	return nil
}

func (r *Room) guess(p *Player, text string) error {
	if err := r.requireTurn(p); err != nil {
		return err
	}
	text = cleanText(text, maxTextLen)
	if text == "" {
		return errors.New("type your guess")
	}
	card := r.cards[p.CardID]
	ok := GuessMatches(text, card)
	r.nextEntry++
	r.log = append(r.log, &LogEntry{ID: r.nextEntry, PlayerID: p.ID, Text: text, Correct: ok, Turn: r.turnNum})
	if ok {
		r.emit("correct", p.ID, card.Name)
		r.finish(p)
	} else {
		r.emit("wrong", p.ID, text)
	}
	if r.phase == PhasePlaying {
		r.advance()
	}
	return nil
}

// acceptGuess lets another player overrule the matcher ("close enough")
// on the most recent guess.
func (r *Room) acceptGuess(p *Player, entryID int) error {
	if r.phase != PhasePlaying {
		return errors.New("the round isn't running")
	}
	var e *LogEntry
	if len(r.log) > 0 {
		e = r.log[len(r.log)-1]
	}
	if e == nil || e.ID != entryID || e.Correct {
		return errors.New("only the latest wrong guess can be accepted")
	}
	if e.PlayerID == p.ID {
		return errors.New("someone else has to accept your guess")
	}
	if !p.InRound && p.ID != r.hostID {
		// Spectators can see cards too, but keep this to players and host.
		return errors.New("only players can accept a guess")
	}
	g := r.player(e.PlayerID)
	if g == nil || g.Finished {
		return errors.New("that player is already done")
	}
	e.Correct, e.Accepted = true, true
	r.emit("correct", g.ID, r.cards[g.CardID].Name)
	r.finish(g)
	if r.phase == PhasePlaying && r.turnID == g.ID {
		r.advance()
	}
	return nil
}

func (r *Room) finish(p *Player) {
	r.places++
	p.Finished, p.Place = true, r.places
	for _, q := range r.players {
		if q.InRound && !q.Finished {
			return
		}
	}
	r.phase = PhaseRoundOver
	r.turnID = ""
	r.emit("round_over", "", "")
}

// advance passes the turn to the next unfinished player, preferring ones
// who are online.
func (r *Room) advance() {
	n := len(r.turnOrder)
	if n == 0 {
		return
	}
	start := 0
	for i, id := range r.turnOrder {
		if id == r.turnID {
			start = i + 1
			break
		}
	}
	var fallback string
	for k := 0; k < n; k++ {
		q := r.player(r.turnOrder[(start+k)%n])
		if q == nil || q.Finished || !q.InRound {
			continue
		}
		if q.Connected {
			r.setTurn(q.ID)
			return
		}
		if fallback == "" {
			fallback = q.ID
		}
	}
	if fallback != "" {
		r.setTurn(fallback)
		return
	}
	r.phase = PhaseRoundOver
	r.turnID = ""
}

func (r *Room) endRound(p *Player) error {
	if err := r.requireHost(p); err != nil {
		return err
	}
	if r.phase != PhasePlaying {
		return errors.New("the round isn't running")
	}
	r.phase = PhaseRoundOver
	r.turnID = ""
	r.emit("round_over", "", "")
	return nil
}

// ---- membership ----

func (r *Room) kick(p *Player, target string) error {
	if err := r.requireHost(p); err != nil {
		return err
	}
	if target == p.ID {
		return errors.New("use leave instead")
	}
	q := r.player(target)
	if q == nil {
		return errors.New("no such player")
	}
	if q.client != nil {
		q.client.send(mustJSON(map[string]any{"type": "kicked"}))
		q.client.Close()
	}
	r.removePlayer(target)
	return nil
}

func (r *Room) makeHost(p *Player, target string) error {
	if err := r.requireHost(p); err != nil {
		return err
	}
	if r.player(target) == nil {
		return errors.New("no such player")
	}
	r.hostID = target
	return nil
}

func (r *Room) removePlayer(id string) {
	idx := -1
	for i, q := range r.players {
		if q.ID == id {
			idx = i
		}
	}
	if idx < 0 {
		return
	}
	r.players = append(r.players[:idx], r.players[idx+1:]...)
	if r.hostID == id {
		r.hostID = ""
		for _, q := range r.players {
			if q.Connected {
				r.hostID = q.ID
				break
			}
		}
		if r.hostID == "" && len(r.players) > 0 {
			r.hostID = r.players[0].ID
		}
	}
	if r.phase == PhasePlaying {
		wasTurn := r.turnID == id
		if wasTurn {
			r.advance() // uses the old position in turnOrder
		}
		for i, t := range r.turnOrder {
			if t == id {
				r.turnOrder = append(r.turnOrder[:i], r.turnOrder[i+1:]...)
				break
			}
		}
		left := 0
		for _, q := range r.players {
			if q.InRound && !q.Finished {
				left++
			}
		}
		if left == 0 {
			r.phase = PhaseRoundOver
			r.turnID = ""
		}
	}
	r.broadcastLocked()
}

// ---- helpers ----

func (r *Room) player(id string) *Player {
	for _, p := range r.players {
		if p.ID == id {
			return p
		}
	}
	return nil
}

func (r *Room) uniqueName(name string) string {
	taken := func(n string) bool {
		for _, p := range r.players {
			if strings.EqualFold(p.Name, n) {
				return true
			}
		}
		return false
	}
	if !taken(name) {
		return name
	}
	for i := 2; ; i++ {
		n := fmt.Sprintf("%s %d", name, i)
		if !taken(n) {
			return n
		}
	}
}

// emit sends a lightweight event (used for sounds and toasts) to everyone.
func (r *Room) emit(kind, playerID, text string) {
	b := mustJSON(map[string]any{"type": "event", "kind": kind, "playerId": playerID, "text": text})
	for _, p := range r.players {
		if p.client != nil {
			p.client.send(b)
		}
	}
}

func (r *Room) broadcastLocked() {
	for _, p := range r.players {
		if p.client != nil {
			p.client.send(mustJSON(map[string]any{"type": "state", "room": r.viewFor(p)}))
		}
	}
}

func cleanText(s string, maxLen int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > maxLen {
		s = string([]rune(s)[:maxLen])
	}
	return s
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}
