// API DTOs live in this one module. The backend is authoritative for cache
// state, rescan eligibility, source limits, and timestamps; the client never
// computes cooldown eligibility itself.

// Descriptions/quotes are intentionally not included: auto-extracted excerpts
// were inaccurate and misrepresented the sources.
export interface SourceDTO {
  url: string;
  role: "supporting" | "contradicting" | "context";
  fetch_status: string;
  used_in_decision: boolean;
}

export interface AnalysisResponse {
  status:
    | "cached_success"
    | "cached_rejection"
    | "queued"
    | "running"
    | "completed"
    | "rejected"
    | "blocked"
    | "failed"
    | "rescan_not_available"
    | "rate_limited"
    | "succeeded";
  analysis_id: string;
  /** Daily quota fields, set on 429 rate_limited responses (PLAN.md §9b). */
  quota_limit?: number;
  quota_used?: number;
  quota_reset_at?: string;
  /** Extracted article title (absent on analyses from before it was stored). */
  title?: string;
  ticket?: string;
  category?: string;
  misinformation_level?: number;
  manipulation_level?: number;
  bias_value?: number | null;
  bias_applicable: boolean;
  /** Short (1-2 sentence) AI-generated explanation of the scores. Absent on
   * results analyzed before this field existed. */
  rationale?: string;
  scanned_at?: string;
  attempted_at?: string;
  rejection_reason?: string;
  rejection_message?: string;
  /** Short, safe technical explanation of the concrete rejection signal
   * (HTTP status, declared page type, measured ratios). Absent on rejections
   * stored before this field existed. */
  rejection_detail?: string;
  rescan_available_at?: string;
  analyzer_version?: string;
  source_limit: number;
  rescan_cooldown_hours: number;
  sources?: SourceDTO[];
  publisher_leaning?: string;
  /** Grounded description of the publisher (ownership, funding, political
   * ties) and its evidence source (researched online on the domain's first
   * appearance). */
  publisher_description?: string;
  publisher_evidence_url?: string;
  publisher_confidence?: string;
  publisher_domain?: string;
  content_changed?: boolean;
}

export interface TicketResponse {
  ticket: string;
  expires_at: string;
}

// --- Accounts, sessions, 2FA, and quotas (PLAN.md §9b) ---

export type Role = "anonymous" | "normal" | "unlimited" | "admin";

export interface MeResponse {
  authenticated: boolean;
  email?: string;
  role: Role;
  totp_enabled: boolean;
  quota_used: number;
  quota_limit: number; // 0 = unlimited
  quota_reset_at: string;
}

export interface AuthUser {
  email: string;
  role: Role;
  totp_enabled: boolean;
}

export interface LoginResponse {
  status: "ok" | "totp_required";
  pending_token?: string;
  user?: AuthUser;
}

export interface TOTPSetupResponse {
  secret: string;
  otpauth_uri: string;
}

export interface TOTPEnableResponse {
  status: string;
  recovery_codes: string[];
}

export interface ProgressEvent {
  type: string;
  analysis_id: string;
  sequence: number;
  payload: {
    phase?: string;
    completed_sources?: number;
    source_limit?: number;
    current_source?: { host?: string; display_url?: string };
    scanned_at?: string;
    attempted_at?: string;
    rescan_available_at?: string;
    reason?: string;
    message?: string;
    category?: string;
  };
}

const API_BASE = "/api";

async function parse(res: Response): Promise<AnalysisResponse> {
  const body = (await res.json()) as AnalysisResponse & { error?: string };
  if (!res.ok && res.status !== 425) {
    throw new Error(body.error ?? `Request failed with status ${res.status}`);
  }
  return body;
}

export async function submitUrl(url: string): Promise<{ resp: AnalysisResponse; httpStatus: number }> {
  const res = await fetch(`${API_BASE}/analyses`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ url }),
  });
  // 429 rate_limited carries a structured body the UI displays (quota
  // limit, usage, reset time) instead of throwing.
  if (res.status === 429) {
    return { resp: (await res.json()) as AnalysisResponse, httpStatus: 429 };
  }
  return { resp: await parse(res), httpStatus: res.status };
}

export async function getAnalysis(id: string): Promise<AnalysisResponse> {
  const res = await fetch(`${API_BASE}/analyses/${encodeURIComponent(id)}`);
  return parse(res);
}

export async function reanalyze(id: string): Promise<{ resp: AnalysisResponse; httpStatus: number }> {
  const res = await fetch(`${API_BASE}/analyses/${encodeURIComponent(id)}/reanalyze`, {
    method: "POST",
  });
  return { resp: await parse(res), httpStatus: res.status };
}

export async function issueTicket(id: string): Promise<TicketResponse> {
  const res = await fetch(`${API_BASE}/analyses/${encodeURIComponent(id)}/ws-ticket`, {
    method: "POST",
  });
  if (!res.ok) throw new Error("Could not issue a progress ticket");
  return (await res.json()) as TicketResponse;
}

// --- Auth API (cookies carry the session; credentials: same-origin default) ---

async function authParse(res: Response): Promise<unknown> {
  const body = (await res.json()) as { error?: string };
  if (!res.ok) {
    throw new Error(body.error ?? `Request failed with status ${res.status}`);
  }
  return body;
}

export async function fetchMe(): Promise<MeResponse> {
  const res = await fetch(`${API_BASE}/auth/me`);
  return (await authParse(res)) as MeResponse;
}

export async function register(email: string, password: string): Promise<{ user: AuthUser }> {
  const res = await fetch(`${API_BASE}/auth/register`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ email, password }),
  });
  return (await authParse(res)) as { user: AuthUser };
}

export async function login(email: string, password: string): Promise<LoginResponse> {
  const res = await fetch(`${API_BASE}/auth/login`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ email, password }),
  });
  return (await authParse(res)) as LoginResponse;
}

export async function completeTOTPLogin(pendingToken: string, code: string): Promise<{ status: string }> {
  const res = await fetch(`${API_BASE}/auth/totp`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ pending_token: pendingToken, code }),
  });
  return (await authParse(res)) as { status: string };
}

export async function logout(): Promise<void> {
  const res = await fetch(`${API_BASE}/auth/logout`, { method: "POST" });
  await authParse(res);
}

export async function totpSetup(): Promise<TOTPSetupResponse> {
  const res = await fetch(`${API_BASE}/auth/totp/setup`, { method: "POST" });
  return (await authParse(res)) as TOTPSetupResponse;
}

export async function totpEnable(code: string): Promise<TOTPEnableResponse> {
  const res = await fetch(`${API_BASE}/auth/totp/enable`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ code }),
  });
  return (await authParse(res)) as TOTPEnableResponse;
}

export async function totpDisable(verification: string): Promise<void> {
  const res = await fetch(`${API_BASE}/auth/totp/disable`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ verification }),
  });
  await authParse(res);
}

export async function changePassword(oldPassword: string, newPassword: string): Promise<void> {
  const res = await fetch(`${API_BASE}/auth/password`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ old_password: oldPassword, new_password: newPassword }),
  });
  await authParse(res);
}

/** Formats an RFC 3339 timestamp to the minute in the user's locale with the
 * timezone name visible. Cached results always show the original scan time. */
export function formatTimestamp(iso: string): string {
  const d = new Date(iso);
  return new Intl.DateTimeFormat(undefined, {
    year: "numeric",
    month: "short",
    day: "numeric",
    hour: "2-digit",
    minute: "2-digit",
    timeZoneName: "short",
  }).format(d);
}
