// Explicit UI state machine for the submission flow. All state transitions
// live here; components render states and dispatch events.
//
// idle → validating → cached_success | cached_rejection | queued → running
//                   → completed | rejected | blocked | failed
//
// cached_success and cached_rejection carry cooldown substates derived from
// the backend-provided rescan_available_at (never computed in the browser).

import type { AnalysisResponse, ProgressEvent } from "./api";

export type Phase =
  | "idle"
  | "validating"
  | "cached_success"
  | "cached_rejection"
  | "queued"
  | "running"
  | "completed"
  | "rejected"
  | "blocked"
  | "failed"
  | "error";

export interface CooldownInfo {
  /** Server-computed instant when a rescan becomes available (RFC 3339). */
  rescanAvailableAt: string;
  /** True when the user has requested a rescan that is queued/running. */
  rescanning: boolean;
}

export interface State {
  phase: Phase;
  analysisId: string | null;
  ticket: string | null;
  result: AnalysisResponse | null;
  progress: ProgressEvent["payload"] | null;
  lastSequence: number;
  cooldown: CooldownInfo | null;
  error: string | null;
  /** The submitted URL, kept so cached pages can offer a rescan. */
  submittedUrl: string | null;
}

export type Event =
  | { type: "SUBMIT"; url: string }
  | { type: "LOAD_REQUEST"; url?: string }
  | { type: "SUBMIT_RESULT"; resp: AnalysisResponse }
  | { type: "PROGRESS"; event: ProgressEvent }
  | { type: "TERMINAL"; resp: AnalysisResponse }
  | { type: "RESCAN_REQUEST" }
  | { type: "RESCAN_RESULT"; resp: AnalysisResponse; httpStatus: number }
  | { type: "ERROR"; message: string }
  | { type: "RESET" };

export const initialState: State = {
  phase: "idle",
  analysisId: null,
  ticket: null,
  result: null,
  progress: null,
  lastSequence: 0,
  cooldown: null,
  error: null,
  submittedUrl: null,
};

function cooldownFrom(resp: AnalysisResponse, rescanning: boolean): CooldownInfo | null {
  if (!resp.rescan_available_at) return null;
  return { rescanAvailableAt: resp.rescan_available_at, rescanning };
}

export function reducer(state: State, event: Event): State {
  switch (event.type) {
    case "SUBMIT":
      return { ...initialState, phase: "validating", submittedUrl: event.url };

    case "LOAD_REQUEST":
      // Loading an existing analysis by id (shared link, history entry, or
      // browser back/forward). Unlike SUBMIT this never starts a new scan;
      // the optional url is only kept for history/rescan context.
      return { ...initialState, phase: "validating", submittedUrl: event.url ?? null };

    case "SUBMIT_RESULT": {
      const resp = event.resp;
      const base: State = {
        ...state,
        analysisId: resp.analysis_id,
        ticket: resp.ticket ?? null,
        result: resp,
        error: null,
      };
      switch (resp.status) {
        case "cached_success":
          return { ...base, phase: "cached_success", cooldown: cooldownFrom(resp, false) };
        case "cached_rejection":
          return { ...base, phase: "cached_rejection", cooldown: cooldownFrom(resp, false) };
        case "queued":
          return { ...base, phase: "queued" };
        case "running":
          return { ...base, phase: "running" };
        case "blocked":
          return { ...base, phase: "blocked" };
        case "completed":
        case "succeeded":
          return { ...base, phase: "completed", cooldown: cooldownFrom(resp, false) };
        case "rejected":
          return { ...base, phase: "rejected", cooldown: cooldownFrom(resp, false) };
        case "failed":
          return { ...base, phase: "failed" };
        default:
          return { ...base, phase: "error", error: "Unexpected status" };
      }
    }

    case "PROGRESS": {
      // Apply incoming sequence numbers idempotently; ignore duplicates.
      if (event.event.sequence <= state.lastSequence) return state;
      const p = event.event.payload;
      const phase = p.phase ?? "";
      const terminal =
        phase === "completed" || phase === "rejected" || phase === "blocked" || phase === "failed";
      // Terminal events are applied via TERMINAL (authoritative snapshot fetch),
      // so keep showing the last in-progress step until the result arrives
      // instead of flashing a terminal label in the stepper.
      return {
        ...state,
        phase: terminal ? state.phase : state.phase === "queued" ? "running" : state.phase,
        progress: terminal ? state.progress : p,
        lastSequence: event.event.sequence,
      };
    }

    case "TERMINAL": {
      const resp = event.resp;
      const phase: Phase =
        resp.status === "succeeded" || resp.status === "completed" || resp.status === "cached_success"
          ? "completed"
          : resp.status === "rejected" || resp.status === "cached_rejection"
            ? "rejected"
            : resp.status === "blocked"
              ? "blocked"
              : "failed";
      return {
        ...state,
        phase,
        result: resp,
        progress: null,
        cooldown: cooldownFrom(resp, false),
      };
    }

    case "RESCAN_REQUEST":
      if (!state.cooldown) return state;
      return { ...state, cooldown: { ...state.cooldown, rescanning: true } };

    case "RESCAN_RESULT": {
      const resp = event.resp;
      if (event.httpStatus === 425 || resp.status === "rescan_not_available") {
        // Early/tampered rescan: backend restates eligibility; no scan started.
        return {
          ...state,
          cooldown: resp.rescan_available_at
            ? { rescanAvailableAt: resp.rescan_available_at, rescanning: false }
            : state.cooldown,
          error: null,
        };
      }
      if (resp.status === "queued" || resp.status === "running") {
        return {
          ...state,
          phase: resp.status,
          analysisId: resp.analysis_id,
          ticket: resp.ticket ?? state.ticket,
          lastSequence: 0,
          progress: null,
          cooldown: state.cooldown ? { ...state.cooldown, rescanning: true } : null,
        };
      }
      return { ...state, cooldown: state.cooldown ? { ...state.cooldown, rescanning: false } : null };
    }

    case "ERROR":
      return { ...state, phase: "error", error: event.message };

    case "RESET":
      return initialState;

    default:
      return state;
  }
}

/** Maps a backend analysis status to the UI phase for snapshot fetches. */
export function phaseForStatus(status: AnalysisResponse["status"]): Phase {
  switch (status) {
    case "cached_success":
    case "succeeded":
    case "completed":
      return "completed";
    case "cached_rejection":
    case "rejected":
      return "rejected";
    case "queued":
      return "queued";
    case "running":
      return "running";
    case "blocked":
      return "blocked";
    case "failed":
      return "failed";
    default:
      return "error";
  }
}
