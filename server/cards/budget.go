package cards

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Budget caps how many Claude calls the server makes: a daily total across
// all rooms (saved to disk so restarts don't reset it) and an hourly limit
// per room. Every call counts, including the vision check and calls whose
// result was later cancelled, since those are still billed.
type Budget struct {
	DailyLimit int // 0 = unlimited
	RoomHourly int // 0 = unlimited

	mu       sync.Mutex
	path     string
	day      string
	dayCalls int
	rooms    map[string][]time.Time
	now      func() time.Time
}

var (
	ErrDailyLimit = errors.New("the server's daily AI limit is used up; the test deck and saved topics still work")
	ErrRoomLimit  = errors.New("this room has hit its hourly AI limit; try again later, reuse a topic, or use the test deck")
)

type usageFile struct {
	Day   string `json:"day"`
	Calls int    `json:"calls"`
}

// NewBudget loads today's count from path (empty path: memory only).
func NewBudget(path string, daily, roomHourly int) (*Budget, error) {
	b := &Budget{DailyLimit: daily, RoomHourly: roomHourly, path: path, rooms: map[string][]time.Time{}, now: time.Now}
	if path == "" {
		return b, nil
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return b, nil
	}
	if err != nil {
		return nil, err
	}
	var u usageFile
	if err := json.Unmarshal(data, &u); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	b.day, b.dayCalls = u.Day, u.Calls
	return b, nil
}

// Take reserves one call for room, or returns why it can't.
func (b *Budget) Take(room string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	if today := now.UTC().Format("2006-01-02"); today != b.day {
		b.day, b.dayCalls = today, 0
	}
	if b.DailyLimit > 0 && b.dayCalls >= b.DailyLimit {
		return ErrDailyLimit
	}
	recent := b.rooms[room][:0]
	for _, t := range b.rooms[room] {
		if now.Sub(t) < time.Hour {
			recent = append(recent, t)
		}
	}
	if b.RoomHourly > 0 && len(recent) >= b.RoomHourly {
		b.rooms[room] = recent
		return ErrRoomLimit
	}
	b.rooms[room] = append(recent, now)
	b.dayCalls++
	b.saveLocked()
	return nil
}

// Today reports calls made today and the daily limit.
func (b *Budget) Today() (calls, limit int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.now().UTC().Format("2006-01-02") != b.day {
		return 0, b.DailyLimit
	}
	return b.dayCalls, b.DailyLimit
}

// ForgetRoom drops a deleted room's history.
func (b *Budget) ForgetRoom(room string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.rooms, room)
}

func (b *Budget) saveLocked() {
	if b.path == "" {
		return
	}
	data, _ := json.Marshal(usageFile{Day: b.day, Calls: b.dayCalls})
	_ = os.MkdirAll(filepath.Dir(b.path), 0o755)
	tmp := b.path + ".tmp"
	if os.WriteFile(tmp, data, 0o644) == nil {
		_ = os.Rename(tmp, b.path)
	}
}

type roomKey struct{}

// WithRoom tags ctx with the room an AI call is made for.
func WithRoom(ctx context.Context, room string) context.Context {
	return context.WithValue(ctx, roomKey{}, room)
}

func roomFrom(ctx context.Context) string {
	s, _ := ctx.Value(roomKey{}).(string)
	return s
}

// LimitedLLM charges each candidate call to the budget.
type LimitedLLM struct {
	Inner  CandidateGenerator
	Budget *Budget
}

func (l LimitedLLM) Candidates(ctx context.Context, topic string, n int, d Difficulty, exclude []string) ([]Candidate, error) {
	if err := l.Budget.Take(roomFrom(ctx)); err != nil {
		return nil, err
	}
	return l.Inner.Candidates(ctx, topic, n, d, exclude)
}

// LimitedVerifier charges each vision check to the budget. When the budget
// is used up the check errors, and the pipeline keeps the image unchecked.
type LimitedVerifier struct {
	Inner  ImageVerifier
	Budget *Budget
}

func (l LimitedVerifier) Verify(ctx context.Context, img Image, c Candidate) (bool, error) {
	if err := l.Budget.Take(roomFrom(ctx)); err != nil {
		return false, err
	}
	return l.Inner.Verify(ctx, img, c)
}
