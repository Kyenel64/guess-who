// Tiny synthesized sound effects (no audio files to ship).
import { storageGet, storageSet } from "./connection";

type Note = [freq: number, start: number, dur: number];

const SOUNDS: Record<string, { type: OscillatorType; notes: Note[]; gain: number }> = {
  your_turn: { type: "triangle", gain: 0.18, notes: [[660, 0, 0.12], [880, 0.12, 0.18]] },
  correct: { type: "triangle", gain: 0.18, notes: [[523, 0, 0.1], [659, 0.1, 0.1], [784, 0.2, 0.1], [1047, 0.3, 0.25]] },
  wrong: { type: "sawtooth", gain: 0.07, notes: [[220, 0, 0.15], [185, 0.15, 0.25]] },
  round_over: { type: "triangle", gain: 0.16, notes: [[392, 0, 0.15], [523, 0.15, 0.15], [659, 0.3, 0.15], [784, 0.45, 0.4]] },
};

let ctx: AudioContext | null = null;
let muted = storageGet("gw:muted") === "1";

export const isMuted = () => muted;
export function setMuted(m: boolean) {
  muted = m;
  storageSet("gw:muted", m ? "1" : "0");
}

// Browsers only allow audio after a user gesture; call this from one.
export function unlockAudio() {
  try {
    ctx ??= new AudioContext();
    if (ctx.state === "suspended") void ctx.resume();
  } catch {
    /* no audio support */
  }
}

export function play(name: string) {
  const s = SOUNDS[name];
  if (!s || muted || !ctx || ctx.state !== "running") return;
  const t0 = ctx.currentTime;
  for (const [freq, start, dur] of s.notes) {
    const osc = ctx.createOscillator();
    const g = ctx.createGain();
    osc.type = s.type;
    osc.frequency.value = freq;
    g.gain.setValueAtTime(0, t0 + start);
    g.gain.linearRampToValueAtTime(s.gain, t0 + start + 0.01);
    g.gain.exponentialRampToValueAtTime(0.001, t0 + start + dur);
    osc.connect(g).connect(ctx.destination);
    osc.start(t0 + start);
    osc.stop(t0 + start + dur + 0.02);
  }
}
