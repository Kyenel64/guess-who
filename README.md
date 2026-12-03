# Guess Who Online

A browser party game for a small group of friends, in the style of Hedbanz /
"Who Am I?". Each round the host gives a topic, AI makes one card per player,
and everyone can see every card except their own.

## Run it

Needs Go 1.26+ (older Go downloads it automatically) and Node 20+.

```bash
cp .env.example .env   # add ANTHROPIC_API_KEY to get AI cards
```

Development (two terminals; open http://localhost:5173):

```bash
cd server && go run .
```

```bash
cd web && npm install && npm run dev
```

Production (one process on :8080, serving the built frontend):

```bash
cd web && npm install && npm run build && cd ../server && go run .
```

To host from your own machine with one command, run `./host.sh`. It builds
everything, starts the server and opens a public Cloudflare quick tunnel (it
requires `ROOM_PASSWORD` in `.env`, and installs `cloudflared` with Homebrew if
it's missing). It prints the `https://….trycloudflare.com` link; Ctrl+C stops both.

To play with friends over the internet, put the server behind HTTPS (Caddy, a
Cloudflare tunnel, fly.io, …). WebSockets need no extra setup: the client
connects to `/ws` on the same host.

To fill a room with sample players for local testing, create a room in the
browser, then run `cd server && go run ./cmd/bots -room CODE -n 3` (add
`-url` for a server other than http://localhost:8080). Each bot passes its
turn after 2 seconds (`-delay`); Ctrl+C removes them from the room.

Tests: `cd server && go test -race ./...`

## How a round works

`lobby → topic → generating → playing → round_over → (topic | lobby)`

- **Lobby**: create a room (4-letter code, shareable link) or join with a code and nickname. The first player is host; the host can hand the role on or remove players. If the host is offline for 60 s, the host role moves to an online player.
- **Topic**: the host types a topic and picks Easy / Medium / Hard. **Use test deck** gives a hardcoded emoji deck that needs no AI or network.
- **Generating**: cards are shuffled and dealt as soon as they're ready. Nobody sees the deck beforehand, the host included, since the host plays too. The players are fixed when generation starts: anyone who joins while cards are being made watches that round as a spectator.
- **Playing**: the game is played over a voice call, so all asking and answering happens out loud. The app shows everyone's cards (yours is "?") and whose turn it is. On your turn you can type a guess or tap **Pass** when you're done asking. A correct guess finishes you and takes you out of the turn order; a wrong guess ends your turn. Guesses are matched forgivingly (case, accents, "the", small typos, aliases, a surname on its own); if the matcher still says no, anyone else can tap **Close enough** on that guess.
- **Round over**: when everyone has guessed (or the host ends it), all cards are revealed with finishing places.

People who join mid-round watch as spectators (they see all cards) and are dealt in next round.

## Card visibility

The server builds a separate state message for every player (`server/game/view.go`). While you're still guessing, your own card's name, picture and ID are never sent to your browser; your seat only has `cardHidden: true`. Your card is revealed to you when you finish or the round ends. `TestOwnCardNeverSent` checks every message each player receives.

## Guarding AI usage

- **Room password**: set `ROOM_PASSWORD` and only people who know it can create rooms, which is the only way to start AI work. Friends join existing rooms with just the code. Wrong passwords are limited to 10 per IP per 15 minutes.
- **AI call limits**: every Claude call (card ideas and image checks) counts against `AI_DAILY_LIMIT` (default 300/day across the server, saved in `server/data/usage.json` so restarts don't reset it) and `AI_ROOM_HOURLY_LIMIT` (default 60 per room per hour). When a limit is hit, the host sees a message; the test deck and cached topics keep working. If image checks are over the limit, pictures are kept unchecked.
- **Abuse limits**: 10 rooms created per IP per hour, at most `MAX_ROOMS` (default 50) open at once, a 10-second cooldown between card generations in a room, and 20 lookups of non-existent room codes per IP per 10 minutes (so codes can't be scanned). Behind a reverse proxy, set `TRUST_PROXY=1` so these see real client IPs.
- **Backstop**: also set a monthly spend limit for your API key's workspace in the Anthropic Console.

## AI card pipeline (`server/cards`)

1. **Topic → candidates**: one Claude call with structured JSON output returns about 2× the player count, each `{name, short_description, image_search_query, fame 1-5, aliases, fandom_wiki}`. The LLM never supplies image URLs. Difficulty filters by fame (Easy ≥ 4, Medium ≥ 3, Hard: anything), and names are de-duplicated.
2. **Candidates → images**, in order:
   1. Wikipedia (`prop=pageimages`, exact title first, then search with the LLM's query; disambiguation pages skipped).
   2. Fandom wikis via the same MediaWiki API, when the LLM named a wiki (falls back to the largest picture on the page if it has no page image). Only a bare subdomain is accepted, so the server can't be pointed at other hosts.
   3. Brave image search, if `BRAVE_API_KEY` is set.

   Candidates with no image are skipped and the next one is used.
3. **Vision check** (`VISION_CHECK`): Claude is asked "is this image X?" and a "no" moves on to the next source. By default this runs only on Fandom and image-search pictures, since a Wikipedia article's lead image is nearly always right. If the check itself errors, the image is kept.
4. **Cache**: `server/data/cache.json` stores topic → candidates and name → image results. A repeated topic makes no LLM call and no image lookups, and draws a different random subset each time.

Claude requests use `claude-sonnet-5-5` (override with `ANTHROPIC_MODEL`, e.g. `claude-haiku-5-5` for the cheapest) with the server-side refusal fallback enabled, so a declined request is re-served by a fallback model instead of failing the round. Haiku has no server-side fallback, so with Haiku a declined request fails and the host picks another topic.

## Layout

```
server/            Go: HTTP + WebSocket server
  main.go          config, routes, static file serving
  game/            rooms, state machine, per-player views, guess matching
  cards/           LLM, image finders, vision check, cache, test deck
web/               React + TypeScript (Vite)
  src/connection.ts  WebSocket with auto-reconnect (player token in localStorage)
  src/Room.tsx       all in-room screens
  src/sounds.ts      synthesized sound effects (mute button in the header)
```

## Not built yet

- Custom decks from friends' uploaded photos.
- Topic suggestions from the AI (the topic screen has a few fixed ideas).
- Rooms live in memory, so restarting the server ends running games (the card cache survives).
