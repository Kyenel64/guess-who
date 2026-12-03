package cards

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

type fakeLLM struct {
	calls atomic.Int32
	pool  []Candidate
}

func (f *fakeLLM) Candidates(ctx context.Context, topic string, n int, d Difficulty, exclude []string) ([]Candidate, error) {
	f.calls.Add(1)
	ex := map[string]bool{}
	for _, e := range exclude {
		ex[Normalize(e)] = true
	}
	var out []Candidate
	for _, c := range f.pool {
		if !ex[Normalize(c.Name)] && len(out) < n {
			out = append(out, c)
		}
	}
	return out, nil
}

// fakeWiki is a tiny MediaWiki API: pages maps title -> thumbnail URL
// ("" = page exists without image). files maps title -> file images.
func fakeWiki(t *testing.T, source string, pages map[string]string, files map[string][]string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Header.Get("User-Agent") == "" {
			t.Error("missing User-Agent")
		}
		var out []map[string]any
		page := func(title string) map[string]any {
			thumb, ok := pages[title]
			if !ok {
				return map[string]any{"title": title, "missing": true}
			}
			p := map[string]any{"title": title, "index": 1, "fullurl": source + "/wiki/" + title}
			if thumb != "" {
				p["thumbnail"] = map[string]any{"source": thumb, "width": 640}
			}
			return p
		}
		switch {
		case q.Get("generator") == "images":
			for _, f := range files[q.Get("titles")] {
				out = append(out, map[string]any{"title": "File:" + f, "imageinfo": []map[string]any{{"url": "https://img.test/" + f, "thumburl": "https://img.test/t/" + f, "width": 800, "height": 600, "mime": "image/png"}}})
			}
		case q.Get("generator") == "search":
			s := strings.ToLower(q.Get("gsrsearch"))
			for title := range pages {
				if strings.Contains(s, strings.ToLower(title)) || strings.Contains(strings.ToLower(title), s) {
					out = append(out, page(title))
				}
			}
		default:
			out = append(out, page(q.Get("titles")))
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"query": map[string]any{"pages": out}})
	}))
}

type fakeVerifier struct{ reject map[string]bool }

func (f fakeVerifier) Verify(ctx context.Context, img Image, c Candidate) (bool, error) {
	return !f.reject[img.URL], nil
}

func TestPipelineSourcesFallbacksAndCache(t *testing.T) {
	wiki := fakeWiki(t, "wikipedia", map[string]string{
		"Mario":      "https://wp.test/mario.jpg",
		"Link":       "https://wp.test/link.jpg",
		"Samus Aran": "https://wp.test/samus.jpg",
		"Toad":       "", // page exists but no image -> next source
		"Kirby":      "https://wp.test/kirby.jpg",
	}, nil)
	defer wiki.Close()
	fandom := fakeWiki(t, "fandom", map[string]string{
		"Toad":          "https://fandom.test/toad.png",
		"Diamond Sword": "", // no page image -> largest file on page
	}, map[string][]string{"Diamond Sword": {"Diamond_Sword_icon.png", "Diamond_Sword_render.png"}})
	defer fandom.Close()

	llm := &fakeLLM{pool: []Candidate{
		{Name: "Mario", Fame: 5, ImageSearchQuery: "Mario Nintendo"},
		{Name: "mario", Fame: 5}, // duplicate
		{Name: "Link", Fame: 5},
		{Name: "Toad", Fame: 4, FandomWiki: "mario"},
		{Name: "Diamond Sword", Fame: 4, FandomWiki: "minecraft"},
		{Name: "Samus Aran", Fame: 2},
		{Name: "Nobody Knows", Fame: 4},
		{Name: "Kirby", Fame: 5},
	}}
	cache, _ := OpenCache(filepath.Join(t.TempDir(), "cache.json"))
	p := &Pipeline{
		LLM: llm,
		Finders: []ImageFinder{
			WikipediaFinder{API: wiki.URL},
			FandomFinder{APIFor: func(string) string { return fandom.URL }},
		},
		Verifier:   fakeVerifier{reject: map[string]bool{"https://wp.test/kirby.jpg": true}},
		VisionMode: VisionAll,
		Cache:      cache,
	}
	deck, err := p.Generate(context.Background(), Request{Topic: "Video game stuff", Count: 4, Difficulty: Easy}, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, c := range deck.Cards {
		got[c.Name] = c.ImageURL
	}
	want := map[string]string{
		"Mario":         "https://wp.test/mario.jpg",
		"Link":          "https://wp.test/link.jpg",
		"Toad":          "https://fandom.test/toad.png",
		"Diamond Sword": "https://img.test/t/Diamond_Sword_render.png",
	}
	if len(got) != 4 {
		t.Fatalf("got %v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: image %q, want %q (deck %v)", k, got[k], v, got)
		}
	}
	// Samus (fame 2) is below Easy's bar; Kirby's image was rejected by the
	// vision check; "Nobody Knows" has no image. Reroll should hand out Samus.
	c, err := p.Reroll(context.Background(), deck)
	if err != nil || c.Name != "Samus Aran" {
		t.Fatalf("reroll = %q, %v", c.Name, err)
	}

	// Same topic again (new pipeline, same cache file): no LLM call.
	cache2, err := OpenCache(cache.path)
	if err != nil {
		t.Fatal(err)
	}
	p.Cache = cache2
	before := llm.calls.Load()
	if _, err := p.Generate(context.Background(), Request{Topic: "video game stuff!", Count: 3, Difficulty: Easy}, nil); err != nil {
		t.Fatal(err)
	}
	if llm.calls.Load() != before {
		t.Fatal("cached topic called the LLM again")
	}
}

func TestPipelineWithoutAI(t *testing.T) {
	p := &Pipeline{}
	if _, err := p.Generate(context.Background(), Request{Topic: "x", Count: 3}, nil); err != ErrAIDisabled {
		t.Fatalf("err = %v", err)
	}
}

func TestFandomRejectsBadSubdomain(t *testing.T) {
	img, err := FandomFinder{}.Find(context.Background(), Candidate{Name: "x", FandomWiki: "evil.com/"})
	if img != nil || err != nil {
		t.Fatal("should refuse non-subdomain wiki names without a request")
	}
}

func TestNormalize(t *testing.T) {
	for in, want := range map[string]string{
		"The Beatles":      "beatles",
		"Pokémon":          "pokemon",
		"Mercury (planet)": "mercury",
		"  T-Rex! ":        "t rex",
	} {
		if got := Normalize(in); got != want {
			t.Errorf("Normalize(%q) = %q, want %q", in, got, want)
		}
	}
}
