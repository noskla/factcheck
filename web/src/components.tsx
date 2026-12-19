// Presentational components. Untrusted values are rendered as text only;
// dangerouslySetInnerHTML is never used.

import { useEffect, useState } from "react";
import type { AnalysisResponse } from "./api";
import { formatTimestamp } from "./api";
import { content } from "./content";
import type { State } from "./stateMachine";

/** Semantic timestamp rendered to the minute with visible timezone. */
export function Timestamp({ iso, label }: { iso: string; label: string }) {
  return (
    <p className="timestamp">
      <span className="timestamp-label">{label}: </span>
      <time dateTime={iso}>{formatTimestamp(iso)}</time>
    </p>
  );
}

/** URL submission form with client-side validation that does not replace
 * backend validation. */
export function UrlForm({
  onSubmit,
  busy,
}: {
  onSubmit: (url: string) => void;
  busy: boolean;
}) {
  const [url, setUrl] = useState("");
  const [error, setError] = useState<string | null>(null);

  const handleSubmit = (e: React.FormEvent) => {
    e.preventDefault();
    const trimmed = url.trim();
    // Conservative client-side check; the backend remains authoritative.
    if (!/^https?:\/\/\S+$/i.test(trimmed)) {
      setError(content.invalidUrl);
      return;
    }
    setError(null);
    onSubmit(trimmed);
  };

  return (
    <form onSubmit={handleSubmit} className="url-form" noValidate>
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
        <button type="submit" disabled={busy}>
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

/** Rescan button rendered on every cached page. The backend is authoritative
 * for eligibility: the button uses the server-provided rescan_available_at
 * instant only to toggle its disabled display state, and the server rechecks
 * authorization, rate limits, and cooldown on every click. */
export function RescanButton({
  cooldown,
  onRescan,
}: {
  cooldown: { rescanAvailableAt: string; rescanning: boolean };
  onRescan: () => void;
}) {
  const availableMs = new Date(cooldown.rescanAvailableAt).getTime();
  const [nowMs, setNowMs] = useState(() => Date.now());

  // Re-evaluate the display state as time passes so the button enables
  // exactly at the boundary without a reload.
  useEffect(() => {
    const remaining = availableMs - nowMs;
    if (remaining <= 0) return;
    // Check at most once a minute; also schedule the exact boundary.
    const delay = Math.min(remaining + 50, 60_000);
    const t = setTimeout(() => setNowMs(Date.now()), delay);
    return () => clearTimeout(t);
  }, [nowMs, availableMs]);

  const eligible = nowMs >= availableMs;
  const disabled = !eligible || cooldown.rescanning;

  // The button keeps a stable action label; the availability instant is shown
  // exactly once, in the description below (wired via aria-describedby), so
  // the same information is never rendered twice.
  const buttonLabel = cooldown.rescanning ? content.rescanningLabel : content.rescanButton;
  const description = cooldown.rescanning
    ? null // the button label already says "Rescan in progress…"
    : !eligible
      ? `${content.rescanAvailableAtLabel} ${formatTimestamp(cooldown.rescanAvailableAt)}`
      : null;

  return (
    <div className="rescan">
      <button
        type="button"
        onClick={onRescan}
        disabled={disabled}
        aria-describedby={description ? "rescan-availability" : undefined}
      >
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

/** Step-by-step progress, like Mistral/ChatGPT: a vertical stepper where each
 * reached step appears below the previous one. Completed steps show a
 * checkmark, the current step shows a spinner with any live detail (source
 * count / host). Future steps are not rendered until reached. The whole
 * stepper is hidden once a terminal event arrives and the assessment shows.
 * Announced via aria-live="polite". */
export function ProgressView({ state }: { state: State }) {
  const currentPhase = state.progress?.phase ?? "validating";
  const foundIndex = content.progressSteps.findIndex((s) => s.key === currentPhase);
  // Unknown/terminal phase: keep the last reached step rather than resetting.
  const currentIndex = foundIndex === -1 ? content.progressSteps.length - 1 : foundIndex;
  const completed = state.progress?.completed_sources;
  const limit = state.progress?.source_limit ?? state.result?.source_limit;
  const host = state.progress?.current_source?.host;

  // Progressive reveal: render steps up to and including the current one.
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
              {active && step.key === "analyzing_sources" && typeof completed === "number" && (
                <span className="step-detail">
                  {" "}
                  — {completed}
                  {typeof limit === "number" ? ` / ${limit}` : ""} sources
                  {host ? ` (${host})` : ""}
                </span>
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

function ScoreBar({ label, value, explanation }: { label: string; value: number; explanation: string }) {
  return (
    <div className="score">
      <div className="score-header">
        <span id={`${label}-label`}>{label}</span>
        <span className="score-value" aria-labelledby={`${label}-label`}>
          {value}/100
        </span>
      </div>
      <div
        className="score-track"
        role="img"
        aria-label={`${label}: ${value} out of 100`}
      >
        <div className="score-fill" style={{ width: `${value}%` }} />
      </div>
      <p className="score-explanation">{explanation}</p>
    </div>
  );
}

/** Long rationales are clamped to a few lines with a clickable toggle that
 * expands to the full text — the reasoning is never cut off. Shorter
 * rationales render in full with no toggle. */
const RATIONALE_COLLAPSE_CHARS = 200;

function Rationale({ text }: { text: string }) {
  const [expanded, setExpanded] = useState(false);
  const isLong = text.length > RATIONALE_COLLAPSE_CHARS;
  const clamped = isLong && !expanded;
  return (
    <div className="rationale">
      <h3>{content.rationaleTitle}</h3>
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
  );
}

/** Successful result: scores with explanations, original scan time, edit
 * disclaimer, sources, and publisher reputation kept separate. */
export function ResultView({
  result,
  cooldown,
  onRescan,
}: {
  result: AnalysisResponse;
  cooldown: State["cooldown"];
  onRescan: () => void;
}) {
  return (
    <section className="result" aria-label={content.scoresTitle}>
      <h2>{content.scoresTitle}</h2>
      {result.scanned_at && <Timestamp iso={result.scanned_at} label={content.scannedAtLabel} />}
      <p className="disclaimer">{content.disclaimer}</p>
      {result.content_changed && (
        <p role="status" className="content-changed">
          {content.contentChanged}
        </p>
      )}

      {result.category && (
        <p>
          <strong>{content.categoryLabel}:</strong> {result.category}
        </p>
      )}
      {typeof result.misinformation_level === "number" && (
        <ScoreBar
          label={content.misinformationLabel}
          value={result.misinformation_level}
          explanation={content.scoreExplanations.misinformation}
        />
      )}
      {typeof result.manipulation_level === "number" && (
        <ScoreBar
          label={content.manipulationLabel}
          value={result.manipulation_level}
          explanation={content.scoreExplanations.manipulation}
        />
      )}
      <p className="bias">
        <strong>{content.biasLabel}:</strong>{" "}
        {result.bias_applicable && result.bias_value !== null && result.bias_value !== undefined
          ? content.biasLabels[String(result.bias_value)] ?? String(result.bias_value)
          : content.biasNotApplicable}
      </p>
      <p className="score-explanation">{content.scoreExplanations.bias}</p>

      {result.rationale && <Rationale text={result.rationale} />}

      {(result.publisher_description ||
        (result.publisher_leaning && result.publisher_leaning !== "unknown")) && (
        <aside className="publisher" aria-label={content.publisherReputationTitle}>
          <h3>{content.publisherReputationTitle}</h3>
          {result.publisher_description && (
            <p className="publisher-description">{result.publisher_description}</p>
          )}
          {result.publisher_leaning !== "unknown" && (
            <p className="publisher-leaning">
              <strong>{content.publisherLeaningLabel}:</strong> {result.publisher_leaning}
            </p>
          )}
          {result.publisher_evidence_url && (
            <p className="publisher-evidence">
              <a
                href={result.publisher_evidence_url}
                rel="noopener noreferrer nofollow"
                target="_blank"
              >
                {content.publisherEvidenceLabel}
              </a>
            </p>
          )}
        </aside>
      )}

      {result.sources && result.sources.length > 0 && (
        <div className="sources">
          <h3>{content.sourcesTitle}</h3>
          <ol>
            {result.sources.map((s) => (
              <li key={s.url}>
                <a href={s.url} rel="noopener noreferrer nofollow" target="_blank">
                  {s.url}
                </a>{" "}
                <span className="source-role">[{s.role}]</span>
                {s.fetch_status !== "fetched" && (
                  <span className="source-role"> ({s.fetch_status})</span>
                )}
              </li>
            ))}
          </ol>
        </div>
      )}

      {cooldown && <RescanButton cooldown={cooldown} onRescan={onRescan} />}
    </section>
  );
}

/** Rejection panel: safe reason and last attempt time, no fabricated scores. */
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
    <section className="rejection" aria-label={content.rejectionTitle}>
      <h2>{content.rejectionTitle}</h2>
      {result.rejection_message && <p className="rejection-message">{result.rejection_message}</p>}
      {result.attempted_at && <Timestamp iso={result.attempted_at} label={content.attemptedAtLabel} />}
      <p className="rejection-explain">{content.rejectionExplain}</p>
      {cooldown && <RescanButton cooldown={cooldown} onRescan={onRescan} />}
    </section>
  );
}
