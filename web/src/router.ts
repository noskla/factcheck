// Minimal History-API routing for shareable analysis URLs.
//
//   /                landing page (URL input + front-end-only history)
//   /analysis/<id>   one analysis (cached result, live progress, or rejection)
//
// The backend stays authoritative for all analysis state; the URL only
// identifies which analysis to load. The app has a single flow, so a tiny
// parser plus pushState helpers replace a full router dependency.
//
// Serving note: whatever serves the production build must fall back to
// index.html for unknown paths (SPA fallback) so deep links survive a
// refresh. Vite dev and `vite preview` do this by default.

const ANALYSIS_PATH = /^\/analysis\/([A-Za-z0-9-]+)\/?$/;

/** Extracts the analysis id from a pathname, or null for any other page. */
export function analysisIdFromPath(pathname: string): string | null {
  const match = ANALYSIS_PATH.exec(pathname);
  return match ? match[1] : null;
}

/** Navigates to an analysis page without reloading. No-op when already there
 * or when the id is empty (e.g. blocked submissions carry no analysis). */
export function pushAnalysis(id: string): void {
  if (!id) return;
  const path = `/analysis/${encodeURIComponent(id)}`;
  if (window.location.pathname === path) return;
  window.history.pushState(null, "", path);
}

/** Navigates back to the landing page without reloading. */
export function pushHome(): void {
  if (window.location.pathname === "/") return;
  window.history.pushState(null, "", "/");
}
