import { useCallback, useEffect, useReducer, useRef, useState } from "react";
import {
  getAnalysis,
  issueTicket,
  reanalyze,
  submitUrl,
  type AnalysisResponse,
  type ProgressEvent,
} from "./api";
import {
  HistoryList,
  Icon,
  ProgressView,
  RejectionPanel,
  ResultView,
  UrlForm,
} from "./components";
import { content } from "./content";
import { loadHistory, saveHistoryEntry, type HistoryEntry } from "./history";
import { initialState, reducer, type State } from "./stateMachine";

const WS_BASE = `${location.protocol === "https:" ? "wss" : "ws"}://${location.host}/ws`;

/** Bounded exponential backoff for WebSocket reconnects. */
function backoffMs(attempt: number): number {
  const base = Math.min(1000 * 2 ** attempt, 30_000);
  return base + Math.floor(Math.random() * 500);
}

export default function App() {
  const [state, dispatch] = useReducer(reducer, initialState);
  const [history, setHistory] = useState<HistoryEntry[]>(() => loadHistory());
  const wsRef = useRef<WebSocket | null>(null);
  const reconnectAttempt = useRef(0);
  const reconnectTimer = useRef<number | null>(null);
  const stateRef = useRef<State>(state);
  stateRef.current = state;

  const closeSocket = useCallback(() => {
    if (reconnectTimer.current !== null) {
      window.clearTimeout(reconnectTimer.current);
      reconnectTimer.current = null;
    }
    wsRef.current?.close();
    wsRef.current = null;
  }, []);

  /** Fetch the authoritative snapshot for an analysis (used on reconnect and
   * as the source of terminal results). */
  const refreshAnalysis = useCallback(async (id: string) => {
    try {
      const resp = await getAnalysis(id);
      if (
        resp.status === "succeeded" ||
        resp.status === "rejected" ||
        resp.status === "blocked" ||
        resp.status === "failed"
      ) {
        dispatch({ type: "TERMINAL", resp });
        return true;
      }
      dispatch({ type: "SUBMIT_RESULT", resp });
      return false;
    } catch {
      return false;
    }
  }, []);

  const connectProgress = useCallback(
    async (analysisId: string, ticket?: string) => {
      closeSocket();
      let token = ticket;
      if (!token) {
        try {
          const t = await issueTicket(analysisId);
          token = t.ticket;
        } catch {
          return;
        }
      }
      const url = `${WS_BASE}?ticket=${encodeURIComponent(token)}`;
      const ws = new WebSocket(url);
      wsRef.current = ws;

      ws.onmessage = (ev) => {
        try {
          const event = JSON.parse(ev.data as string) as ProgressEvent;
          dispatch({ type: "PROGRESS", event });
          const phase = event.payload?.phase;
          if (
            phase === "completed" ||
            phase === "rejected" ||
            phase === "blocked" ||
            phase === "failed"
          ) {
            // Terminal event: pull the authoritative snapshot for full result.
            void refreshAnalysis(analysisId);
            ws.close();
          }
        } catch {
          // Ignore malformed frames; never render them.
        }
      };
      ws.onclose = () => {
        wsRef.current = null;
        const s = stateRef.current;
        const terminal =
          s.phase === "completed" ||
          s.phase === "rejected" ||
          s.phase === "blocked" ||
          s.phase === "failed" ||
          s.phase === "cached_success" ||
          s.phase === "cached_rejection";
        if (terminal || s.analysisId !== analysisId) return;
        // Reconnect with bounded backoff; tickets are single-use so request a
        // fresh one each time.
        const attempt = reconnectAttempt.current++;
        reconnectTimer.current = window.setTimeout(() => {
          void connectProgress(analysisId);
        }, backoffMs(attempt));
      };
      ws.onopen = () => {
        reconnectAttempt.current = 0;
      };
    },
    [closeSocket, refreshAnalysis],
  );

  useEffect(() => () => closeSocket(), [closeSocket]);

  // Persist completed analyses to the front-end-only history (localStorage).
  // Cached hits count too: the article was analysed before and the user is
  // looking at it now. Dedup by URL keeps a rescan as a single entry.
  useEffect(() => {
    if (state.phase !== "completed" && state.phase !== "cached_success") return;
    if (!state.result?.analysis_id || !state.submittedUrl) return;
    setHistory(
      saveHistoryEntry({
        id: state.result.analysis_id,
        url: state.submittedUrl,
        title: state.result.title,
        misinformationLevel: state.result.misinformation_level,
        manipulationLevel: state.result.manipulation_level,
        scannedAt: state.result.scanned_at,
        publisherDomain: state.result.publisher_domain,
      }),
    );
  }, [state.phase, state.result, state.submittedUrl]);

  // Reload a saved analysis from the API (cached result, no new scan).
  const handleHistorySelect = useCallback(
    async (entry: HistoryEntry) => {
      closeSocket();
      // Record the URL as submitted so rescans and future saves have it.
      dispatch({ type: "SUBMIT", url: entry.url });
      try {
        const resp = await getAnalysis(entry.id);
        dispatch({ type: "SUBMIT_RESULT", resp });
      } catch {
        dispatch({ type: "ERROR", message: content.errorGeneric });
      }
    },
    [closeSocket],
  );

  const handleSubmit = useCallback(
    async (url: string) => {
      closeSocket();
      dispatch({ type: "SUBMIT", url });
      try {
        const { resp } = await submitUrl(url);
        dispatch({ type: "SUBMIT_RESULT", resp });
        if (
          (resp.status === "queued" || resp.status === "running") &&
          resp.analysis_id
        ) {
          void connectProgress(resp.analysis_id, resp.ticket);
        }
      } catch (e) {
        dispatch({
          type: "ERROR",
          message: e instanceof Error ? e.message : content.errorGeneric,
        });
      }
    },
    [closeSocket, connectProgress],
  );

  const handleRescan = useCallback(async () => {
    const s = stateRef.current;
    if (!s.analysisId || !s.cooldown) return;
    dispatch({ type: "RESCAN_REQUEST" });
    try {
      const { resp, httpStatus } = await reanalyze(s.analysisId);
      dispatch({ type: "RESCAN_RESULT", resp, httpStatus });
      if ((resp.status === "queued" || resp.status === "running") && resp.analysis_id) {
        void connectProgress(resp.analysis_id, resp.ticket);
      }
    } catch (e) {
      dispatch({
        type: "ERROR",
        message: e instanceof Error ? e.message : content.errorGeneric,
      });
    }
  }, [connectProgress]);

  const busy = state.phase === "validating";
  const inProgress = state.phase === "queued" || state.phase === "running";
  const showCachedResult =
    (state.phase === "cached_success" || state.phase === "completed") && state.result;
  const showRejection =
    (state.phase === "cached_rejection" || state.phase === "rejected") && state.result;

  return (
    <div className="app-shell">
      <aside className="sidebar">
        <div className="brand">{content.appTitle}</div>
        <p className="tagline">{content.appTagline}</p>
        <nav className="nav" aria-label={content.navLabel}>
          <button
            type="button"
            aria-current="page"
            onClick={() => document.getElementById("url-input")?.focus()}
          >
            <Icon name="analyze" />
            {content.navAnalyze}
          </button>
        </nav>
      </aside>

      <main className="main">
        <UrlForm onSubmit={handleSubmit} busy={busy} />

        {state.phase === "idle" && <HistoryList entries={history} onSelect={handleHistorySelect} />}

        {state.phase === "idle" && <p className="hint">{content.idleHint}</p>}

        {inProgress && <ProgressView state={state} />}

        {showCachedResult && state.result && (
          <ResultView
            result={state.result}
            cooldown={state.cooldown}
            onRescan={handleRescan}
          />
        )}

        {showRejection && state.result && (
          <RejectionPanel
            result={state.result}
            cooldown={state.cooldown}
            onRescan={handleRescan}
          />
        )}

        {state.phase === "blocked" && (
          <section className="panel" role="alert">
            <h2>{content.blockedTitle}</h2>
            <p>{content.blockedBody}</p>
          </section>
        )}

        {state.phase === "failed" && (
          <section className="panel panel--error" role="alert">
            <h2>{content.failedTitle}</h2>
            <p>{content.failedBody}</p>
          </section>
        )}

        {state.phase === "error" && (
          <p role="alert" className="field-error">
            {state.error ?? content.errorGeneric}
          </p>
        )}
      </main>

      <footer className="app-foot">
        <div className="app-foot__inner">
          <p className="app-foot__copyright">{content.footerCopyright}</p>
          <p className="app-foot__legal">{content.footerLegal}</p>
        </div>
      </footer>
    </div>
  );
}

/** Keeps AnalysisResponse import used for future snapshot typing. */
export type { AnalysisResponse };
