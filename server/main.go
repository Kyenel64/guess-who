// Command server runs Guess Who Online: HTTP API, WebSocket rooms and (in
// production) the built frontend.
package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/joho/godotenv"

	"guesswho/cards"
	"guesswho/game"
)

func main() {
	// .env is optional; real environment variables win. Only the server
	// reads secrets — nothing below is ever sent to clients.
	for _, f := range []string{".env", "../.env"} {
		_ = godotenv.Load(f)
	}
	addr := env("ADDR", ":8080")

	cache, err := cards.OpenCache(env("CACHE_FILE", "data/cache.json"))
	if err != nil {
		log.Fatalf("cache: %v", err)
	}
	pipe := &cards.Pipeline{
		Cache:      cache,
		VisionMode: cards.ParseVisionMode(env("VISION_CHECK", "fallback")),
		Finders:    []cards.ImageFinder{cards.WikipediaFinder{}, cards.FandomFinder{}},
	}
	if key := os.Getenv("BRAVE_API_KEY"); key != "" {
		pipe.Finders = append(pipe.Finders, cards.BraveImageFinder{APIKey: key})
		log.Printf("image search fallback: enabled (Brave)")
	}
	if key := os.Getenv("ANTHROPIC_API_KEY"); key != "" {
		claude := cards.NewClaude(key, os.Getenv("ANTHROPIC_MODEL"))
		pipe.LLM = claude
		if pipe.VisionMode != cards.VisionOff {
			pipe.Verifier = claude
		}
		log.Printf("AI cards: enabled (vision check: %s)", pipe.VisionMode)
	} else {
		log.Printf("AI cards: disabled (set ANTHROPIC_API_KEY); the test deck and cached topics still work")
	}

	hub := game.NewHub(pipe)
	if origins := os.Getenv("ALLOWED_ORIGINS"); origins != "" {
		allowed := map[string]bool{}
		for _, o := range strings.Split(origins, ",") {
			allowed[strings.TrimSpace(o)] = true
		}
		hub.CheckOrigin = func(r *http.Request) bool {
			o := r.Header.Get("Origin")
			return o == "" || allowed[o] || sameHost(r)
		}
	}

	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/rooms", hub.HandleCreate)
	mux.HandleFunc("GET /api/rooms/{code}", hub.HandleInfo)
	mux.HandleFunc("GET /api/health", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	mux.HandleFunc("GET /ws", hub.HandleWS)
	if dir := env("STATIC_DIR", "../web/dist"); dirExists(dir) {
		mux.Handle("/", spa(dir))
		log.Printf("serving frontend from %s", dir)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go hub.Run(ctx)

	srv := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()
	log.Printf("listening on %s", addr)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
}

// spa serves static files and falls back to index.html for client routes
// like /r/ABCD.
func spa(dir string) http.Handler {
	fs := http.FileServer(http.Dir(dir))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := filepath.Join(dir, filepath.Clean("/"+r.URL.Path))
		if st, err := os.Stat(p); err != nil || st.IsDir() {
			http.ServeFile(w, r, filepath.Join(dir, "index.html"))
			return
		}
		if strings.HasPrefix(r.URL.Path, "/assets/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		}
		fs.ServeHTTP(w, r)
	})
}

func sameHost(r *http.Request) bool {
	o := r.Header.Get("Origin")
	return strings.HasSuffix(o, "://"+r.Host)
}

func dirExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
