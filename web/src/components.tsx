// Presentational components. Untrusted values are rendered as text only;
// dangerouslySetInnerHTML is never used. Styling follows the Nexora design
// (dark theme, mono labels, accent bars); layout classes live in styles.css.

import { useEffect, useState } from "react";
import type { AnalysisResponse, Role, SourceDTO } from "./api";
import {
  changePassword,
  completeTOTPLogin,
  formatTimestamp,
  login,
  register,
  totpDisable,
  totpEnable,
  totpSetup,
} from "./api";
import { content } from "./content";
import type { HistoryEntry } from "./history";
import type { State } from "./stateMachine";

/* ---------- Icons (inline SVG; no sprite / no injected HTML) ---------- */

const ICON_PATHS = {
  analyze: (
    <>
      <circle cx="12" cy="12" r="9" />
      <circle cx="12" cy="12" r="3.5" />
    </>
  ),
  rescan: <path d="M19.5 12a7.5 7.5 0 1 1-2.2-5.3M19.5 4.5v4h-4" />,
  alert: (
    <>
      <circle cx="12" cy="12" r="9" />
      <path d="M12 7.5V13M12 16.5v.01" />
    </>
  ),
  warn: (
    <>
      <path d="M12 3.5 21.5 20h-19z" />
      <path d="M12 10v4.5M12 17.2v.01" />
    </>
  ),
  check: (
    <>
      <circle cx="12" cy="12" r="9" />
      <path d="m8 12.3 2.8 2.8 5.5-5.6" />
    </>
  ),
  person: (
    <>
      <circle cx="12" cy="12" r="9" />
      <circle cx="12" cy="10" r="2.5" />
      <path d="M7.5 17c1-2.4 2.7-3.3 4.5-3.3s3.5.9 4.5 3.3" />
    </>
  ),
  info: (
    <>
      <circle cx="12" cy="12" r="9" />
      <path d="M12 11v5M12 7.5v.01" />
    </>
  ),
  globe: (
    <>
      <circle cx="12" cy="12" r="9" />
      <path d="M3 12h18M12 3a15 15 0 0 1 0 18M12 3a15 15 0 0 0 0 18" />
    </>
  ),
} as const;

export type IconName = keyof typeof ICON_PATHS;

export function Icon({ name, className }: { name: IconName; className?: string }) {
  return (
    <svg className={className ?? "icon"} viewBox="0 0 24 24" aria-hidden="true" focusable="false">
      {ICON_PATHS[name]}
    </svg>
  );
}

/* ---------- Timestamp ---------- */

export function Timestamp({ iso, label }: { iso: string; label: string }) {
  return (
    <p className="timestamp">
      <span className="timestamp-label">{label}: </span>
      <time dateTime={iso}>{formatTimestamp(iso)}</time>
    </p>
  );
}

/* ---------- URL form ---------- */

export function UrlForm({ onSubmit, busy }: { onSubmit: (url: string) => void; busy: boolean }) {
  const [url, setUrl] = useState("");
  const [error, setError] = useState<string | null>(null);

  const handleSubmit = (e: React.FormEvent) => {
    e.preventDefault();
    const trimmed = url.trim();
    if (!/^https?:\/\/\S+$/i.test(trimmed)) {
      setError(content.invalidUrl);
      return;
    }
    setError(null);
    onSubmit(trimmed);
  };

  return (
    <form onSubmit={handleSubmit} className="url-form" noValidate aria-label={content.formLandmark}>
      <label htmlFor="url-input">{content.formLabel}</label>
      <div className="url-form-row">
        <input
          id="url-input"
          name="url"
          type="url"
          inputMode="url"
          autoComplete="url"
          placeholder={content.formPlaceholder}
          value={url}
          onChange={(e) => setUrl(e.target.value)}
          aria-describedby={error ? "url-error" : undefined}
          aria-invalid={error ? true : undefined}
          disabled={busy}
          required
        />
        <button type="submit" className="button" disabled={busy}>
          <Icon name="analyze" />
          {busy ? content.submittingButton : content.submitButton}
        </button>
      </div>
      {error && (
        <p id="url-error" role="alert" className="field-error">
          {error}
        </p>
      )}
    </form>
  );
}

/* ---------- History (landing page; front-end only, localStorage) ---------- */

export function HistoryList({
  entries,
  onSelect,
}: {
  entries: HistoryEntry[];
  onSelect: (entry: HistoryEntry) => void;
}) {
  if (entries.length === 0) return null;
  return (
    <section className="history" aria-label={content.historyTitle}>
      <h2 className="label">{content.historyTitle}</h2>
      <ul className="history__list">
        {entries.map((entry) => (
          <li key={entry.id}>
            <button type="button" className="history__item" onClick={() => onSelect(entry)}>
              <span className="history__title">{entry.title || entry.url}</span>
              <span className="history__meta">
                {entry.publisherDomain && <span>{entry.publisherDomain}</span>}
                {typeof entry.misinformationLevel === "number" && (
                  <span>
                    {content.misinformationLabel}: {entry.misinformationLevel}
                  </span>
                )}
                {typeof entry.manipulationLevel === "number" && (
                  <span>
                    {content.manipulationLabel}: {entry.manipulationLevel}
                  </span>
                )}
                {entry.scannedAt && <time dateTime={entry.scannedAt}>{formatTimestamp(entry.scannedAt)}</time>}
              </span>
            </button>
          </li>
        ))}
      </ul>
    </section>
  );
}

/* ---------- Progress stepper ---------- */

export function ProgressView({ state }: { state: State }) {
  const currentPhase = state.progress?.phase ?? "validating";
  const foundIndex = content.progressSteps.findIndex((s) => s.key === currentPhase);
  const currentIndex = foundIndex === -1 ? content.progressSteps.length - 1 : foundIndex;
  const host = state.progress?.current_source?.host;
  const visible = content.progressSteps.slice(0, currentIndex + 1);

  return (
    <section aria-live="polite" aria-label={content.progressLabel} className="progress">
      <ol className="progress-steps">
        {visible.map((step, i) => {
          const done = i < currentIndex;
          const active = i === currentIndex;
          return (
            <li key={step.key} className={done ? "step done" : "step active"}>
              <span className="step-icon" aria-hidden="true">
                {done ? "✓" : <span className="spinner" />}
              </span>
              <span className="step-label">{step.label}</span>
              {active && step.key === "analyzing_sources" && host && (
                <span className="step-detail"> — {host}</span>
              )}
              <span className="sr-only">
                {done ? ` (${content.progressStepDone})` : ` (${content.progressStepActive})`}
              </span>
            </li>
          );
        })}
      </ol>
    </section>
  );
}

/* ---------- Rescan ---------- */

export function RescanButton({
  cooldown,
  onRescan,
}: {
  cooldown: { rescanAvailableAt: string; rescanning: boolean };
  onRescan: () => void;
}) {
  const availableMs = new Date(cooldown.rescanAvailableAt).getTime();
  const [nowMs, setNowMs] = useState(() => Date.now());

  useEffect(() => {
    const remaining = availableMs - nowMs;
    if (remaining <= 0) return;
    const delay = Math.min(remaining + 50, 60_000);
    const t = setTimeout(() => setNowMs(Date.now()), delay);
    return () => clearTimeout(t);
  }, [nowMs, availableMs]);

  const eligible = nowMs >= availableMs;
  const disabled = !eligible || cooldown.rescanning;
  const buttonLabel = cooldown.rescanning ? content.rescanningLabel : content.rescanButton;
  const description = cooldown.rescanning
    ? null
    : !eligible
      ? `${content.rescanAvailableAtLabel} ${formatTimestamp(cooldown.rescanAvailableAt)}`
      : null;

  return (
    <div className="rescan">
      <button
        type="button"
        className="button"
        onClick={onRescan}
        disabled={disabled}
        aria-describedby={description ? "rescan-availability" : undefined}
      >
        <Icon name="rescan" />
        {buttonLabel}
      </button>
      {description && (
        <p id="rescan-availability" className="rescan-availability">
          {description}
        </p>
      )}
    </div>
  );
}

/* ---------- Score metric (label + value + bar) ---------- */

function Metric({ label, value }: { label: string; value: number }) {
  return (
    <div className="metric">
      <h3 className="label label--sm">{label}</h3>
      <span className="score">
        {value}
        <small>/100</small>
      </span>
      <div className="bar" role="img" aria-label={`${label}: ${value} out of 100`}>
        <span style={{ "--value": `${value}%` } as React.CSSProperties} />
      </div>
    </div>
  );
}

/* ---------- Political tone ---------- */

const TONE_STOPS = [
  { value: -2, label: "Far-left" },
  { value: -1, label: "Left" },
  { value: 0, label: "Center" },
  { value: 1, label: "Right" },
  { value: 2, label: "Far-right" },
] as const;

function toneLabel(biasValue: number | null | undefined, biasApplicable: boolean): string {
  if (!biasApplicable || biasValue === null || biasValue === undefined) return content.neutralLabel;
  return content.biasLabels[String(biasValue)] ?? content.biasLabels["0"];
}

function ToneScale({
  biasValue,
  biasApplicable,
}: {
  biasValue?: number | null;
  biasApplicable: boolean;
}) {
  const neutral = !biasApplicable || biasValue === null || biasValue === undefined;
  const active = neutral ? null : biasValue;
  return (
    <section className={`section tone${neutral ? " tone--neutral" : ""}`} aria-label={content.politicalToneTitle}>
      <h2 className="label">{content.politicalToneTitle}</h2>
      <p className="tone__now">
        <Icon name="person" />
        {toneLabel(biasValue, biasApplicable)}
      </p>
      <div className="scale" role="list" aria-label={content.politicalToneTitle}>
        {TONE_STOPS.map((s) => (
          <span
            key={s.value}
            className="stop"
            role="listitem"
            aria-current={!neutral && active === s.value ? "true" : undefined}
          >
            {s.label}
          </span>
        ))}
      </div>
      <div className="neutral">
        <span className="pill" aria-current={neutral ? "true" : undefined}>
          {content.neutralLabel}
        </span>
        <small>{content.neutralHint}</small>
      </div>
      <p className="tone__note">{content.scoreExplanations.bias}</p>
    </section>
  );
}

/* ---------- Why this assessment (renders the AI rationale) ---------- */

const RATIONALE_COLLAPSE_CHARS = 200;

function RationaleSection({ text }: { text: string }) {
  const [expanded, setExpanded] = useState(false);
  const isLong = text.length > RATIONALE_COLLAPSE_CHARS;
  const clamped = isLong && !expanded;
  return (
    <section className="section" aria-label={content.rationaleTitle}>
      <h2 className="label">{content.rationaleTitle}</h2>
      <div className="findings">
        <div className="finding finding--info">
          <Icon name="info" />
          <div>
            <p className={clamped ? "rationale-text clamped" : "rationale-text"}>{text}</p>
            {isLong && (
              <button
                type="button"
                className="rationale-toggle"
                onClick={() => setExpanded((e) => !e)}
                aria-expanded={expanded}
              >
                {expanded ? content.rationaleShowLess : content.rationaleShowMore}
                <span aria-hidden="true">{expanded ? " ▲" : " ▼"}</span>
              </button>
            )}
          </div>
        </div>
      </div>
    </section>
  );
}

/* ---------- Sources ---------- */

function SourcesList({ sources }: { sources: SourceDTO[] }) {
  if (sources.length === 0) return null;
  return (
    <section className="section" aria-label={content.sourcesTitle}>
      <h2 className="label">
        {content.sourcesTitle} ({sources.length})
      </h2>
      <ol className="sources">
        {sources.map((s, i) => (
          <li key={`${s.url}-${i}`} className="source">
            <a href={s.url} rel="noopener noreferrer nofollow" target="_blank">
              {s.url}
            </a>
            {s.fetch_status === "fetched" ? (
              <span className={`tag tag--${s.role}`}>{s.role}</span>
            ) : (
              <span className="source-status">{s.fetch_status}</span>
            )}
          </li>
        ))}
      </ol>
    </section>
  );
}

/* ---------- Publisher reputation ---------- */

/** Publisher site icon, served same-origin by the backend (which fetches it
 * through the SSRF-safe fetcher, validates it is an image, and caches it).
 * Falls back to the globe icon when the site has no icon or loading fails.
 * Decorative: the domain name is adjacent text, so alt is empty. */
function PublisherFavicon({ domain }: { domain: string }) {
  const [failed, setFailed] = useState(false);
  if (failed) {
    return <Icon name="globe" className="publisher__logo" />;
  }
  return (
    <img
      className="publisher__logo publisher__favicon"
      src={`/api/publishers/${encodeURIComponent(domain)}/favicon`}
      alt=""
      loading="lazy"
      referrerPolicy="no-referrer"
      onError={() => setFailed(true)}
    />
  );
}

function PublisherCard({ result }: { result: AnalysisResponse }) {
  const hasInfo =
    result.publisher_description ||
    (result.publisher_leaning && result.publisher_leaning !== "unknown");
  if (!hasInfo) return null;
  const domain = result.publisher_domain ?? "";
  return (
    <section className="section publisher" aria-label={content.publisherReputationTitle}>
      <h2 className="label">{content.publisherReputationTitle}</h2>
      {domain && (
        <div className="publisher__head">
          <PublisherFavicon domain={domain} />
          <div>
            <strong className="publisher__name">{domain}</strong>
            <span className="publisher__domain">{domain}</span>
          </div>
        </div>
      )}
      {result.publisher_description && <p className="publisher__desc">{result.publisher_description}</p>}
      {result.publisher_leaning && result.publisher_leaning !== "unknown" && (
        <p className="publisher__desc">
          <strong>{content.publisherLeaningLabel}:</strong> {result.publisher_leaning}
        </p>
      )}
      {result.publisher_evidence_url && (
        <p className="publisher__source">
          {content.publisherEvidenceLabel}:{" "}
          <a href={result.publisher_evidence_url} rel="noopener noreferrer nofollow" target="_blank">
            {result.publisher_evidence_url}
          </a>
        </p>
      )}
    </section>
  );
}

/* ---------- Result (two-column results grid) ---------- */

export function ResultView({
  result,
  cooldown,
  onRescan,
}: {
  result: AnalysisResponse;
  cooldown: State["cooldown"];
  onRescan: () => void;
}) {
  const source = result.publisher_domain ?? "";
  return (
    <div className="results">
      <div className="col col--left">
        <section className="section">
          <h2 className="label">{content.analysisResultLabel}</h2>
          {result.title && <h1 className="result-title">{result.title}</h1>}
          <p className="meta">
            {source && <span>{source}</span>}
            {result.category && (
              <>
                <i aria-hidden="true" />
                <span>{result.category}</span>
              </>
            )}
            {result.scanned_at && (
              <>
                <i aria-hidden="true" />
                <span>
                  <time dateTime={result.scanned_at}>{formatTimestamp(result.scanned_at)}</time>
                </span>
              </>
            )}
          </p>
        </section>

        <section className="section section--metrics" aria-label={content.scoresTitle}>
          <div className="metrics">
            {typeof result.misinformation_level === "number" && (
              <Metric label={content.misinformationLabel} value={result.misinformation_level} />
            )}
            {typeof result.manipulation_level === "number" && (
              <Metric label={content.manipulationLabel} value={result.manipulation_level} />
            )}
            <div className="metric metric--tone">
              <Icon name="person" />
              <div>
                <h3 className="label label--sm">{content.politicalToneTitle}</h3>
                <strong>{toneLabel(result.bias_value, result.bias_applicable)}</strong>
              </div>
            </div>
          </div>
        </section>

        {result.rationale && <RationaleSection text={result.rationale} />}
        <SourcesList sources={result.sources ?? []} />

        <p className="disclaimer">{content.disclaimer}</p>
        {result.content_changed && <p className="content-changed">{content.contentChanged}</p>}
        {cooldown && <RescanButton cooldown={cooldown} onRescan={onRescan} />}
      </div>

      <div className="col col--right">
        <PublisherCard result={result} />
        <ToneScale biasValue={result.bias_value} biasApplicable={result.bias_applicable} />
      </div>
    </div>
  );
}

/* ---------- Rejection panel ---------- */

export function RejectionPanel({
  result,
  cooldown,
  onRescan,
}: {
  result: AnalysisResponse;
  cooldown: State["cooldown"];
  onRescan: () => void;
}) {
  return (
    <section className="panel" aria-label={content.rejectionTitle}>
      <h2>{content.rejectionTitle}</h2>
      {result.rejection_message && <p>{result.rejection_message}</p>}
      {(result.rejection_reason || result.rejection_detail) && (
        <div className="panel__tech">
          <span className="panel__tech-label">{content.technicalReasonLabel}</span>
          {result.rejection_reason && <code className="panel__tech-code">{result.rejection_reason}</code>}
          {result.rejection_detail && <code className="panel__tech-detail">{result.rejection_detail}</code>}
        </div>
      )}
      {result.attempted_at && <Timestamp iso={result.attempted_at} label={content.attemptedAtLabel} />}
      <p>{content.rejectionExplain}</p>
      {cooldown && <RescanButton cooldown={cooldown} onRescan={onRescan} />}
    </section>
  );
}

/* ---------- Accounts, sessions, 2FA, quotas (PLAN.md §9b) ---------- */

/** AuthInfo is the resolved identity + quota state shown in the UI. */
export interface AuthInfo {
  loaded: boolean;
  authenticated: boolean;
  email?: string;
  role: Role;
  totpEnabled: boolean;
  quotaUsed: number;
  quotaLimit: number; // 0 = unlimited
  quotaResetAt?: string;
}

/** QuotaText renders the daily quota line for the current identity. */
export function QuotaText({ auth }: { auth: AuthInfo }) {
  if (!auth.loaded) return null;
  if (auth.quotaLimit === 0) {
    return <span className="auth__quota">{content.quotaUnlimited}</span>;
  }
  const text = auth.authenticated
    ? content.quotaUser(auth.quotaUsed, auth.quotaLimit)
    : content.quotaAnonymous(auth.quotaUsed, auth.quotaLimit);
  return (
    <span className="auth__quota">
      {text}
      {auth.quotaResetAt && (
        <span className="auth__quota-reset"> · {content.quotaResetsAt(formatTimestamp(auth.quotaResetAt))}</span>
      )}
    </span>
  );
}

/** AuthBar is the sidebar account section: status, quota, and actions. */
export function AuthBar({
  auth,
  onSignIn,
  onRegister,
  onAccount,
  onSignOut,
}: {
  auth: AuthInfo;
  onSignIn: () => void;
  onRegister: () => void;
  onAccount: () => void;
  onSignOut: () => void;
}) {
  return (
    <div className="auth" aria-label={content.accountTitle}>
      {auth.authenticated ? (
        <>
          <p className="auth__email">{auth.email}</p>
          <p className="auth__role">
            {content.roleLabel}: {content.roleNames[auth.role] ?? auth.role}
          </p>
          <QuotaText auth={auth} />
          <div className="auth__actions">
            <button type="button" className="button button--small" onClick={onAccount}>
              {content.account}
            </button>
            <button type="button" className="button button--small" onClick={onSignOut}>
              {content.signOut}
            </button>
          </div>
        </>
      ) : (
        <>
          <QuotaText auth={auth} />
          <div className="auth__actions">
            <button type="button" className="button button--small" onClick={onSignIn}>
              {content.signIn}
            </button>
            <button type="button" className="button button--small" onClick={onRegister}>
              {content.register}
            </button>
          </div>
        </>
      )}
    </div>
  );
}

/** Modal shell: overlay + dialog with Escape-to-close and labelled title. */
function Modal({ title, onClose, children }: { title: string; onClose: () => void; children: React.ReactNode }) {
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") onClose();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [onClose]);
  return (
    <div className="modal-overlay" onClick={onClose}>
      <div
        className="modal"
        role="dialog"
        aria-modal="true"
        aria-label={title}
        onClick={(e) => e.stopPropagation()}
      >
        <div className="modal__head">
          <h2 className="modal__title">{title}</h2>
          <button type="button" className="modal__close" aria-label={content.closeLabel} onClick={onClose}>
            ×
          </button>
        </div>
        {children}
      </div>
    </div>
  );
}

/** AuthModal handles sign-in and registration, including the TOTP step. */
export function AuthModal({
  mode,
  onClose,
  onAuthenticated,
  onSwitchMode,
}: {
  mode: "login" | "register";
  onClose: () => void;
  onAuthenticated: () => void;
  onSwitchMode: (mode: "login" | "register") => void;
}) {
  const [step, setStep] = useState<"credentials" | "totp">("credentials");
  const [email, setEmail] = useState("");
  const [password, setPassword] = useState("");
  const [confirm, setConfirm] = useState("");
  const [pendingToken, setPendingToken] = useState("");
  const [code, setCode] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);

  const submitCredentials = async (e: React.FormEvent) => {
    e.preventDefault();
    setError("");
    if (mode === "register" && password !== confirm) {
      setError(content.passwordMismatch);
      return;
    }
    setBusy(true);
    try {
      if (mode === "register") {
        await register(email, password);
        onAuthenticated();
        onClose();
        return;
      }
      const res = await login(email, password);
      if (res.status === "totp_required" && res.pending_token) {
        setPendingToken(res.pending_token);
        setStep("totp");
        return;
      }
      onAuthenticated();
      onClose();
    } catch (err) {
      setError(err instanceof Error ? err.message : content.authErrorGeneric);
    } finally {
      setBusy(false);
    }
  };

  const submitTOTP = async (e: React.FormEvent) => {
    e.preventDefault();
    setError("");
    setBusy(true);
    try {
      await completeTOTPLogin(pendingToken, code);
      onAuthenticated();
      onClose();
    } catch (err) {
      setError(err instanceof Error ? err.message : content.authErrorGeneric);
    } finally {
      setBusy(false);
    }
  };

  return (
    <Modal
      title={step === "totp" ? content.totpStepTitle : mode === "login" ? content.loginTitle : content.registerTitle}
      onClose={onClose}
    >
      {step === "totp" ? (
        <form onSubmit={submitTOTP} className="modal__form">
          <p className="modal__hint">{content.totpStepBody}</p>
          <label className="field">
            <span>{content.totpCodeLabel}</span>
            <input
              type="text"
              inputMode="numeric"
              autoComplete="one-time-code"
              value={code}
              onChange={(e) => setCode(e.target.value)}
              autoFocus
              required
            />
          </label>
          {error && <p role="alert" className="field-error">{error}</p>}
          <div className="modal__actions">
            <button type="button" className="button" onClick={() => setStep("credentials")} disabled={busy}>
              {content.backToLogin}
            </button>
            <button type="submit" className="button button--primary" disabled={busy}>
              {content.totpSubmit}
            </button>
          </div>
        </form>
      ) : (
        <form onSubmit={submitCredentials} className="modal__form">
          <label className="field">
            <span>{content.emailLabel}</span>
            <input
              type="email"
              autoComplete="email"
              value={email}
              onChange={(e) => setEmail(e.target.value)}
              autoFocus
              required
            />
          </label>
          <label className="field">
            <span>{content.passwordLabel}</span>
            <input
              type="password"
              autoComplete={mode === "login" ? "current-password" : "new-password"}
              value={password}
              onChange={(e) => setPassword(e.target.value)}
              required
              minLength={12}
            />
          </label>
          {mode === "register" && (
            <>
              <label className="field">
                <span>{content.confirmPasswordLabel}</span>
                <input
                  type="password"
                  autoComplete="new-password"
                  value={confirm}
                  onChange={(e) => setConfirm(e.target.value)}
                  required
                  minLength={12}
                />
              </label>
              <p className="modal__hint">{content.passwordHint}</p>
            </>
          )}
          {error && <p role="alert" className="field-error">{error}</p>}
          <div className="modal__actions">
            <button
              type="button"
              className="button button--link"
              onClick={() => onSwitchMode(mode === "login" ? "register" : "login")}
              disabled={busy}
            >
              {mode === "login" ? content.noAccount : content.haveAccount}
            </button>
            <button type="submit" className="button button--primary" disabled={busy}>
              {mode === "login" ? content.loginSubmit : content.registerSubmit}
            </button>
          </div>
        </form>
      )}
    </Modal>
  );
}

/** AccountModal shows profile, quota, 2FA management, and password change. */
export function AccountModal({
  auth,
  onClose,
  onChanged,
}: {
  auth: AuthInfo;
  onClose: () => void;
  onChanged: () => void;
}) {
  const [setup, setSetup] = useState<{ secret: string; uri: string } | null>(null);
  const [setupCode, setSetupCode] = useState("");
  const [recoveryCodes, setRecoveryCodes] = useState<string[] | null>(null);
  const [disableVerification, setDisableVerification] = useState("");
  const [oldPassword, setOldPassword] = useState("");
  const [newPassword, setNewPassword] = useState("");
  const [confirmNew, setConfirmNew] = useState("");
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");
  const [busy, setBusy] = useState(false);

  const run = async (fn: () => Promise<void>) => {
    setError("");
    setNotice("");
    setBusy(true);
    try {
      await fn();
    } catch (err) {
      setError(err instanceof Error ? err.message : content.authErrorGeneric);
    } finally {
      setBusy(false);
    }
  };

  const startSetup = () =>
    run(async () => {
      const res = await totpSetup();
      setSetup({ secret: res.secret, uri: res.otpauth_uri });
    });

  const enableTOTP = () =>
    run(async () => {
      const res = await totpEnable(setupCode);
      setRecoveryCodes(res.recovery_codes);
      setSetup(null);
      setSetupCode("");
      onChanged();
    });

  const disableTOTP = () =>
    run(async () => {
      await totpDisable(disableVerification);
      setDisableVerification("");
      onChanged();
    });

  const submitPasswordChange = () =>
    run(async () => {
      if (newPassword !== confirmNew) {
        setError(content.passwordMismatch);
        return;
      }
      await changePassword(oldPassword, newPassword);
      setOldPassword("");
      setNewPassword("");
      setConfirmNew("");
      setNotice(content.passwordChanged);
    });

  return (
    <Modal title={content.accountTitle} onClose={onClose}>
      <div className="modal__body">
        {recoveryCodes ? (
          <section className="account__section">
            <h3>{content.recoveryCodesTitle}</h3>
            <p className="modal__hint">{content.recoveryCodesBody}</p>
            <ul className="recovery-codes">
              {recoveryCodes.map((c) => (
                <li key={c}>
                  <code>{c}</code>
                </li>
              ))}
            </ul>
            <div className="modal__actions">
              <button
                type="button"
                className="button button--primary"
                onClick={() => {
                  setRecoveryCodes(null);
                  onClose();
                }}
              >
                {content.recoveryCodesDone}
              </button>
            </div>
          </section>
        ) : (
          <>
            <section className="account__section">
              <h3>{content.accountTitle}</h3>
              <p>
                <strong>{content.emailLabel}:</strong> {auth.email}
              </p>
              <p>
                <strong>{content.roleLabel}:</strong> {content.roleNames[auth.role] ?? auth.role}
              </p>
              <p>
                <QuotaText auth={auth} />
              </p>
              {auth.role === "admin" && !auth.totpEnabled && (
                <p role="alert" className="field-error">
                  {content.adminTotpWarning}
                </p>
              )}
            </section>

            <section className="account__section">
              <h3>{content.securityTitle}</h3>
              <p>{auth.totpEnabled ? content.totpStatusEnabled : content.totpStatusDisabled}</p>
              {error && <p role="alert" className="field-error">{error}</p>}
              {notice && <p role="status" className="field-ok">{notice}</p>}
              {!auth.totpEnabled && !setup && (
                <button type="button" className="button" onClick={startSetup} disabled={busy}>
                  {content.totpSetupButton}
                </button>
              )}
              {!auth.totpEnabled && setup && (
                <div className="account__setup">
                  <p className="modal__hint">{content.totpSetupStepBody}</p>
                  <p>
                    <strong>{content.totpSecretLabel}:</strong> <code>{setup.secret}</code>
                  </p>
                  <p>
                    <a href={setup.uri} target="_blank" rel="noopener noreferrer">
                      {content.totpLinkLabel}
                    </a>
                  </p>
                  <label className="field">
                    <span>{content.totpCodeLabel}</span>
                    <input
                      type="text"
                      inputMode="numeric"
                      autoComplete="one-time-code"
                      value={setupCode}
                      onChange={(e) => setSetupCode(e.target.value)}
                      required
                    />
                  </label>
                  <button type="button" className="button button--primary" onClick={enableTOTP} disabled={busy}>
                    {content.totpEnableSubmit}
                  </button>
                </div>
              )}
              {auth.totpEnabled && (
                <div className="account__setup">
                  <p className="modal__hint">{content.totpDisableHint}</p>
                  <label className="field">
                    <span>{content.passwordLabel} / {content.totpCodeLabel}</span>
                    <input
                      type="text"
                      value={disableVerification}
                      onChange={(e) => setDisableVerification(e.target.value)}
                    />
                  </label>
                  <button type="button" className="button" onClick={disableTOTP} disabled={busy}>
                    {content.totpDisableButton}
                  </button>
                </div>
              )}
            </section>

            <section className="account__section">
              <h3>{content.changePasswordTitle}</h3>
              <label className="field">
                <span>{content.currentPasswordLabel}</span>
                <input
                  type="password"
                  autoComplete="current-password"
                  value={oldPassword}
                  onChange={(e) => setOldPassword(e.target.value)}
                />
              </label>
              <label className="field">
                <span>{content.newPasswordLabel}</span>
                <input
                  type="password"
                  autoComplete="new-password"
                  value={newPassword}
                  onChange={(e) => setNewPassword(e.target.value)}
                  minLength={12}
                />
              </label>
              <label className="field">
                <span>{content.confirmPasswordLabel}</span>
                <input
                  type="password"
                  autoComplete="new-password"
                  value={confirmNew}
                  onChange={(e) => setConfirmNew(e.target.value)}
                  minLength={12}
                />
              </label>
              <button type="button" className="button" onClick={submitPasswordChange} disabled={busy}>
                {content.changePasswordSubmit}
              </button>
            </section>
          </>
        )}
      </div>
    </Modal>
  );
}

/** QuotaNotice is the 429 panel shown under the URL form. */
export function QuotaNotice({
  limit,
  used,
  resetAt,
  onSignIn,
  onClose,
}: {
  limit: number;
  used: number;
  resetAt?: string;
  onSignIn: () => void;
  onClose: () => void;
}) {
  return (
    <section className="panel panel--warn quota-notice" role="alert">
      <h2>{content.rateLimitedTitle}</h2>
      <p>{content.rateLimitedBody(limit, resetAt ? formatTimestamp(resetAt) : "")}</p>
      <p className="modal__hint">
        {content.quotaUser(used, limit)}
      </p>
      <div className="modal__actions">
        <button type="button" className="button button--primary" onClick={onSignIn}>
          {content.signIn}
        </button>
        <button type="button" className="button" onClick={onClose}>
          {content.closeLabel}
        </button>
      </div>
    </section>
  );
}
