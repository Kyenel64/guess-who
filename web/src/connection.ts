import { useCallback, useEffect, useRef, useState } from "react";
import type { GameEvent, RoomView } from "./types";

const tokenKey = (code: string) => `gw:token:${code}`;
export const NAME_KEY = "gw:name";

export function storageGet(key: string): string {
  try {
    return localStorage.getItem(key) ?? "";
  } catch {
    return "";
  }
}

export function storageSet(key: string, value: string | null) {
  try {
    if (value === null) localStorage.removeItem(key);
    else localStorage.setItem(key, value);
  } catch {
    /* private mode: reconnects just won't survive a reload */
  }
}

export function hasToken(code: string) {
  return storageGet(tokenKey(code)) !== "";
}

export type ConnStatus = "connecting" | "open" | "reconnecting" | "closed";

interface Options {
  code: string;
  name: string; // used only when we have no token yet
  onEvent: (e: GameEvent) => void;
  onError: (msg: string) => void;
}

/**
 * Keeps a WebSocket to the room open, rejoining with the stored player
 * token after drops so a refresh or flaky phone connection keeps your seat.
 */
export function useRoom({ code, name, onEvent, onError }: Options) {
  const [room, setRoom] = useState<RoomView | null>(null);
  const [status, setStatus] = useState<ConnStatus>("connecting");
  const [fatal, setFatal] = useState<string>("");
  const [needName, setNeedName] = useState(false);
  const ws = useRef<WebSocket | null>(null);
  const handlers = useRef({ onEvent, onError });
  handlers.current = { onEvent, onError };

  useEffect(() => {
    let stopped = false;
    let attempt = 0;
    let timer: number | undefined;

    const connect = () => {
      const proto = location.protocol === "https:" ? "wss:" : "ws:";
      const sock = new WebSocket(`${proto}//${location.host}/ws?room=${encodeURIComponent(code)}`);
      ws.current = sock;
      setStatus(attempt === 0 ? "connecting" : "reconnecting");

      sock.onopen = () => {
        sock.send(JSON.stringify({ type: "join", name, token: storageGet(tokenKey(code)) }));
      };
      sock.onmessage = (ev) => {
        const msg = JSON.parse(ev.data);
        switch (msg.type) {
          case "joined":
            attempt = 0;
            storageSet(tokenKey(code), msg.token);
            setStatus("open");
            setNeedName(false);
            break;
          case "state":
            setRoom(msg.room);
            break;
          case "event":
            handlers.current.onEvent(msg as GameEvent);
            break;
          case "kicked":
            stopped = true;
            storageSet(tokenKey(code), null);
            setFatal("The host removed you from this room.");
            break;
          case "error":
            if (msg.fatal) {
              stopped = true;
              setFatal(msg.message);
            } else if (msg.joinFailed) {
              stopped = true;
              storageSet(tokenKey(code), null);
              if (/nickname/i.test(msg.message)) setNeedName(true);
              else setFatal(msg.message);
              sock.close();
            } else {
              handlers.current.onError(msg.message);
            }
            break;
        }
      };
      sock.onclose = () => {
        if (ws.current === sock) ws.current = null;
        if (stopped) {
          setStatus("closed");
          return;
        }
        attempt++;
        setStatus("reconnecting");
        timer = window.setTimeout(connect, Math.min(5000, 400 * 2 ** Math.min(attempt, 4)));
      };
    };

    connect();
    // Reconnect promptly when a phone wakes up or the tab comes back.
    const wake = () => {
      if (document.visibilityState === "visible" && !ws.current && !stopped) {
        window.clearTimeout(timer);
        connect();
      }
    };
    document.addEventListener("visibilitychange", wake);
    return () => {
      stopped = true;
      window.clearTimeout(timer);
      document.removeEventListener("visibilitychange", wake);
      ws.current?.close();
    };
  }, [code, name]);

  const send = useCallback((msg: Record<string, unknown>) => {
    const sock = ws.current;
    if (sock && sock.readyState === WebSocket.OPEN) sock.send(JSON.stringify(msg));
    else handlers.current.onError("Not connected — retrying…");
  }, []);

  const leave = useCallback(() => {
    send({ type: "leave" });
    storageSet(tokenKey(code), null);
  }, [code, send]);

  return { room, status, fatal, needName, send, leave };
}
