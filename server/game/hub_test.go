package game

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func post(h *Hub, body, ip string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/rooms", strings.NewReader(body))
	req.RemoteAddr = ip + ":1234"
	w := httptest.NewRecorder()
	h.HandleCreate(w, req)
	return w
}

func TestCreateRoomNeedsPassword(t *testing.T) {
	h := NewHub(fakeSource{})
	h.Password = "hunter2"
	if w := post(h, `{}`, "1.1.1.1"); w.Code != http.StatusUnauthorized {
		t.Fatalf("no password: %d", w.Code)
	}
	if w := post(h, `{"password":"nope"}`, "1.1.1.1"); w.Code != http.StatusUnauthorized {
		t.Fatalf("wrong password: %d", w.Code)
	}
	w := post(h, `{"password":"hunter2"}`, "1.1.1.1")
	var out struct{ Code string }
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	if w.Code != http.StatusOK || h.Room(out.Code) == nil {
		t.Fatalf("right password: %d %s", w.Code, w.Body)
	}
	// Guessing is cut off after 10 wrong tries, even with the right one.
	for i := 0; i < 10; i++ {
		post(h, `{"password":"guess"}`, "2.2.2.2")
	}
	if w := post(h, `{"password":"hunter2"}`, "2.2.2.2"); w.Code != http.StatusTooManyRequests {
		t.Fatalf("after brute force: %d", w.Code)
	}
	if w := post(h, `{"password":"hunter2"}`, "3.3.3.3"); w.Code != http.StatusOK {
		t.Fatalf("other IP unaffected: %d", w.Code)
	}
}

func TestCreateRoomLimits(t *testing.T) {
	h := NewHub(fakeSource{})
	h.MaxRooms = 12
	for i := 0; i < 10; i++ {
		if w := post(h, ``, "1.1.1.1"); w.Code != http.StatusOK {
			t.Fatalf("room %d: %d", i, w.Code)
		}
	}
	if w := post(h, ``, "1.1.1.1"); w.Code != http.StatusTooManyRequests {
		t.Fatalf("11th room from one IP: %d", w.Code)
	}
	post(h, ``, "2.2.2.2")
	post(h, ``, "2.2.2.2")
	if w := post(h, ``, "3.3.3.3"); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("over MaxRooms: %d", w.Code)
	}
}

func TestRoomCodeScanningIsLimited(t *testing.T) {
	h := NewHub(fakeSource{})
	room, _ := h.CreateRoom()
	get := func(code string) int {
		req := httptest.NewRequest(http.MethodGet, "/api/rooms/"+code, nil)
		req.SetPathValue("code", code)
		req.RemoteAddr = "9.9.9.9:1"
		w := httptest.NewRecorder()
		h.HandleInfo(w, req)
		return w.Code
	}
	for i := 0; i < 20; i++ {
		get("ZZZZ")
	}
	if c := get(room.Code); c != http.StatusTooManyRequests {
		t.Fatalf("after 20 misses: %d", c)
	}
}

func TestClientIPIgnoresForwardedHeaderByDefault(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "5.5.5.5:80"
	req.Header.Set("X-Forwarded-For", "6.6.6.6")
	if clientIP(req, false) != "5.5.5.5" || clientIP(req, true) != "6.6.6.6" {
		t.Fatal("clientIP")
	}
}

func TestGenerateCooldown(t *testing.T) {
	r := newRoom("TEST", fakeSource{enabled: true})
	host, _ := join(t, r, "Host"), join(t, r, "Guest")
	do(t, r, host, map[string]any{"type": "choose_topic"})
	do(t, r, host, map[string]any{"type": "generate", "topic": "cats"})
	r.mu.Lock()
	r.phase = PhaseTopic // as if the host cancelled straight away
	r.mu.Unlock()
	if err := doErr(t, r, host, map[string]any{"type": "generate", "topic": "dogs"}); err == nil || !strings.Contains(err.Error(), "wait") {
		t.Fatalf("second generate right away: %v", err)
	}
}
