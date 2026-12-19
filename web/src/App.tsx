import { useCallback, useEffect, useReducer, useRef, useState } from "react";
import {
  fetchMe,
  getAnalysis,
  issueTicket,
  logout,
  reanalyze,
  submitUrl,
  type AnalysisResponse,
  type ProgressEvent,
} from "./api";
import {
  AccountModal,
  AuthBar,
  AuthModal,
  HistoryList,
  Icon,
  ProgressView,
  QuotaNotice,
  RejectionPanel,
  ResultView,
  UrlForm,
  type AuthInfo,
} from "./components";
import { content } from "./content";
import { loadHistory, saveHistoryEntry, type HistoryEntry } from "./history";
import { analysisIdFromPath, pushAnalysis, pushHome } from "./router";
import { initialState, reducer, type State } from "./stateMachine";

const WS_BASE = `${location.protocol === "https:" ? "wss" : "ws"}://${location.host}/ws`;

/** Anonymous auth state shown before /api/auth/me resolves. */
const anonymousAuth: AuthInfo = {
  loaded: false,
  authenticated: false,
  role: "anonymous",
  totpEnabled: false,
  quotaUsed: 0,
  quotaLimit: 0,
};

/** Bounded exponential backoff for WebSocket reconnects. */
function backoffMs(attempt: number): number {
  const base = Math.min(1000 * 2 ** attempt, 30_000);
  return base + Math.floor(Math.random() * 500);
}

export default function App() {
  const [state, dispatch] = useReducer(reducer, initialState);
  const [history, setHistory] = useState<HistoryEntry[]>(() => loadHistory());
  const [auth, setAuth] = useState<AuthInfo>(anonymousAuth);
  const [authModal, setAuthModal] = useState<"login" | "register" | null>(null);
  const [accountOpen, setAccountOpen] = useState(false);
  const [quotaNotice, setQuotaNotice] = useState<{ limit: number; used: number; resetAt?: string } | null>(null);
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

  /** Refreshes the identity + quota state from the backend (authoritative). */
  const refreshMe = useCallback(async () => {
    try {
      const me = await fetchMe();
      setAuth({
        loaded: true,
        authenticated: me.authenticated,
        email: me.email,
        role: me.role,
        totpEnabled: me.totp_enabled,
        quotaUsed: me.quota_used,
        quotaLimit: me.quota_limit,
        quotaResetAt: me.quota_reset_at,
      });
    } catch {
      setAuth({ ...anonymousAuth, loaded: true });
    }
  }, []);

  // Initial identity load ( StrictMode-safe: double fetch is idempotent ).
  useEffect(() => {
    void refreshMe();
  }, [refreshMe]);

  const handleSignOut = useCallback(async () => {
    try {
      await logout();
    } catch {
      // Even on network failure the local state returns to anonymous.
    }
    setAccountOpen(false);
    await refreshMe();
  }, [refreshMe]);

  /** Loads an existing analysis by id (shared link, history entry, or browser
   * navigation). Never starts a new scan; follows live progress when the
   * analysis is still queued/running. */
  const openAnalysis = useCallback(
    async (id: string, url?: string) => {
      closeSocket();
      dispatch({ type: "LOAD_REQUEST", url });
      try {
        const resp = await getAnalysis(id);
        dispatch({ type: "SUBMIT_RESULT", resp });
        if ((resp.status === "queued" || resp.status === "running") && resp.analysis_id) {
          void connectProgress(resp.analysis_id, resp.ticket);
        }
      } catch {
        dispatch({ type: "ERROR", message: content.errorGeneric });
      }
    },
    [closeSocket, connectProgress],
  );

  // Deep link: open the analysis named in the URL on first load. The ref
  // guard keeps StrictMode's double effect invocation from loading twice.
  const initialLoadDone = useRef(false);
  useEffect(() => {
    if (initialLoadDone.current) return;
    initialLoadDone.current = true;
    const id = analysisIdFromPath(window.location.pathname);
    if (id) void openAnalysis(id);
  }, [openAnalysis]);

  // Browser back/forward: mirror the URL into the state machine.
  useEffect(() => {
    const onPopState = () => {
      const id = analysisIdFromPath(window.location.pathname);
      if (id) {
        void openAnalysis(id);
      } else {
        closeSocket();
        dispatch({ type: "RESET" });
      }
    };
    window.addEventListener("popstate", onPopState);
    return () => window.removeEventListener("popstate", onPopState);
  }, [openAnalysis, closeSocket]);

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

  // Reload a saved analysis from the API (cached result, no new scan) and
  // make it shareable via its own URL.
  const handleHistorySelect = useCallback(
    (entry: HistoryEntry) => {
      pushAnalysis(entry.id);
      void openAnalysis(entry.id, entry.url);
    },
    [openAnalysis],
  );

  // Sidebar navigation returns to the landing page.
  const handleNavHome = useCallback(() => {
    closeSocket();
    dispatch({ type: "RESET" });
    pushHome();
    document.getElementById("url-input")?.focus();
  }, [closeSocket]);

  const handleSubmit = useCallback(
    async (url: string) => {
      closeSocket();
      setQuotaNotice(null);
      dispatch({ type: "SUBMIT", url });
      try {
        const { resp, httpStatus } = await submitUrl(url);
        if (httpStatus === 429) {
          // Daily quota exhausted: show the notice instead of an analysis.
          dispatch({ type: "RESET" });
          setQuotaNotice({
            limit: resp.quota_limit ?? 0,
            used: resp.quota_used ?? 0,
            resetAt: resp.quota_reset_at,
          });
          void refreshMe();
          return;
        }
        dispatch({ type: "SUBMIT_RESULT", resp });
        if (resp.analysis_id) pushAnalysis(resp.analysis_id);
        if (
          (resp.status === "queued" || resp.status === "running") &&
          resp.analysis_id
        ) {
          void connectProgress(resp.analysis_id, resp.ticket);
        }
        // Real work started: the quota counter moved; refresh the display.
        if (resp.status === "queued" || resp.status === "running") {
          void refreshMe();
        }
      } catch (e) {
        pushHome();
        dispatch({
          type: "ERROR",
          message: e instanceof Error ? e.message : content.errorGeneric,
        });
      }
    },
    [closeSocket, connectProgress, refreshMe],
  );

  const handleRescan = useCallback(async () => {
    const s = stateRef.current;
    if (!s.analysisId || !s.cooldown) return;
    dispatch({ type: "RESCAN_REQUEST" });
    try {
      const { resp, httpStatus } = await reanalyze(s.analysisId);
      dispatch({ type: "RESCAN_RESULT", resp, httpStatus });
      if ((resp.status === "queued" || resp.status === "running") && resp.analysis_id) {
        // A rescan supersedes the previous record with a new analysis id.
        pushAnalysis(resp.analysis_id);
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
            aria-current={state.phase === "idle" ? "page" : undefined}
            onClick={handleNavHome}
          >
            <Icon name="analyze" />
            {content.navAnalyze}
          </button>
        </nav>
        <AuthBar
          auth={auth}
          onSignIn={() => setAuthModal("login")}
          onRegister={() => setAuthModal("register")}
          onAccount={() => setAccountOpen(true)}
          onSignOut={() => void handleSignOut()}
        />
      </aside>

      <main className="main">
        <UrlForm onSubmit={handleSubmit} busy={busy} />

        {quotaNotice && (
          <QuotaNotice
            limit={quotaNotice.limit}
            used={quotaNotice.used}
            resetAt={quotaNotice.resetAt}
            onSignIn={() => setAuthModal("login")}
            onClose={() => setQuotaNotice(null)}
          />
        )}

        {state.phase === "idle" && <HistoryList entries={history} onSelect={handleHistorySelect} />}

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

      {authModal && (
        <AuthModal
          mode={authModal}
          onClose={() => setAuthModal(null)}
          onAuthenticated={() => void refreshMe()}
          onSwitchMode={(mode) => setAuthModal(mode)}
        />
      )}
      {accountOpen && auth.authenticated && (
        <AccountModal auth={auth} onClose={() => setAccountOpen(false)} onChanged={() => void refreshMe()} />
      )}
    </div>
  );
}

/** Keeps AnalysisResponse import used for future snapshot typing. */
export type { AnalysisResponse };
