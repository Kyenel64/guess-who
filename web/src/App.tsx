import { useEffect, useState } from "react";
import { NAME_KEY, hasToken, storageGet, storageSet } from "./connection";
import { RoomPage } from "./Room";
import { unlockAudio } from "./sounds";

function useRoute() {
  const [path, setPath] = useState(location.pathname);
  useEffect(() => {
    const onPop = () => setPath(location.pathname);
    addEventListener("popstate", onPop);
    return () => removeEventListener("popstate", onPop);
  }, []);
  const go = (p: string) => {
    history.pushState(null, "", p);
    setPath(p);
  };
  return { path, go };
}

export function App() {
  const { path, go } = useRoute();
  // Set when the player came from the home page, which already asked for
  // their nickname.
  const [entered, setEntered] = useState("");
  const m = path.match(/^\/r\/([A-Za-z]{4})\/?$/);
  if (m) {
    const code = m[1].toUpperCase();
    return <RoomGate key={code} code={code} named={entered === code} onExit={() => go("/")} />;
  }
  return (
    <Home
      onEnter={(code) => {
        setEntered(code);
        go(`/r/${code}`);
      }}
    />
  );
}

/** Asks for a nickname first unless this browser already has a seat. */
function RoomGate({ code, named, onExit }: { code: string; named: boolean; onExit: () => void }) {
  const [name, setName] = useState(() => (named || hasToken(code) ? storageGet(NAME_KEY) : ""));
  const [confirmed, setConfirmed] = useState(() => (named && name !== "") || hasToken(code));
  if (!confirmed) {
    return (
      <main className="home">
        <h1 className="logo">
          Join room <span className="code">{code}</span>
        </h1>
        <NameForm
          initial={storageGet(NAME_KEY)}
          button="Join"
          onSubmit={(n) => {
            storageSet(NAME_KEY, n);
            setName(n);
            setConfirmed(true);
          }}
        />
        <button className="link" onClick={onExit}>
          ← Back
        </button>
      </main>
    );
  }
  return (
    <RoomPage
      code={code}
      name={name}
      onNeedName={() => setConfirmed(false)}
      onExit={onExit}
    />
  );
}

function NameForm({ initial, button, onSubmit }: { initial: string; button: string; onSubmit: (n: string) => void }) {
  const [name, setName] = useState(initial);
  return (
    <form
      className="stack"
      onSubmit={(e) => {
        e.preventDefault();
        unlockAudio();
        if (name.trim()) onSubmit(name.trim());
      }}
    >
      <label className="field">
        <span>Nickname</span>
        <input value={name} maxLength={20} autoFocus onChange={(e) => setName(e.target.value)} placeholder="e.g. Sam" />
      </label>
      <button className="primary" disabled={!name.trim()}>
        {button}
      </button>
    </form>
  );
}

const PASSWORD_KEY = "gw:password";

function Home({ onEnter }: { onEnter: (code: string) => void }) {
  const [name, setName] = useState(storageGet(NAME_KEY));
  const [code, setCode] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [needPassword, setNeedPassword] = useState(false);
  const [password, setPassword] = useState(storageGet(PASSWORD_KEY));

  useEffect(() => {
    fetch("/api/config")
      .then((r) => r.json())
      .then((c) => setNeedPassword(!!c.passwordRequired))
      .catch(() => {});
  }, []);

  const create = async () => {
    unlockAudio();
    if (!name.trim()) return setError("Pick a nickname first.");
    if (needPassword && !password) return setError("Enter the room password to create a room.");
    setBusy(true);
    setError("");
    try {
      const res = await fetch("/api/rooms", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ password }),
      });
      const data = await res.json();
      if (!res.ok) {
        if (res.status === 401) storageSet(PASSWORD_KEY, null);
        return setError(data.error ?? "Couldn't create a room.");
      }
      storageSet(NAME_KEY, name.trim());
      if (needPassword) storageSet(PASSWORD_KEY, password);
      onEnter(data.code);
    } catch {
      setError("Couldn't reach the server.");
    } finally {
      setBusy(false);
    }
  };

  const join = async (e: React.FormEvent) => {
    e.preventDefault();
    unlockAudio();
    const c = code.trim().toUpperCase();
    if (!name.trim()) return setError("Pick a nickname first.");
    if (!/^[A-Z]{4}$/.test(c)) return setError("Room codes are 4 letters.");
    setBusy(true);
    setError("");
    try {
      const res = await fetch(`/api/rooms/${c}`);
      if (res.status === 429) return setError("Too many attempts. Try again in a few minutes.");
      if (!res.ok) throw new Error("not found");
      storageSet(NAME_KEY, name.trim());
      onEnter(c);
    } catch {
      setError(`No room called ${c}.`);
    } finally {
      setBusy(false);
    }
  };

  return (
    <main className="home">
      <h1 className="logo">
        <span aria-hidden>❓</span> Guess Who Online
      </h1>
      <p className="muted">Everyone sees your card except you. Ask yes/no questions until you work out who — or what — you are.</p>
      <label className="field">
        <span>Nickname</span>
        <input value={name} maxLength={20} onChange={(e) => setName(e.target.value)} placeholder="e.g. Sam" />
      </label>
      {needPassword && (
        <label className="field">
          <span>Room password (only needed to create a room)</span>
          <input type="password" value={password} onChange={(e) => setPassword(e.target.value)} autoComplete="current-password" />
        </label>
      )}
      <button className="primary big" onClick={create} disabled={busy}>
        Create a room
      </button>
      <div className="or">or join one</div>
      <form className="row" onSubmit={join}>
        <input
          className="code-input"
          value={code}
          maxLength={4}
          onChange={(e) => setCode(e.target.value.toUpperCase())}
          placeholder="ABCD"
          aria-label="Room code"
          autoCapitalize="characters"
        />
        <button disabled={busy}>Join</button>
      </form>
      {error && <p className="error">{error}</p>}
    </main>
  );
}
