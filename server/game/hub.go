package game

import (
	"context"
	"crypto/rand"
	"encoding/json"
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
}

func NewHub(src DeckSource) *Hub {
	return &Hub{source: src, rooms: map[string]*Room{}}
}

// Room codes avoid letters that are easy to confuse when read aloud.
const codeAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ"

func (h *Hub) CreateRoom() *Room {
	h.mu.Lock()
	defer h.mu.Unlock()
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
			return r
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
				}
			}
		}
	}
}

// ---- HTTP ----

func (h *Hub) HandleCreate(w http.ResponseWriter, r *http.Request) {
	room := h.CreateRoom()
	writeJSON(w, map[string]any{"code": room.Code})
}

func (h *Hub) HandleInfo(w http.ResponseWriter, r *http.Request) {
	room := h.Room(r.PathValue("code"))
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

	room := h.Room(r.URL.Query().Get("room"))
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
