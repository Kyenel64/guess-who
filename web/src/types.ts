// Mirrors server/game/view.go.

export type Phase = "lobby" | "topic" | "generating" | "host_preview" | "playing" | "round_over";
export type Difficulty = "easy" | "medium" | "hard";

export interface CardView {
  id: string;
  name: string;
  description?: string;
  imageUrl?: string;
  imagePage?: string;
  imageSource?: string;
  emoji?: string;
  fame?: number;
}

export interface PlayerView {
  id: string;
  name: string;
  connected: boolean;
  isHost: boolean;
  inRound: boolean;
  finished: boolean;
  place?: number;
  card: CardView | null;
  cardHidden: boolean;
}

/** A typed guess. Questions happen out loud, so they aren't recorded. */
export interface LogEntry {
  id: number;
  playerId: string;
  text: string;
  correct?: boolean;
  accepted?: boolean;
  turn: number;
}

export interface RoomView {
  code: string;
  phase: Phase;
  youId: string;
  hostId: string;
  players: PlayerView[];
  topic: string;
  difficulty: Difficulty;
  withPreview: boolean;
  status: string;
  aiEnabled: boolean;
  round: number;
  turnPlayerId: string;
  turnNum: number;
  log: LogEntry[];
  preview?: CardView[];
  deckBusy: boolean;
  spareCount: number;
  minPlayers: number;
}

export interface GameEvent {
  kind: "your_turn" | "correct" | "wrong" | "round_over";
  playerId: string;
  text: string;
}
