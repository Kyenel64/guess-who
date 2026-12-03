package cards

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go/v2/option"
)

// TestClaudeRequestShape checks what we send to the Messages API and that we
// parse the structured-output reply, without a real API key.
func TestClaudeRequestShape(t *testing.T) {
	var body map[string]any
	var beta string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &body)
		beta = r.Header.Get("anthropic-beta")
		w.Header().Set("Content-Type", "application/json")
		out, _ := json.Marshal(map[string]any{"candidates": []map[string]any{
			{"name": "Pikachu", "short_description": "Electric mouse", "image_search_query": "Pikachu Pokemon", "fame": 9, "aliases": []string{}, "fandom_wiki": "pokemon"},
		}})
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "msg_1", "type": "message", "role": "assistant", "model": "claude-sonnet-5-5",
			"stop_reason": "end_turn",
			"content":     []map[string]any{{"type": "text", "text": string(out)}},
			"usage":       map[string]any{"input_tokens": 1, "output_tokens": 1},
		})
	}))
	defer srv.Close()

	c := NewClaude("test-key", "", option.WithBaseURL(srv.URL), option.WithMaxRetries(0))
	got, err := c.Candidates(context.Background(), "Pokemon", 6, Easy, []string{"Eevee"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Name != "Pikachu" || got[0].Fame != 5 || got[0].FandomWiki != "pokemon" {
		t.Fatalf("parsed %+v", got)
	}
	if body["model"] != DefaultModel || body["fallbacks"] != "default" {
		t.Errorf("model/fallbacks: %v %v", body["model"], body["fallbacks"])
	}
	oc, _ := body["output_config"].(map[string]any)
	format, _ := oc["format"].(map[string]any)
	if format["type"] != "json_schema" || format["schema"] == nil {
		t.Errorf("output_config = %v", oc)
	}
	if !strings.Contains(beta, "server-side-fallback") {
		t.Errorf("anthropic-beta = %q", beta)
	}
	msg, _ := json.Marshal(body["messages"])
	if !strings.Contains(string(msg), "Eevee") {
		t.Error("exclusions not sent")
	}
}

func TestHaikuSkipsServerSideFallback(t *testing.T) {
	var body map[string]any
	var beta string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &body)
		beta = r.Header.Get("anthropic-beta")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "msg_1", "type": "message", "role": "assistant", "model": "claude-haiku-5-5",
			"stop_reason": "end_turn",
			"content":     []map[string]any{{"type": "text", "text": `{"candidates":[]}`}},
			"usage":       map[string]any{"input_tokens": 1, "output_tokens": 1},
		})
	}))
	defer srv.Close()

	c := NewClaude("test-key", "claude-haiku-5-5", option.WithBaseURL(srv.URL), option.WithMaxRetries(0))
	if _, err := c.Candidates(context.Background(), "Pokemon", 2, Easy, nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := body["fallbacks"]; ok || strings.Contains(beta, "server-side-fallback") {
		t.Errorf("fallback sent for Haiku: fallbacks=%v beta=%q", body["fallbacks"], beta)
	}
}
