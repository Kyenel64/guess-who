package cards

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestBudgetLimits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.json")
	b, err := NewBudget(path, 5, 3)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)
	b.now = func() time.Time { return now }

	for i := 0; i < 3; i++ {
		if err := b.Take("AAAA"); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.Take("AAAA"); !errors.Is(err, ErrRoomLimit) {
		t.Fatalf("4th call in a room: %v", err)
	}
	// Another room still works, until the daily cap.
	if b.Take("BBBB") != nil || b.Take("BBBB") != nil {
		t.Fatal("second room should have budget")
	}
	if err := b.Take("CCCC"); !errors.Is(err, ErrDailyLimit) {
		t.Fatalf("6th call of the day: %v", err)
	}

	// The daily count survives a restart.
	b2, err := NewBudget(path, 5, 3)
	if err != nil {
		t.Fatal(err)
	}
	b2.now = b.now
	if used, _ := b2.Today(); used != 5 {
		t.Fatalf("reloaded count = %d", used)
	}

	// An hour later the room limit has reset; the next day the daily one has.
	now = now.Add(61 * time.Minute)
	if err := b.Take("AAAA"); !errors.Is(err, ErrDailyLimit) {
		t.Fatalf("still over the daily cap: %v", err)
	}
	now = now.Add(24 * time.Hour)
	if err := b.Take("AAAA"); err != nil {
		t.Fatalf("new day: %v", err)
	}
}

func TestLimitedLLMChargesTheRoom(t *testing.T) {
	b, _ := NewBudget("", 0, 1)
	llm := LimitedLLM{Inner: &fakeLLM{pool: []Candidate{{Name: "X", Fame: 5}}}, Budget: b}
	ctx := WithRoom(context.Background(), "ROOM")
	if _, err := llm.Candidates(ctx, "t", 1, Easy, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := llm.Candidates(ctx, "t", 1, Easy, nil); !errors.Is(err, ErrRoomLimit) {
		t.Fatalf("second call: %v", err)
	}
	// A verifier over budget errors, which the pipeline treats as "keep the image".
	v := LimitedVerifier{Inner: fakeVerifier{}, Budget: b}
	if _, err := v.Verify(ctx, Image{}, Candidate{}); err == nil {
		t.Fatal("verifier should be refused")
	}
}
