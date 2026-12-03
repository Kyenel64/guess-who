package game

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"guesswho/cards"
)

// fakeSource serves the test deck and counts rerolls.
type fakeSource struct{ enabled bool }

func (f fakeSource) Enabled() bool { return f.enabled }
func (fakeSource) Generate(ctx context.Context, req cards.Request, progress func(string)) (*cards.Deck, error) {
	progress("working")
	return cards.TestDeck(req.Count), nil
}
func (fakeSource) Reroll(ctx context.Context, d *cards.Deck) (cards.Card, error) {
	return cards.Card{ID: cards.NewID(), Name: "Rerolled Thing"}, nil
}
func (fakeSource) Custom(ctx context.Context, name string) (cards.Card, error) {
	return cards.Card{ID: cards.NewID(), Name: name}, nil
}

type tc struct {
	c    *Client
	id   string
	tok  string
	seen []string // every raw message received
}

func (t *tc) drain() {
	for {
		select {
		case b := <-t.c.out:
			t.seen = append(t.seen, string(b))
			var m struct{ Type, PlayerID, Token string }
			_ = json.Unmarshal(b, &m)
			if m.Type == "joined" {
				t.id, t.tok = m.PlayerID, m.Token
			}
		default:
			return
		}
	}
}

func (t *tc) state(tb testing.TB) RoomView {
	tb.Helper()
	t.drain()
	for i := len(t.seen) - 1; i >= 0; i-- {
		var m struct {
			Type string
			Room RoomView
		}
		_ = json.Unmarshal([]byte(t.seen[i]), &m)
		if m.Type == "state" {
			return m.Room
		}
	}
	tb.Fatal("no state received")
	return RoomView{}
}

func join(t *testing.T, r *Room, name string) *tc {
	t.Helper()
	x := &tc{c: newClient(nil)}
	x.c.out = make(chan []byte, 1024)
	if _, err := r.Join(x.c, name, ""); err != nil {
		t.Fatal(err)
	}
	x.drain()
	return x
}

func do(t *testing.T, r *Room, who *tc, msg map[string]any) {
	t.Helper()
	b, _ := json.Marshal(msg)
	if err := r.Handle(who.id, b); err != nil {
		t.Fatalf("%v: %v", msg, err)
	}
}

func doErr(t *testing.T, r *Room, who *tc, msg map[string]any) error {
	t.Helper()
	b, _ := json.Marshal(msg)
	return r.Handle(who.id, b)
}

func startTestRound(t *testing.T, names ...string) (*Room, []*tc) {
	t.Helper()
	r := newRoom("TEST", fakeSource{})
	var ps []*tc
	for _, n := range names {
		ps = append(ps, join(t, r, n))
	}
	do(t, r, ps[0], map[string]any{"type": "choose_topic"})
	do(t, r, ps[0], map[string]any{"type": "test_deck", "preview": false})
	return r, ps
}

func cardOf(r *Room, id string) cards.Card {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cards[r.player(id).CardID]
}

func byID(t *tc, ps []*tc, id string) *tc {
	for _, p := range ps {
		if p.id == id {
			return p
		}
	}
	return nil
}

func TestOwnCardNeverSent(t *testing.T) {
	r, ps := startTestRound(t, "Ann", "Bo", "Cy")
	for _, p := range ps {
		v := p.state(t)
		if v.Phase != PhasePlaying {
			t.Fatalf("phase = %s", v.Phase)
		}
		for _, pv := range v.Players {
			if pv.ID == p.id {
				if pv.Card != nil || !pv.CardHidden {
					t.Errorf("%s can see own card", pv.Name)
				}
			} else if pv.Card == nil || pv.Card.Name != cardOf(r, pv.ID).Name {
				t.Errorf("%s can't see %s's card", p.id, pv.Name)
			}
		}
		// Strong check: the own card's name and ID appear in no message at all.
		own := cardOf(r, p.id)
		for _, raw := range p.seen {
			if strings.Contains(raw, `"`+own.Name+`"`) || strings.Contains(raw, own.ID) {
				t.Fatalf("own card leaked to player in %s", raw)
			}
		}
	}
}

func TestHostPreviewOnlyToHost(t *testing.T) {
	r := newRoom("TEST", fakeSource{})
	host, other := join(t, r, "Host"), join(t, r, "Guest")
	do(t, r, host, map[string]any{"type": "choose_topic"})
	do(t, r, host, map[string]any{"type": "test_deck", "preview": true})
	hv, ov := host.state(t), other.state(t)
	if hv.Phase != PhaseHostPreview || len(hv.Preview) != 2 {
		t.Fatalf("host view: phase %s, %d preview cards", hv.Phase, len(hv.Preview))
	}
	if len(ov.Preview) != 0 {
		t.Fatal("guest received the preview deck")
	}
	if err := doErr(t, r, other, map[string]any{"type": "reroll", "index": 0}); err == nil {
		t.Fatal("guest could reroll")
	}
	do(t, r, host, map[string]any{"type": "reroll", "index": 1})
	if got := host.state(t).Preview[1].Name; got != "Rerolled Thing" {
		t.Fatalf("reroll gave %q", got)
	}
	do(t, r, host, map[string]any{"type": "replace_card", "index": 0, "name": "Grace Hopper"})
	do(t, r, host, map[string]any{"type": "start_round"})
	if host.state(t).Phase != PhasePlaying {
		t.Fatal("round didn't start")
	}
	names := map[string]bool{}
	for _, id := range []string{host.id, other.id} {
		names[cardOf(r, id).Name] = true
	}
	if !names["Grace Hopper"] || !names["Rerolled Thing"] {
		t.Fatalf("dealt %v", names)
	}
}

func TestTurnsAndGuesses(t *testing.T) {
	r, ps := startTestRound(t, "Ann", "Bo", "Cy")
	turn := func() *tc { return byID(nil, ps, ps[0].state(t).TurnPlayerID) }

	// Questions happen on voice chat; the app has no ask/answer messages.
	a := turn()
	if doErr(t, r, a, map[string]any{"type": "ask", "text": "Am I a mammal?"}) == nil {
		t.Fatal("ask should no longer exist")
	}
	// Only the turn player can guess.
	for _, p := range ps {
		if p != a && doErr(t, r, p, map[string]any{"type": "guess", "text": "Lion"}) == nil {
			t.Fatal("guessed out of turn")
		}
	}
	// Ending the turn (after asking out loud) passes it on.
	do(t, r, a, map[string]any{"type": "end_turn"})

	// Wrong guess passes the turn; the card stays hidden.
	b := turn()
	if b == a {
		t.Fatal("turn didn't advance")
	}
	do(t, r, b, map[string]any{"type": "guess", "text": "definitely not this"})
	if turn() == b {
		t.Fatal("turn didn't advance after wrong guess")
	}
	// Another player accepts it anyway ("close enough").
	wrong := b.state(t).Log[0]
	if doErr(t, r, b, map[string]any{"type": "accept_guess", "entryId": wrong.ID}) == nil {
		t.Fatal("player accepted own guess")
	}
	do(t, r, a, map[string]any{"type": "accept_guess", "entryId": wrong.ID})
	for _, pv := range b.state(t).Players {
		if pv.ID == b.id && (pv.Card == nil || !pv.Finished || pv.Place != 1) {
			t.Fatal("accepted player should be finished and see their card")
		}
	}

	// Remaining players guess correctly; finished players leave the order.
	for i := 0; i < 2; i++ {
		p := turn()
		if p == b {
			t.Fatal("finished player got a turn")
		}
		do(t, r, p, map[string]any{"type": "guess", "text": "the " + strings.ToUpper(cardOf(r, p.id).Name) + "!"})
	}
	v := ps[0].state(t)
	if v.Phase != PhaseRoundOver {
		t.Fatalf("phase = %s", v.Phase)
	}
	for _, pv := range v.Players {
		if pv.Card == nil {
			t.Fatal("cards not revealed at round over")
		}
	}
	// Next round goes back to topic selection with everything reset.
	do(t, r, ps[0], map[string]any{"type": "next_round"})
	if v := ps[1].state(t); v.Phase != PhaseTopic || len(v.Log) != 0 || v.Players[0].Card != nil {
		t.Fatalf("next round not reset: %+v", v)
	}
}

func TestReconnectWithToken(t *testing.T) {
	r, ps := startTestRound(t, "Ann", "Bo")
	ann := ps[0]
	r.Disconnect(ann.c, ann.id)
	if ps[1].state(t).Players[0].Connected {
		t.Fatal("still connected")
	}
	again := &tc{c: newClient(nil)}
	again.c.out = make(chan []byte, 1024)
	if _, err := r.Join(again.c, "", ann.tok); err != nil {
		t.Fatal(err)
	}
	v := again.state(t)
	if v.YouID != ann.id || len(v.Players) != 2 || !v.Players[0].Connected || !v.Players[0].CardHidden {
		t.Fatalf("bad reconnect view: %+v", v)
	}
}

func TestLateJoinerIsSpectatorAndSeesAll(t *testing.T) {
	r, _ := startTestRound(t, "Ann", "Bo")
	late := join(t, r, "Late")
	v := late.state(t)
	for _, pv := range v.Players {
		if pv.ID == late.id {
			if pv.InRound || pv.CardHidden {
				t.Fatal("late joiner should be a card-less spectator")
			}
		} else if pv.Card == nil {
			t.Fatal("spectator should see players' cards")
		}
	}
}

func TestLeaveOnTurnPassesTurn(t *testing.T) {
	r, ps := startTestRound(t, "Ann", "Bo", "Cy")
	cur := byID(nil, ps, ps[0].state(t).TurnPlayerID)
	do(t, r, cur, map[string]any{"type": "leave"})
	var other *tc
	for _, p := range ps {
		if p != cur {
			other = p
		}
	}
	v := other.state(t)
	if v.TurnPlayerID == cur.id || v.TurnPlayerID == "" || len(v.Players) != 2 {
		t.Fatalf("turn not passed: %+v", v)
	}
}

func TestGuessMatches(t *testing.T) {
	c := cards.Card{Name: "Albert Einstein", Aliases: []string{"Einstein"}}
	for _, g := range []string{"albert einstein", "Albert Einstien", "EINSTEIN", "einstien"} {
		if !GuessMatches(g, c) {
			t.Errorf("%q should match", g)
		}
	}
	for _, g := range []string{"Albert", "Newton", ""} {
		if GuessMatches(g, c) {
			t.Errorf("%q should not match", g)
		}
	}
	if !GuessMatches("Pokemon", cards.Card{Name: "Pokémon"}) || !GuessMatches("beatles", cards.Card{Name: "The Beatles"}) {
		t.Error("accent/article handling")
	}
	if !GuessMatches("Mercury", cards.Card{Name: "Mercury (planet)"}) {
		t.Error("parenthetical should be ignored")
	}
	if GuessMatches("Cat", cards.Card{Name: "Bat"}) {
		t.Error("short names need an exact match")
	}
}
