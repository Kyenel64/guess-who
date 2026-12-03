package game

import "guesswho/cards"

// CardView is what a client may see of a card. Aliases are left out: they
// only matter to the server's guess matcher.
type CardView struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	ImageURL    string `json:"imageUrl,omitempty"`
	ImagePage   string `json:"imagePage,omitempty"`
	ImageSource string `json:"imageSource,omitempty"`
	Emoji       string `json:"emoji,omitempty"`
	Fame        int    `json:"fame,omitempty"`
}

type PlayerView struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Connected bool      `json:"connected"`
	IsHost    bool      `json:"isHost"`
	InRound   bool      `json:"inRound"`
	Finished  bool      `json:"finished"`
	Place     int       `json:"place,omitempty"`
	Card      *CardView `json:"card"`
	// CardHidden is true when the player has a card this viewer may not
	// see (only ever their own).
	CardHidden bool `json:"cardHidden"`
}

type RoomView struct {
	Code         string       `json:"code"`
	Phase        Phase        `json:"phase"`
	YouID        string       `json:"youId"`
	HostID       string       `json:"hostId"`
	Players      []PlayerView `json:"players"`
	Topic        string       `json:"topic"`
	Difficulty   string       `json:"difficulty"`
	WithPreview  bool         `json:"withPreview"`
	Status       string       `json:"status"`
	AIEnabled    bool         `json:"aiEnabled"`
	Round        int          `json:"round"`
	TurnPlayerID string       `json:"turnPlayerId"`
	TurnNum      int          `json:"turnNum"`
	Log          []*LogEntry  `json:"log"`
	// Preview is the unassigned deck, sent only to the host during
	// host_preview.
	Preview    []CardView `json:"preview,omitempty"`
	DeckBusy   bool       `json:"deckBusy"`
	SpareCount int        `json:"spareCount"`
	MinPlayers int        `json:"minPlayers"`
}

func toView(c cards.Card) *CardView {
	return &CardView{ID: c.ID, Name: c.Name, Description: c.Description, ImageURL: c.ImageURL, ImagePage: c.ImagePage, ImageSource: c.ImageSource, Emoji: c.Emoji, Fame: c.Fame}
}

// canSee is the card-visibility rule. A player never sees their own card
// while they are still guessing; it is revealed once they finish or the
// round ends. Everyone sees every other card.
func (r *Room) canSee(viewer, owner *Player) bool {
	if r.phase == PhaseRoundOver {
		return true
	}
	if viewer.ID != owner.ID {
		return true
	}
	return owner.Finished
}

// viewFor builds the state for one player. Caller holds r.mu.
func (r *Room) viewFor(viewer *Player) RoomView {
	v := RoomView{
		Code:         r.Code,
		Phase:        r.phase,
		YouID:        viewer.ID,
		HostID:       r.hostID,
		Topic:        r.topic,
		Difficulty:   string(r.difficulty),
		WithPreview:  r.withPreview,
		Status:       r.status,
		AIEnabled:    r.source != nil && r.source.Enabled(),
		Round:        r.round,
		TurnPlayerID: r.turnID,
		TurnNum:      r.turnNum,
		Log:          r.log,
		DeckBusy:     r.deckBusy,
		MinPlayers:   MinPlayers,
	}
	if v.Log == nil {
		v.Log = []*LogEntry{}
	}
	for _, p := range r.players {
		pv := PlayerView{ID: p.ID, Name: p.Name, Connected: p.Connected, IsHost: p.ID == r.hostID, InRound: p.InRound, Finished: p.Finished, Place: p.Place}
		if p.InRound && p.CardID != "" && (r.phase == PhasePlaying || r.phase == PhaseRoundOver) {
			if r.canSee(viewer, p) {
				pv.Card = toView(r.cards[p.CardID])
			} else {
				pv.CardHidden = true
			}
		}
		v.Players = append(v.Players, pv)
	}
	if r.phase == PhaseHostPreview && viewer.ID == r.hostID && r.deck != nil {
		for _, c := range r.deck.Cards {
			v.Preview = append(v.Preview, *toView(c))
		}
		v.SpareCount = r.deck.SpareCount()
	}
	return v
}
