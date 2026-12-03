// Command bots joins sample players to a room for local testing. Each bot
// passes when its turn comes. Ctrl+C removes them from the room.
//
//	go run ./cmd/bots -room ABCD -n 3
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

var names = []string{"Ada", "Bo", "Cy", "Dee", "Eli", "Fay", "Gus", "Hal", "Ivy", "Jo", "Kai"}

func main() {
	room := flag.String("room", "", "room code (required)")
	n := flag.Int("n", 3, "number of bots")
	server := flag.String("url", "http://localhost:8080", "game server URL")
	delay := flag.Duration("delay", 2*time.Second, "how long a bot waits before passing its turn")
	flag.Parse()
	if *room == "" || *n < 1 || *n > len(names) {
		fmt.Fprintf(os.Stderr, "usage: go run ./cmd/bots -room CODE [-n 1-%d] [-url %s]\n", len(names), *server)
		os.Exit(2)
	}
	base, err := url.Parse(*server)
	if err != nil {
		log.Fatal(err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	var wg sync.WaitGroup
	for i := range *n {
		wg.Go(func() {
			if err := run(ctx, base, strings.ToUpper(*room), names[i]+" (bot)", *delay); err != nil {
				log.Printf("%s: %v", names[i], err)
			}
		})
	}
	wg.Wait()
}

type state struct {
	Phase        string `json:"phase"`
	YouID        string `json:"youId"`
	TurnPlayerID string `json:"turnPlayerId"`
	TurnNum      int    `json:"turnNum"`
}

func run(ctx context.Context, base *url.URL, room, name string, delay time.Duration) error {
	ws := *base
	ws.Scheme = map[string]string{"https": "wss"}[base.Scheme]
	if ws.Scheme == "" {
		ws.Scheme = "ws"
	}
	ws.Path = "/ws"
	ws.RawQuery = url.Values{"room": {room}}.Encode()
	header := map[string][]string{"Origin": {base.Scheme + "://" + base.Host}}
	conn, _, err := websocket.DefaultDialer.DialContext(ctx, ws.String(), header)
	if err != nil {
		return err
	}
	defer conn.Close()

	var mu sync.Mutex
	send := func(v any) {
		mu.Lock()
		defer mu.Unlock()
		_ = conn.WriteJSON(v)
	}
	send(map[string]any{"type": "join", "name": name})

	go func() {
		<-ctx.Done()
		send(map[string]any{"type": "leave"})
		time.Sleep(200 * time.Millisecond)
		conn.Close()
	}()

	passedTurn := -1
	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		var msg struct {
			Type    string `json:"type"`
			Message string `json:"message"`
			Fatal   bool   `json:"fatal"`
			Room    state  `json:"room"`
		}
		if json.Unmarshal(data, &msg) != nil {
			continue
		}
		switch msg.Type {
		case "joined":
			log.Printf("%s joined %s", name, room)
		case "kicked":
			return fmt.Errorf("removed from the room")
		case "error":
			if msg.Fatal {
				return fmt.Errorf("%s", msg.Message)
			}
			log.Printf("%s: %s", name, msg.Message)
		case "state":
			s := msg.Room
			if s.Phase == "playing" && s.TurnPlayerID == s.YouID && s.TurnNum != passedTurn {
				passedTurn = s.TurnNum
				go func() {
					select {
					case <-ctx.Done():
					case <-time.After(delay):
						send(map[string]any{"type": "end_turn"})
					}
				}()
			}
		}
	}
}
