import { useCallback, useEffect, useRef, useState } from "react";
import { useRoom } from "./connection";
import { isMuted, play, setMuted, unlockAudio } from "./sounds";
import type { CardView, Difficulty, GameEvent, PlayerView, RoomView } from "./types";

type Send = (msg: Record<string, unknown>) => void;

interface Props {
  code: string;
  name: string;
  onNeedName: () => void;
  onExit: () => void;
}

export function RoomPage({ code, name, onNeedName, onExit }: Props) {
  const [toasts, setToasts] = useState<{ id: number; text: string; tone?: string }[]>([]);
  const roomRef = useRef<RoomView | null>(null);
  const toast = useCallback((text: string, tone?: string) => {
    const id = Math.random();
    setToasts((t) => [...t.slice(-2), { id, text, tone }]);
    setTimeout(() => setToasts((t) => t.filter((x) => x.id !== id)), 3500);
  }, []);

  const onEvent = useCallback(
    (e: GameEvent) => {
      const r = roomRef.current;
      const who = r?.players.find((p) => p.id === e.playerId)?.name ?? "Someone";
      const me = e.playerId === r?.youId;
      switch (e.kind) {
        case "your_turn":
          if (me) {
            play("your_turn");
            toast("Your turn!", "good");
          }
          break;
        case "correct":
          play("correct");
          toast(me ? `You got it: ${e.text}!` : `${who} got it: ${e.text}!`, "good");
          break;
        case "wrong":
          play("wrong");
          toast(`${me ? "You" : who} guessed “${e.text}” — nope.`, "bad");
          break;
        case "round_over":
          play("round_over");
          break;
      }
    },
    [toast],
  );

  const { room, status, fatal, needName, send, leave } = useRoom({
    code,
    name,
    onEvent,
    onError: (m) => toast(m, "bad"),
  });
  roomRef.current = room;

  useEffect(() => {
    if (needName) onNeedName();
  }, [needName, onNeedName]);

  if (fatal) {
    return (
      <main className="home">
        <p className="error">{fatal}</p>
        <button className="primary" onClick={onExit}>
          Home
        </button>
      </main>
    );
  }
  if (!room) {
    return (
      <main className="home">
        <p className="muted">Connecting to {code}…</p>
      </main>
    );
  }

  return (
    <div className="room" onPointerDown={unlockAudio}>
      <Header room={room} status={status} onLeave={() => (leave(), onExit())} />
      <main className="room-main">
        <PhaseView room={room} send={send} />
      </main>
      <div className="toasts" aria-live="polite">
        {toasts.map((t) => (
          <div key={t.id} className={`toast ${t.tone ?? ""}`}>
            {t.text}
          </div>
        ))}
      </div>
    </div>
  );
}

function Header({ room, status, onLeave }: { room: RoomView; status: string; onLeave: () => void }) {
  const [muted, setM] = useState(isMuted());
  const [copied, setCopied] = useState(false);
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(location.href);
      setCopied(true);
      setTimeout(() => setCopied(false), 1500);
    } catch {
      /* clipboard blocked */
    }
  };
  return (
    <header className="room-header">
      <button className="code-badge" onClick={copy} title="Copy invite link">
        {room.code} <small>{copied ? "copied!" : "copy link"}</small>
      </button>
      {room.topic && room.phase !== "lobby" && <span className="topic-chip">{room.topic}</span>}
      <span className="spacer" />
      {status !== "open" && <span className="conn-warn">{status}…</span>}
      <button
        className="icon"
        aria-label={muted ? "Unmute" : "Mute"}
        onClick={() => {
          setMuted(!muted);
          setM(!muted);
        }}
      >
        {muted ? "🔇" : "🔊"}
      </button>
      <button
        className="icon"
        onClick={() => {
          if (confirm("Leave this room?")) onLeave();
        }}
      >
        Leave
      </button>
    </header>
  );
}

function PhaseView({ room, send }: { room: RoomView; send: Send }) {
  const me = room.players.find((p) => p.id === room.youId);
  const isHost = room.youId === room.hostId;
  const host = room.players.find((p) => p.id === room.hostId);
  const waiting = (what: string) => (
    <section className="panel center">
      <div className="spinner" aria-hidden />
      <p>
        Waiting for <b>{host?.name ?? "the host"}</b> {what}
      </p>
      <PlayerList room={room} send={send} />
    </section>
  );

  switch (room.phase) {
    case "lobby":
      return <Lobby room={room} send={send} isHost={isHost} />;
    case "topic":
      return isHost ? <TopicForm room={room} send={send} /> : waiting("to pick a topic…");
    case "generating":
      return (
        <section className="panel center">
          <div className="spinner" aria-hidden />
          <h2>Making cards for “{room.topic}”</h2>
          <p className="muted">{room.status}</p>
          {isHost && <button onClick={() => send({ type: "back_to_topic" })}>Cancel</button>}
        </section>
      );
    case "host_preview":
      return isHost ? <HostPreview room={room} send={send} /> : waiting("to check the cards…");
    case "playing":
      return <Playing room={room} send={send} me={me} isHost={isHost} />;
    case "round_over":
      return <RoundOver room={room} send={send} isHost={isHost} />;
  }
}

// ---------- lobby & setup ----------

function PlayerList({ room, send, manage }: { room: RoomView; send: Send; manage?: boolean }) {
  return (
    <ul className="player-list">
      {room.players.map((p) => (
        <li key={p.id} className={p.connected ? "" : "offline"}>
          <span className="dot" aria-label={p.connected ? "online" : "offline"} />
          <span className="pname">
            {p.name}
            {p.id === room.youId && <small> (you)</small>}
          </span>
          {p.isHost && <span className="badge">host</span>}
          {manage && p.id !== room.youId && (
            <span className="actions">
              <button className="small" onClick={() => send({ type: "make_host", playerId: p.id })}>
                Make host
              </button>
              <button
                className="small danger"
                onClick={() => confirm(`Remove ${p.name}?`) && send({ type: "kick", playerId: p.id })}
              >
                Remove
              </button>
            </span>
          )}
        </li>
      ))}
    </ul>
  );
}

function Lobby({ room, send, isHost }: { room: RoomView; send: Send; isHost: boolean }) {
  const online = room.players.filter((p) => p.connected).length;
  return (
    <section className="panel">
      <h2>Lobby</h2>
      <p className="muted">
        Share the code <b>{room.code}</b> or the link, and get everyone on a voice call.
      </p>
      <PlayerList room={room} send={send} manage={isHost} />
      {isHost ? (
        <button className="primary big" disabled={online < room.minPlayers} onClick={() => send({ type: "choose_topic" })}>
          {online < room.minPlayers ? `Need ${room.minPlayers}+ players` : "Pick a topic →"}
        </button>
      ) : (
        <p className="muted">The host starts the game when everyone's here.</p>
      )}
    </section>
  );
}

function TopicForm({ room, send }: { room: RoomView; send: Send }) {
  const [topic, setTopic] = useState(room.topic.includes("test deck") ? "" : room.topic);
  const [difficulty, setDifficulty] = useState<Difficulty>(room.difficulty || "medium");
  const [preview, setPreview] = useState(room.withPreview);
  const online = room.players.filter((p) => p.connected).length;
  const ideas = ["Pokémon", "90s cartoons", "Famous scientists", "Marvel heroes", "Minecraft mobs", "Pop stars", "Foods of the world"];
  return (
    <section className="panel">
      <h2>Pick a topic</h2>
      <form
        className="stack"
        onSubmit={(e) => {
          e.preventDefault();
          if (topic.trim()) send({ type: "generate", topic, difficulty, preview });
        }}
      >
        <label className="field">
          <span>Topic</span>
          <input value={topic} onChange={(e) => setTopic(e.target.value)} maxLength={100} placeholder="e.g. Nintendo characters" autoFocus />
        </label>
        <div className="chips">
          {ideas.map((i) => (
            <button type="button" key={i} className="chip" onClick={() => setTopic(i)}>
              {i}
            </button>
          ))}
        </div>
        <fieldset className="segmented" aria-label="Difficulty">
          {(["easy", "medium", "hard"] as Difficulty[]).map((d) => (
            <label key={d} className={difficulty === d ? "on" : ""}>
              <input type="radio" name="difficulty" checked={difficulty === d} onChange={() => setDifficulty(d)} />
              {d === "easy" ? "Easy (famous)" : d === "medium" ? "Medium" : "Hard (obscure)"}
            </label>
          ))}
        </fieldset>
        <label className="check">
          <input type="checkbox" checked={preview} onChange={(e) => setPreview(e.target.checked)} />
          Let me preview and reroll cards before dealing <small className="muted">(you'll see the deck, not which card is yours)</small>
        </label>
        {room.status && <p className="error">{room.status}</p>}
        {!room.aiEnabled && (
          <p className="note">AI cards aren't set up on this server (no API key), so only previously cached topics will work. The test deck always works.</p>
        )}
        <div className="row">
          <button className="primary" disabled={!topic.trim()}>
            Make {online} cards
          </button>
          <button type="button" onClick={() => send({ type: "test_deck", preview })}>
            Use test deck
          </button>
          <button type="button" className="link" onClick={() => send({ type: "to_lobby" })}>
            Back to lobby
          </button>
        </div>
      </form>
    </section>
  );
}

function HostPreview({ room, send }: { room: RoomView; send: Send }) {
  const [replacing, setReplacing] = useState<number | null>(null);
  const [custom, setCustom] = useState("");
  const online = room.players.filter((p) => p.connected).length;
  const cards = room.preview ?? [];
  return (
    <section className="panel">
      <h2>Check the cards</h2>
      <p className="muted">
        Reroll anything too hard, too easy or with a bad picture. Cards are shuffled when dealt.
        {room.spareCount > 0 && ` ${room.spareCount} spare${room.spareCount === 1 ? "" : "s"} ready.`}
      </p>
      {room.status && <p className={room.deckBusy ? "muted" : "error"}>{room.status}</p>}
      <div className="card-grid">
        {cards.map((c, i) => (
          <div key={c.id} className="preview-card">
            <Card card={c} />
            {replacing === i ? (
              <form
                className="stack tight"
                onSubmit={(e) => {
                  e.preventDefault();
                  if (custom.trim()) send({ type: "replace_card", index: i, name: custom });
                  setReplacing(null);
                  setCustom("");
                }}
              >
                <input autoFocus value={custom} onChange={(e) => setCustom(e.target.value)} placeholder="Name" maxLength={100} />
                <div className="row tight">
                  <button className="small primary">Use</button>
                  <button type="button" className="small" onClick={() => setReplacing(null)}>
                    Cancel
                  </button>
                </div>
              </form>
            ) : (
              <div className="row tight">
                <button className="small" disabled={room.deckBusy} onClick={() => send({ type: "reroll", index: i })}>
                  🎲 Reroll
                </button>
                <button className="small" disabled={room.deckBusy} onClick={() => setReplacing(i)}>
                  ✏️ Replace
                </button>
              </div>
            )}
          </div>
        ))}
      </div>
      {cards.length < online && <p className="error">More players joined — go back and make a bigger deck.</p>}
      <div className="row">
        <button className="primary big" disabled={room.deckBusy || cards.length < online} onClick={() => send({ type: "start_round" })}>
          Deal cards & start
        </button>
        <button onClick={() => send({ type: "back_to_topic" })} disabled={room.deckBusy}>
          Different topic
        </button>
      </div>
    </section>
  );
}

// ---------- cards ----------

function Card({ card, hidden, small }: { card: CardView | null; hidden?: boolean; small?: boolean }) {
  const [broken, setBroken] = useState(false);
  if (hidden || !card) {
    return (
      <div className={`card hidden ${small ? "small" : ""}`}>
        <div className="art">?</div>
        <div className="cname">{hidden ? "Your card" : "—"}</div>
      </div>
    );
  }
  const showImg = card.imageUrl && !broken;
  return (
    <div className={`card ${small ? "small" : ""}`} title={card.description}>
      <div className="art">
        {showImg ? (
          <img src={card.imageUrl} alt={card.name} referrerPolicy="no-referrer" loading="lazy" onError={() => setBroken(true)} />
        ) : (
          <span className="emoji">{card.emoji || card.name.slice(0, 1)}</span>
        )}
      </div>
      <div className="cname">{card.name}</div>
      {card.imageSource && card.imagePage && !small && (
        <a className="credit" href={card.imagePage} target="_blank" rel="noreferrer">
          via {card.imageSource.replace("_", " ")}
        </a>
      )}
    </div>
  );
}

// ---------- play ----------
// Questions and answers happen out loud on the voice call. The app only
// shows the cards, whose turn it is, and lets the turn player type a guess.

function Playing({ room, send, me, isHost }: { room: RoomView; send: Send; me?: PlayerView; isHost: boolean }) {
  const turnPlayer = room.players.find((p) => p.id === room.turnPlayerId);
  const myTurn = room.turnPlayerId === room.youId;
  const lastGuess = room.log[room.log.length - 1];
  const guesser = lastGuess && room.players.find((p) => p.id === lastGuess.playerId);
  const canAccept = lastGuess && !lastGuess.correct && lastGuess.playerId !== room.youId && !guesser?.finished && (me?.inRound || isHost);

  return (
    <div className="play">
      <section className={`turn-panel ${myTurn ? "mine" : ""}`}>
        <div className="turn-title">
          {myTurn ? "Your turn" : `${turnPlayer?.name ?? "…"}'s turn`}
          {turnPlayer && !turnPlayer.connected && <small> (offline)</small>}
        </div>
        {myTurn && <GuessBox send={send} />}
        {me?.finished && <p className="good-note">You got it (#{me.place})! Keep answering for the others.</p>}
        {canAccept && (
          <p className="accept">
            {guesser?.name} guessed “{lastGuess.text}”.{" "}
            <button className="small" onClick={() => send({ type: "accept_guess", entryId: lastGuess.id })}>
              Close enough
            </button>
          </p>
        )}
      </section>

      <div className="card-grid players">
        {room.players
          .filter((p) => p.inRound)
          .map((p) => (
            <div key={p.id} className={`seat ${p.id === room.turnPlayerId ? "active" : ""} ${p.finished ? "done" : ""}`}>
              <Card card={p.card} hidden={p.cardHidden} />
              <div className="seat-name">
                {!p.connected && <span className="dot off" />}
                {p.name}
                {p.id === room.youId && " (you)"}
                {p.finished && <span className="place">#{p.place}</span>}
              </div>
            </div>
          ))}
      </div>
      {!me?.inRound && <p className="note">You joined mid-round, so you're watching this one.</p>}

      {isHost && (
        <div className="host-tools">
          <button className="small" onClick={() => send({ type: "end_turn" })}>
            Skip {turnPlayer?.name}
          </button>
          <button className="small danger" onClick={() => confirm("End the round for everyone?") && send({ type: "end_round" })}>
            End round
          </button>
        </div>
      )}
    </div>
  );
}

function GuessBox({ send }: { send: Send }) {
  const [guess, setGuess] = useState("");
  return (
    <form
      className="guess-box"
      onSubmit={(e) => {
        e.preventDefault();
        if (!guess.trim()) return;
        send({ type: "guess", text: guess });
        setGuess("");
      }}
    >
      <input value={guess} onChange={(e) => setGuess(e.target.value)} maxLength={200} placeholder="Type your guess…" aria-label="Your guess" />
      <button className="primary" disabled={!guess.trim()}>
        Guess
      </button>
      <button type="button" className="pass" onClick={() => send({ type: "end_turn" })}>
        Pass
      </button>
    </form>
  );
}

function RoundOver({ room, send, isHost }: { room: RoomView; send: Send; isHost: boolean }) {
  const players = room.players
    .filter((p) => p.inRound)
    .sort((a, b) => (a.place || 99) - (b.place || 99));
  return (
    <section className="panel">
      <h2>Round over!</h2>
      <div className="card-grid players">
        {players.map((p) => (
          <div key={p.id} className={`seat ${p.finished ? "done" : ""}`}>
            <Card card={p.card} />
            <div className="seat-name">
              {p.finished ? <span className="place">#{p.place}</span> : <span className="muted">didn't get it</span>} {p.name}
            </div>
          </div>
        ))}
      </div>
      {isHost ? (
        <div className="row">
          <button className="primary big" onClick={() => send({ type: "next_round" })}>
            Next round →
          </button>
          <button onClick={() => send({ type: "to_lobby" })}>Back to lobby</button>
        </div>
      ) : (
        <p className="muted">Waiting for the host to start the next round…</p>
      )}
    </section>
  );
}
