package game

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// Hub owns all rooms (in memory).
type Hub struct {
	source DeckSource

	mu    sync.Mutex
	rooms map[string]*Room

	// CheckOrigin is passed to the WebSocket upgrader; nil means
	// same-origin only (gorilla's default).
	CheckOrigin func(r *http.Request) bool

	// Password, when set, is required to create a room. Joining an
	// existing room only needs its code.
	Password string
	// MaxRooms caps how many rooms exist at once (0 = unlimited).
	MaxRooms int
	// TrustProxy reads the client IP from X-Forwarded-For.
	TrustProxy bool
	// OnRoomClosed is called after an abandoned room is deleted.
	OnRoomClosed func(code string)

	creates     *rateLimiter // room creations per IP
	badPassword *rateLimiter // wrong passwords per IP
	misses      *rateLimiter // lookups of rooms that don't exist, per IP
}

var errServerFull = errors.New("the server has too many rooms open right now; try again later")

func NewHub(src DeckSource) *Hub {
	return &Hub{
		source:      src,
		rooms:       map[string]*Room{},
		creates:     newRateLimiter(10, time.Hour),
		badPassword: newRateLimiter(10, 15*time.Minute),
		// Room codes are short, so guessing them is limited instead.
		misses: newRateLimiter(20, 10*time.Minute),
	}
}

// Room codes avoid letters that are easy to confuse when read aloud.
const codeAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ"

func (h *Hub) CreateRoom() (*Room, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.MaxRooms > 0 && len(h.rooms) >= h.MaxRooms {
		return nil, errServerFull
	}
	for {
		b := make([]byte, 4)
		_, _ = rand.Read(b)
		for i := range b {
			b[i] = codeAlphabet[int(b[i])%len(codeAlphabet)]
		}
		code := string(b)
		if _, taken := h.rooms[code]; !taken {
			r := newRoom(code, h.source)
			h.rooms[code] = r
			return r, nil
		}
	}
}

func (h *Hub) Room(code string) *Room {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.rooms[strings.ToUpper(strings.TrimSpace(code))]
}

// Run does housekeeping until ctx ends: host hand-off and deleting rooms
// nobody has been connected to for a while.
func (h *Hub) Run(ctx context.Context) {
	t := time.NewTicker(10 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			h.mu.Lock()
			rooms := make([]*Room, 0, len(h.rooms))
			for _, r := range h.rooms {
				rooms = append(rooms, r)
			}
			h.mu.Unlock()
			for _, r := range rooms {
				if r.Tick(now, 30*time.Minute) {
					h.mu.Lock()
					delete(h.rooms, r.Code)
					h.mu.Unlock()
					r.mu.Lock()
					r.resetRound()
					r.mu.Unlock()
					if h.OnRoomClosed != nil {
						h.OnRoomClosed(r.Code)
					}
				}
			}
		}
	}
}

// ---- HTTP ----

// HandleConfig tells the client whether creating a room needs a password.
func (h *Hub) HandleConfig(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]any{"passwordRequired": h.Password != ""})
}

// HandleCreate serves POST /api/rooms with body {"password": "..."}.
func (h *Hub) HandleCreate(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r, h.TrustProxy)
	if h.Password != "" {
		if h.badPassword.blocked(ip) {
			httpError(w, http.StatusTooManyRequests, "Too many wrong passwords. Try again in a few minutes.")
			return
		}
		var body struct {
			Password string `json:"password"`
		}
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body)
		if !passwordOK(body.Password, h.Password) {
			h.badPassword.record(ip)
			httpError(w, http.StatusUnauthorized, "Wrong room password.")
			return
		}
	}
	if !h.creates.allow(ip) {
		httpError(w, http.StatusTooManyRequests, "You've created a lot of rooms. Try again later.")
		return
	}
	room, err := h.CreateRoom()
	if err != nil {
		httpError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	writeJSON(w, map[string]any{"code": room.Code})
}

// lookup finds a room, counting misses per IP so codes can't be scanned.
// ok is false when the caller is temporarily blocked.
func (h *Hub) lookup(r *http.Request, code string) (room *Room, ok bool) {
	ip := clientIP(r, h.TrustProxy)
	if h.misses.blocked(ip) {
		return nil, false
	}
	room = h.Room(code)
	if room == nil {
		h.misses.record(ip)
	}
	return room, true
}

func (h *Hub) HandleInfo(w http.ResponseWriter, r *http.Request) {
	room, ok := h.lookup(r, r.PathValue("code"))
	if !ok {
		httpError(w, http.StatusTooManyRequests, "Too many attempts. Try again in a few minutes.")
		return
	}
	if room == nil {
		w.WriteHeader(http.StatusNotFound)
		writeJSON(w, map[string]any{"exists": false})
		return
	}
	room.mu.Lock()
	n, phase := len(room.players), room.phase
	room.mu.Unlock()
	writeJSON(w, map[string]any{"exists": true, "code": room.Code, "players": n, "phase": phase})
}

func httpError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": msg})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// ---- WebSocket ----

const (
	writeWait      = 10 * time.Second
	pongWait       = 60 * time.Second
	pingPeriod     = 25 * time.Second
	maxMessageSize = 8 << 10
)

// Client is one WebSocket connection.
type Client struct {
	conn      *websocket.Conn
	out       chan []byte
	closeOnce sync.Once
	done      chan struct{}
}

func newClient(conn *websocket.Conn) *Client {
	return &Client{conn: conn, out: make(chan []byte, 64), done: make(chan struct{})}
}

// send queues a message; a client too slow to keep up is dropped (it will
// reconnect and get a fresh state).
func (c *Client) send(b []byte) {
	select {
	case <-c.done:
	case c.out <- b:
	default:
		c.Close()
	}
}

func (c *Client) Close() {
	c.closeOnce.Do(func() {
		close(c.done)
	})
}

func (c *Client) writePump() {
	t := time.NewTicker(pingPeriod)
	defer func() {
		t.Stop()
		_ = c.conn.Close()
	}()
	for {
		select {
		case <-c.done:
			// Flush what's queued (e.g. a "kicked" notice) then close.
			for {
				select {
				case b := <-c.out:
					_ = c.conn.SetWriteDeadline(time.Now().Add(writeWait))
					_ = c.conn.WriteMessage(websocket.TextMessage, b)
				default:
					_ = c.conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(time.Second))
					return
				}
			}
		case b := <-c.out:
			_ = c.conn.SetWriteDeadline(time.Now().Add(writeWait))
			if err := c.conn.WriteMessage(websocket.TextMessage, b); err != nil {
				c.Close()
				return
			}
		case <-t.C:
			_ = c.conn.SetWriteDeadline(time.Now().Add(writeWait))
			if err := c.conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				c.Close()
				return
			}
		}
	}
}

func (c *Client) sendError(msg string) {
	c.send(mustJSON(map[string]any{"type": "error", "message": msg}))
}

// HandleWS serves /ws?room=CODE. The first message must be
// {"type":"join","name":"...","token":"..."}.
func (h *Hub) HandleWS(w http.ResponseWriter, r *http.Request) {
	up := websocket.Upgrader{ReadBufferSize: 1024, WriteBufferSize: 4096, CheckOrigin: h.CheckOrigin}
	conn, err := up.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	c := newClient(conn)
	go c.writePump()
	defer c.Close()

	conn.SetReadLimit(maxMessageSize)
	_ = conn.SetReadDeadline(time.Now().Add(pongWait))
	conn.SetPongHandler(func(string) error { return conn.SetReadDeadline(time.Now().Add(pongWait)) })

	room, ok := h.lookup(r, r.URL.Query().Get("room"))
	if !ok {
		c.send(mustJSON(map[string]any{"type": "error", "message": "Too many attempts. Try again in a few minutes.", "fatal": true}))
		return
	}
	if room == nil {
		c.send(mustJSON(map[string]any{"type": "error", "message": "Room not found", "fatal": true}))
		return
	}

	var player *Player
	for player == nil {
		_, data, err := conn.ReadMessage()
		if err != nil {
			return
		}
		var m struct{ Type, Name, Token string }
		if json.Unmarshal(data, &m) != nil || m.Type != "join" {
			c.sendError("join first")
			continue
		}
		p, err := room.Join(c, m.Name, m.Token)
		if err != nil {
			c.send(mustJSON(map[string]any{"type": "error", "message": err.Error(), "joinFailed": true}))
			continue
		}
		player = p
	}
	defer room.Disconnect(c, player.ID)

	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			return
		}
		select {
		case <-c.done:
			return // replaced by a newer connection, or kicked
		default:
		}
		_ = conn.SetReadDeadline(time.Now().Add(pongWait))
		if err := room.Handle(player.ID, data); err != nil {
			c.sendError(err.Error())
		}
	}
}

func init() {
	log.SetFlags(log.LstdFlags | log.Lmsgprefix)
}
