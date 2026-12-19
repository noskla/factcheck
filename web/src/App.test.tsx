import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "./App";
import { content } from "./content";
import { loadHistory, saveHistoryEntry } from "./history";
import type { AnalysisResponse } from "./api";

// --- Fetch mock helpers ---

/** Minimal WebSocket mock that records instances and lets tests push events. */
class MockWebSocket {
  static instances: MockWebSocket[] = [];
  onmessage: ((ev: { data: string }) => void) | null = null;
  onclose: (() => void) | null = null;
  onopen: (() => void) | null = null;
  readonly url: string;
  closed = false;
  constructor(url: string) {
    this.url = url;
    MockWebSocket.instances.push(this);
  }
  close() {
    this.closed = true;
  }
  send() {}
  /** Test helper: deliver a progress event to the app's onmessage handler. */
  emit(event: unknown) {
    this.onmessage?.({ data: JSON.stringify(event) });
  }
}

function lastSocket(): MockWebSocket {
  const s = MockWebSocket.instances[MockWebSocket.instances.length - 1];
  if (!s) throw new Error("no WebSocket created");
  return s;
}

function progressEvent(sequence: number, payload: Record<string, unknown>) {
  return { type: "progress", analysis_id: "a-1", sequence, payload };
}

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

function successResponse(overrides: Partial<AnalysisResponse> = {}): AnalysisResponse {
  return {
    status: "cached_success",
    analysis_id: "a-1",
    category: "politics",
    misinformation_level: 12,
    manipulation_level: 30,
    bias_value: -1,
    bias_applicable: true,
    rationale: "The article's claims are largely supported by the cited evidence, though the framing is loaded.",
    scanned_at: "2025-06-01T12:00:00Z",
    rescan_available_at: "2025-06-15T12:00:00Z",
    analyzer_version: "1",
    source_limit: 100,
    rescan_cooldown_hours: 336,
    sources: [
      {
        url: "https://evidence-0.example.org/article/0",
        role: "supporting",
        fetch_status: "fetched",
        used_in_decision: true,
      },
    ],
    publisher_leaning: "center",
    ...overrides,
  };
}

function rejectionResponse(overrides: Partial<AnalysisResponse> = {}): AnalysisResponse {
  return {
    status: "cached_rejection",
    analysis_id: "a-2",
    bias_applicable: false,
    rejection_reason: "paywall_or_login_required",
    rejection_message: "This article requires a subscription or login, so it cannot be analyzed.",
    rejection_detail: 'paywall text signal "subscription required to continue" in visible text',
    attempted_at: "2025-06-01T12:00:00Z",
    rescan_available_at: "2025-06-15T12:00:00Z",
    source_limit: 100,
    rescan_cooldown_hours: 336,
    ...overrides,
  };
}

// --- Fetch mock harness ---
//
// App fetches /api/auth/me on mount (identity + quota). The me call bypasses
// the once-queue so tests can queue responses for their own requests; tests
// override the me payload with setMe().

const anonymousMe = {
  authenticated: false,
  role: "anonymous",
  totp_enabled: false,
  quota_used: 0,
  quota_limit: 3,
  quota_reset_at: "2026-01-02T00:00:00Z",
};

let meResponse: unknown = anonymousMe;
let onceQueue: Response[] = [];

function setMe(body: unknown) {
  meResponse = body;
}

/** Queues a response for the next non-me fetch call. */
function mockFetchOnce(body: unknown, status = 200) {
  onceQueue.push(jsonResponse(body, status));
}

/** All fetch call URLs except the identity refresh. */
function apiCalls(): string[] {
  return vi
    .mocked(fetch)
    .mock.calls.map((c) => String(c[0]))
    .filter((u) => !u.includes("/api/auth/me"));
}

beforeEach(() => {
  meResponse = anonymousMe;
  onceQueue = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url.includes("/api/auth/me")) {
        return jsonResponse(meResponse);
      }
      const next = onceQueue.shift();
      if (next) return next;
      return jsonResponse({ error: "no mock queued" }, 500);
    }),
  );
  MockWebSocket.instances = [];
  vi.stubGlobal("WebSocket", MockWebSocket);
  localStorage.clear();
  // Routing tests change the URL; every test starts on the landing page.
  window.history.replaceState(null, "", "/");
});

afterEach(() => {
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

async function submitUrl(url = "https://example.com/article") {
  const user = userEvent.setup();
  const input = screen.getByLabelText(content.formLabel);
  await user.clear(input);
  await user.type(input, url);
  // The sidebar nav button shares the submit button's label; scope to the form.
  const form = screen.getByRole("form", { name: content.formLandmark });
  await user.click(within(form).getByRole("button", { name: content.submitButton }));
  return user;
}

describe("App shell", () => {
  it("shows the brand, copyright, legal disclaimer, and a nav button that focuses the URL input", async () => {
    render(<App />);
    expect(screen.getByText(content.appTitle)).toBeInTheDocument();
    expect(screen.getByText(content.footerCopyright)).toBeInTheDocument();
    expect(screen.getByText(content.footerLegal)).toBeInTheDocument();
    const user = userEvent.setup();
    const nav = screen.getByRole("navigation", { name: content.navLabel });
    await user.click(within(nav).getByRole("button", { name: content.navAnalyze }));
    expect(screen.getByLabelText(content.formLabel)).toHaveFocus();
  });

  it("renders the footer after main so it sits at the bottom on mobile", () => {
    render(<App />);
    const main = screen.getByRole("main");
    const footer = screen.getByRole("contentinfo");
    expect(
      main.compareDocumentPosition(footer) & Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy();
  });
});

describe("History (landing page, front-end only)", () => {
  const queuedResponse = {
    status: "queued",
    analysis_id: "a-1",
    ticket: "t-1",
    bias_applicable: false,
    source_limit: 100,
    rescan_cooldown_hours: 336,
  };

  it("saves a completed analysis to localStorage", async () => {
    mockFetchOnce(queuedResponse, 202);
    render(<App />);
    await submitUrl();
    await waitFor(() => expect(MockWebSocket.instances.length).toBeGreaterThan(0));

    // Terminal event pulls the authoritative snapshot, then the result shows.
    mockFetchOnce(successResponse({ status: "succeeded", title: "Analysed Article Title" }));
    act(() => lastSocket().emit(progressEvent(9, { phase: "completed" })));
    expect(await screen.findByText("Analysed Article Title")).toBeInTheDocument();

    const stored = loadHistory();
    expect(stored).toHaveLength(1);
    expect(stored[0].id).toBe("a-1");
    expect(stored[0].url).toBe("https://example.com/article");
    expect(stored[0].title).toBe("Analysed Article Title");
  });

  it("lists saved articles under the input on the landing page and loads one on click", async () => {
    saveHistoryEntry({
      id: "a-9",
      url: "https://old.example/article",
      title: "Old Analysed Article",
      misinformationLevel: 42,
      scannedAt: "2025-06-01T12:00:00Z",
    });
    render(<App />);

    // Landing page (idle): the saved article is listed under the input box.
    const item = await screen.findByRole("button", { name: /Old Analysed Article/ });
    expect(item).toBeInTheDocument();

    // Clicking reloads the cached result from the API (no new scan).
    mockFetchOnce(successResponse({ status: "succeeded", analysis_id: "a-9", title: "Old Analysed Article" }));
    const user = userEvent.setup();
    await user.click(item);
    expect(await screen.findByRole("heading", { name: "Old Analysed Article" })).toBeInTheDocument();
    // The result view replaces the landing page, so the list is hidden now.
    expect(screen.queryByRole("button", { name: /Old Analysed Article/ })).not.toBeInTheDocument();
  });

  it("shows no history section when nothing was analysed yet", () => {
    render(<App />);
    expect(screen.queryByText(content.historyTitle)).not.toBeInTheDocument();
  });
});

describe("Shareable analysis URLs", () => {
  it("does not render the removed landing-page hint", () => {
    render(<App />);
    expect(
      screen.queryByText(
        "Paste an article URL to receive a cached result or start a new analysis.",
      ),
    ).not.toBeInTheDocument();
  });

  it("changes the URL to /analysis/<id> when an analysis is submitted", async () => {
    mockFetchOnce(successResponse());
    render(<App />);
    await submitUrl();
    await screen.findByText(content.disclaimer);
    expect(window.location.pathname).toBe("/analysis/a-1");
  });

  it("loads a shared analysis link on first load without submitting anything", async () => {
    window.history.replaceState(null, "", "/analysis/a-9");
    mockFetchOnce(
      successResponse({ status: "succeeded", analysis_id: "a-9", title: "Shared Article" }),
    );
    render(<App />);

    expect(
      await screen.findByRole("heading", { name: "Shared Article" }),
    ).toBeInTheDocument();
    // Exactly one GET of the analysis; no POST /api/analyses (no new scan).
    expect(apiCalls()).toEqual(["/api/analyses/a-9"]);
  });

  it("follows live progress when a shared link is still queued", async () => {
    window.history.replaceState(null, "", "/analysis/a-1");
    mockFetchOnce({
      status: "queued",
      analysis_id: "a-1",
      bias_applicable: false,
      source_limit: 100,
      rescan_cooldown_hours: 336,
    });
    // The GET response carries no ticket, so the app issues one for the socket.
    mockFetchOnce({ ticket: "t-9", expires_at: "2025-06-15T12:02:00Z" });
    render(<App />);

    await waitFor(() => expect(MockWebSocket.instances.length).toBeGreaterThan(0));
    expect(apiCalls()).toContain("/api/analyses/a-1/ws-ticket");
    expect(lastSocket().url).toContain("ticket=t-9");
  });

  it("navigates to the analysis URL when a history entry is clicked", async () => {
    saveHistoryEntry({
      id: "a-9",
      url: "https://old.example/article",
      title: "Old Analysed Article",
    });
    mockFetchOnce(successResponse({ status: "succeeded", analysis_id: "a-9" }));
    render(<App />);

    const user = userEvent.setup();
    await user.click(await screen.findByRole("button", { name: /Old Analysed Article/ }));
    await screen.findByText(content.disclaimer);
    expect(window.location.pathname).toBe("/analysis/a-9");
  });

  it("returns to the landing page via the nav button and clears the URL", async () => {
    mockFetchOnce(successResponse());
    render(<App />);
    await submitUrl();
    await screen.findByText(content.disclaimer);
    expect(window.location.pathname).toBe("/analysis/a-1");

    const user = userEvent.setup();
    const nav = screen.getByRole("navigation", { name: content.navLabel });
    await user.click(within(nav).getByRole("button", { name: content.navAnalyze }));

    expect(window.location.pathname).toBe("/");
    expect(screen.getByLabelText(content.formLabel)).toHaveFocus();
    expect(screen.queryByText(content.disclaimer)).not.toBeInTheDocument();
  });

  it("mirrors browser back navigation back to the landing page", async () => {
    mockFetchOnce(successResponse());
    render(<App />);
    await submitUrl();
    await screen.findByText(content.disclaimer);

    act(() => {
      window.history.replaceState(null, "", "/");
      window.dispatchEvent(new Event("popstate"));
    });

    expect(screen.queryByText(content.disclaimer)).not.toBeInTheDocument();
    expect(screen.getByLabelText(content.formLabel)).toBeInTheDocument();
  });

  it("loads the analysis named in the URL on browser forward navigation", async () => {
    mockFetchOnce(
      successResponse({ status: "succeeded", analysis_id: "a-7", title: "Forward Article" }),
    );
    render(<App />);
    act(() => {
      window.history.replaceState(null, "", "/analysis/a-7");
      window.dispatchEvent(new Event("popstate"));
    });

    expect(
      await screen.findByRole("heading", { name: "Forward Article" }),
    ).toBeInTheDocument();
    expect(window.location.pathname).toBe("/analysis/a-7");
  });
});

describe("URL form", () => {
  it("rejects an invalid URL client-side without calling the backend", async () => {
    render(<App />);
    const user = userEvent.setup();
    await user.type(screen.getByLabelText(content.formLabel), "not-a-url");
    const form = screen.getByRole("form", { name: content.formLandmark });
    await user.click(within(form).getByRole("button", { name: content.submitButton }));
    expect(await screen.findByRole("alert")).toHaveTextContent(content.invalidUrl);
    expect(apiCalls()).toHaveLength(0);
  });

  it("submits a valid URL", async () => {
    mockFetchOnce(successResponse());
    render(<App />);
    await submitUrl();
    await waitFor(() => expect(apiCalls()).toHaveLength(1));
    const call = vi.mocked(fetch).mock.calls.find((c) => String(c[0]) === "/api/analyses");
    expect(call).toBeDefined();
    const [, init] = call as [string, RequestInit];
    expect(JSON.parse(init.body as string)).toEqual({ url: "https://example.com/article" });
  });
});

describe("cached success", () => {
  it("shows scores, original scan time, disclaimer, sources, and publisher reputation", async () => {
    mockFetchOnce(successResponse());
    render(<App />);
    await submitUrl();

    expect(await screen.findByText("politics")).toBeInTheDocument();
    // Scores render as value + bar (the "/100" is a separate small element).
    expect(
      screen.getByRole("img", { name: `${content.misinformationLabel}: 12 out of 100` }),
    ).toBeInTheDocument();
    expect(
      screen.getByRole("img", { name: `${content.manipulationLabel}: 30 out of 100` }),
    ).toBeInTheDocument();
    // Disclaimer adjacent to every successful result.
    expect(screen.getByText(content.disclaimer)).toBeInTheDocument();
    // Semantic <time> with the original scan timestamp.
    const time = screen.getByText((_, el) => el?.tagName === "TIME");
    expect(time).toHaveAttribute("datetime", "2025-06-01T12:00:00Z");
    // Visible timezone information.
    expect(time.textContent).toMatch(/(UTC|GMT|[+-]\d{2}:?\d{2}|[A-Z]{2,5})/);
    // Evidence source link rendered as text, not injected HTML.
    expect(
      screen.getByRole("link", { name: "https://evidence-0.example.org/article/0" }),
    ).toBeInTheDocument();
    // Publisher reputation shown as its own section.
    expect(screen.getByText(content.publisherReputationTitle)).toBeInTheDocument();
  });

  it("shows the AI rationale explaining the scores", async () => {
    mockFetchOnce(successResponse());
    render(<App />);
    await submitUrl();
    expect(await screen.findByText(content.rationaleTitle)).toBeInTheDocument();
    expect(
      screen.getByText(
        "The article's claims are largely supported by the cited evidence, though the framing is loaded.",
      ),
    ).toBeInTheDocument();
  });

  it("collapses a long rationale behind a show-more toggle and expands to the full text", async () => {
    const longRationale = "The article makes several claims that are only partially supported. ".repeat(6).trim();
    expect(longRationale.length).toBeGreaterThan(200);
    mockFetchOnce(successResponse({ rationale: longRationale }));
    render(<App />);
    const user = userEvent.setup();
    await submitUrl();

    await screen.findByText(content.rationaleTitle);
    // The FULL text is present (never cut off with an ellipsis).
    expect(screen.getByText(longRationale)).toBeInTheDocument();

    // Collapsed by default with a show-more toggle.
    const toggle = screen.getByRole("button", { name: new RegExp(content.rationaleShowMore) });
    expect(toggle).toHaveAttribute("aria-expanded", "false");

    // Clicking expands to reveal all of it.
    await user.click(toggle);
    const less = await screen.findByRole("button", { name: new RegExp(content.rationaleShowLess) });
    expect(less).toHaveAttribute("aria-expanded", "true");
    expect(screen.getByText(longRationale)).toBeInTheDocument();
  });

  it("does not show a toggle for a short rationale", async () => {
    mockFetchOnce(successResponse({ rationale: "Short and complete rationale." }));
    render(<App />);
    await submitUrl();
    await screen.findByText(content.rationaleTitle);
    expect(
      screen.queryByRole("button", { name: new RegExp(content.rationaleShowMore) }),
    ).not.toBeInTheDocument();
  });

  it("hides the rationale when the result has none (older analyses)", async () => {
    const { rationale: _omit, ...noRationale } = successResponse();
    mockFetchOnce(noRationale);
    render(<App />);
    await submitUrl();
    await screen.findByText(content.disclaimer);
    expect(screen.queryByText(content.rationaleTitle)).not.toBeInTheDocument();
  });

  it("shows the grounded publisher description with its evidence source", async () => {
    mockFetchOnce(
      successResponse({
        publisher_leaning: "unknown",
        publisher_description: "United24 Media is a Ukrainian government-run platform.",
        publisher_evidence_url: "https://en.wikipedia.org/wiki/United24_Media",
        publisher_confidence: "high",
      }),
    );
    render(<App />);
    await submitUrl();

    // The one-sentence description is shown...
    expect(
      await screen.findByText("United24 Media is a Ukrainian government-run platform."),
    ).toBeInTheDocument();
    // ...with a link to the evidence it is grounded in (link text is the URL).
    expect(
      screen.getByRole("link", { name: "https://en.wikipedia.org/wiki/United24_Media" }),
    ).toHaveAttribute("href", "https://en.wikipedia.org/wiki/United24_Media");
    // A bare "unknown" leaning is not shown when a description exists.
    expect(screen.queryByText(content.publisherLeaningLabel)).not.toBeInTheDocument();
  });

  it("renders untrusted values as text, never HTML", async () => {
    mockFetchOnce(
      successResponse({ category: '<img src=x onerror="window.__xss=1">' }),
    );
    render(<App />);
    await submitUrl();
    await screen.findByText(content.disclaimer);
    expect(document.querySelector("img")).toBeNull();
    expect((window as unknown as { __xss?: number }).__xss).toBeUndefined();
  });
});

describe("publisher favicon", () => {
  it("renders the same-origin favicon image for the publisher domain", async () => {
    mockFetchOnce(successResponse({ publisher_domain: "example.com" }));
    render(<App />);
    await submitUrl();
    await screen.findByText(content.publisherReputationTitle);

    const img = document.querySelector("img.publisher__favicon");
    expect(img).not.toBeNull();
    expect(img).toHaveAttribute("src", "/api/publishers/example.com/favicon");
    // Decorative image: empty alt, lazy, no referrer leakage.
    expect(img).toHaveAttribute("alt", "");
    expect(img).toHaveAttribute("referrerpolicy", "no-referrer");
  });

  it("falls back to the globe icon when the favicon fails to load", async () => {
    mockFetchOnce(successResponse({ publisher_domain: "example.com" }));
    render(<App />);
    await submitUrl();
    await screen.findByText(content.publisherReputationTitle);

    const img = document.querySelector("img.publisher__favicon");
    expect(img).not.toBeNull();
    fireEvent.error(img as Element);

    await waitFor(() =>
      expect(document.querySelector("img.publisher__favicon")).toBeNull(),
    );
    expect(document.querySelector("svg.publisher__logo")).not.toBeNull();
  });

  it("renders no favicon when the result has no publisher domain", async () => {
    mockFetchOnce(successResponse());
    render(<App />);
    await submitUrl();
    await screen.findByText(content.publisherReputationTitle);
    expect(document.querySelector("img.publisher__favicon")).toBeNull();
  });
});

describe("cached rejection", () => {
  it("shows the safe reason and attempt time with no scores", async () => {
    mockFetchOnce(rejectionResponse());
    render(<App />);
    await submitUrl();

    expect(await screen.findByText(content.rejectionTitle)).toBeInTheDocument();
    expect(
      screen.getByText("This article requires a subscription or login, so it cannot be analyzed."),
    ).toBeInTheDocument();
    // The technical reason is shown alongside the safe message.
    expect(screen.getByText(content.technicalReasonLabel)).toBeInTheDocument();
    expect(screen.getByText("paywall_or_login_required")).toBeInTheDocument();
    expect(
      screen.getByText('paywall text signal "subscription required to continue" in visible text'),
    ).toBeInTheDocument();
    // No fabricated scores on rejected pages.
    expect(screen.queryByText(/\/100/)).not.toBeInTheDocument();
    expect(screen.queryByText(content.misinformationLabel)).not.toBeInTheDocument();
    // No success disclaimer on a rejection.
    expect(screen.queryByText(content.disclaimer)).not.toBeInTheDocument();
  });

  it("hides the technical reason block when the backend provides none", async () => {
    mockFetchOnce(
      rejectionResponse({ rejection_reason: undefined, rejection_detail: undefined }),
    );
    render(<App />);
    await submitUrl();
    expect(await screen.findByText(content.rejectionTitle)).toBeInTheDocument();
    expect(screen.queryByText(content.technicalReasonLabel)).not.toBeInTheDocument();
  });

  it.each([
    "paywall_or_login_required",
    "unavailable",
    "unprocessable",
    "not_an_article",
    "insufficient_evidence",
  ])("renders rejection reason %s without scores", async (reason) => {
    mockFetchOnce(rejectionResponse({ rejection_reason: reason }));
    render(<App />);
    await submitUrl();
    expect(await screen.findByText(content.rejectionTitle)).toBeInTheDocument();
    expect(screen.queryByText(/\/100/)).not.toBeInTheDocument();
  });
});

describe("rescan button cooldown states", () => {
  const scannedAt = new Date("2025-06-01T12:00:00Z");
  const availableAt = new Date("2025-06-15T12:00:00Z"); // exactly +14 days

  // Control the clock by mocking Date.now (real timers stay active so
  // userEvent and waitFor keep working).
  function setNow(d: Date) {
    vi.spyOn(Date, "now").mockReturnValue(d.getTime());
  }

  afterEach(() => {
    vi.restoreAllMocks();
  });

  it("is disabled with accessible availability text before the boundary", async () => {
    setNow(new Date(scannedAt.getTime() + 1000)); // just after scan
    mockFetchOnce(successResponse());
    render(<App />);
    await submitUrl();

    // The button keeps a stable action label and is disabled.
    const button = await screen.findByRole("button", { name: content.rescanButton });
    expect(button).toBeDisabled();
    // The availability instant is shown exactly once (regression: it used to
    // be duplicated on the button and in the description).
    const availability = screen.getAllByText(new RegExp(content.rescanAvailableAtLabel));
    expect(availability.length).toBe(1);
    // It is wired to the button as its accessible description.
    expect(button).toHaveAttribute("aria-describedby", "rescan-availability");
    expect(availability[0]).toHaveAttribute("id", "rescan-availability");
  });

  it("is enabled exactly at the 14-day boundary", async () => {
    setNow(availableAt);
    mockFetchOnce(successResponse());
    render(<App />);
    await submitUrl();

    const button = await screen.findByRole("button", { name: content.rescanButton });
    expect(button).toBeEnabled();
  });

  it("is disabled one millisecond before the boundary", async () => {
    setNow(new Date(availableAt.getTime() - 1));
    mockFetchOnce(successResponse());
    render(<App />);
    await submitUrl();

    const button = await screen.findByRole("button", { name: content.rescanButton });
    expect(button).toBeDisabled();
  });

  it("sends a reanalyze request on click when eligible", async () => {
    setNow(availableAt);
    mockFetchOnce(successResponse());
    render(<App />);
    const user = userEvent.setup();
    await submitUrl();

    const button = await screen.findByRole("button", { name: content.rescanButton });
    mockFetchOnce(
      {
        status: "queued",
        analysis_id: "a-3",
        ticket: "t-1",
        bias_applicable: false,
        source_limit: 100,
        rescan_cooldown_hours: 336,
      } satisfies Partial<AnalysisResponse>,
      202,
    );
    // Ticket issuance for the progress socket.
    mockFetchOnce({ ticket: "t-2", expires_at: "2025-06-15T12:02:00Z" });
    await user.click(button);

    await waitFor(() => {
      expect(apiCalls()).toContain("/api/analyses/a-1/reanalyze");
    });
  });

  it("keeps the previous result visible and removes the enabled button while a rescan is queued", async () => {
    setNow(availableAt);
    mockFetchOnce(successResponse());
    render(<App />);
    const user = userEvent.setup();
    await submitUrl();

    const button = await screen.findByRole("button", { name: content.rescanButton });
    mockFetchOnce(
      {
        status: "queued",
        analysis_id: "a-3",
        ticket: "t-1",
        bias_applicable: false,
        source_limit: 100,
        rescan_cooldown_hours: 336,
      } satisfies Partial<AnalysisResponse>,
      202,
    );
    mockFetchOnce({ ticket: "t-2", expires_at: "2025-06-15T12:02:00Z" });
    await user.click(button);

    // While queued, progress shows and no enabled rescan button remains.
    await waitFor(() =>
      expect(
        screen.queryByRole("button", { name: content.rescanButton }),
      ).not.toBeInTheDocument(),
    );
  });

  it("does not call the backend while the button is disabled before the boundary", async () => {
    setNow(new Date(scannedAt.getTime() + 1000));
    mockFetchOnce(successResponse());
    render(<App />);
    await submitUrl();
    await waitFor(() => expect(apiCalls()).toHaveLength(1));
    const button = screen.getByRole("button", { name: content.rescanButton });
    expect(button).toBeDisabled();
  });
});

describe("blocked and failed states", () => {
  it("shows the blocked state", async () => {
    mockFetchOnce({
      status: "blocked",
      analysis_id: "",
      bias_applicable: false,
      source_limit: 100,
      rescan_cooldown_hours: 336,
    });
    render(<App />);
    await submitUrl();
    expect(await screen.findByText(content.blockedTitle)).toBeInTheDocument();
  });

  it("shows the failed state without storing a rejection", async () => {
    mockFetchOnce(successResponse({ status: "failed" }));
    render(<App />);
    await submitUrl();
    expect(await screen.findByText(content.failedTitle)).toBeInTheDocument();
    expect(screen.queryByText(content.rejectionTitle)).not.toBeInTheDocument();
  });
});

describe("live progress stepper", () => {
  const queuedResponse = {
    status: "queued",
    analysis_id: "a-1",
    ticket: "t-1",
    bias_applicable: false,
    source_limit: 100,
    rescan_cooldown_hours: 336,
  };

  async function submitAndConnect() {
    mockFetchOnce(queuedResponse, 202);
    const utils = render(<App />);
    await submitUrl();
    await waitFor(() => expect(MockWebSocket.instances.length).toBeGreaterThan(0));
    return { ws: lastSocket(), container: utils.container };
  }

  it("reveals steps progressively: done steps get a checkmark, the current step is active", async () => {
    const { ws, container } = await submitAndConnect();

    // First event: only the first step is revealed, as the active step.
    act(() => ws.emit(progressEvent(1, { phase: "validating" })));
    expect(await screen.findByText("Validating URL")).toBeInTheDocument();
    expect(screen.queryByText("Checking domain reputation")).not.toBeInTheDocument();
    expect(container.querySelectorAll(".step.done")).toHaveLength(0);
    expect(container.querySelectorAll(".step.active")).toHaveLength(1);

    // Advance: previous step becomes done (checkmark), next step appears active.
    act(() => ws.emit(progressEvent(2, { phase: "checking_reputation" })));
    expect(await screen.findByText("Checking domain reputation")).toBeInTheDocument();
    const done = container.querySelectorAll(".step.done");
    expect(done).toHaveLength(1);
    expect(done[0].querySelector(".step-icon")?.textContent).toBe("✓");
    expect(container.querySelectorAll(".step.active")).toHaveLength(1);
    // Future steps are not revealed yet.
    expect(screen.queryByText("Searching for evidence")).not.toBeInTheDocument();
  });

  it("shows only the domain being analysed while analyzing sources", async () => {
    const { ws, container } = await submitAndConnect();
    act(() => ws.emit(progressEvent(1, { phase: "validating" })));
    act(() =>
      ws.emit(
        progressEvent(2, {
          phase: "analyzing_sources",
          completed_sources: 3,
          source_limit: 100,
          current_source: { host: "example.org" },
        }),
      ),
    );
    expect(await screen.findByText("Analyzing sources")).toBeInTheDocument();
    const detail = container.querySelector(".step.active .step-detail");
    expect(detail?.textContent).toContain("example.org");
    // No progress counts or limits are shown next to the domain.
    expect(detail?.textContent).not.toContain("3");
    expect(detail?.textContent).not.toContain("100");
    expect(detail?.textContent).not.toContain("sources");
  });

  it("hides the whole stepper and shows the final assessment on completion", async () => {
    const { ws, container } = await submitAndConnect();
    act(() => ws.emit(progressEvent(1, { phase: "validating" })));
    act(() => ws.emit(progressEvent(2, { phase: "synthesizing" })));
    expect(await screen.findByText("Synthesizing assessment")).toBeInTheDocument();
    expect(container.querySelector(".progress-steps")).not.toBeNull();

    // Terminal event triggers an authoritative snapshot fetch of the result.
    mockFetchOnce(successResponse({ status: "succeeded", analysis_id: "a-1" }));
    act(() => ws.emit(progressEvent(3, { phase: "completed" })));

    // The assessment replaces the progress UI entirely.
    await screen.findByRole("img", { name: `${content.misinformationLabel}: 12 out of 100` });
    await waitFor(() => expect(container.querySelector(".progress-steps")).toBeNull());
    expect(screen.queryByText("Synthesizing assessment")).not.toBeInTheDocument();
  });
});

describe("timestamps", () => {
  it("formats to the minute with visible timezone", async () => {
    mockFetchOnce(successResponse({ scanned_at: "2025-06-01T12:34:56Z" }));
    render(<App />);
    await submitUrl();
    const time = await screen.findByText((_, el) => el?.tagName === "TIME");
    // Seconds are not displayed; timezone is visible.
    expect(time.textContent).not.toContain(":56");
    expect(time.textContent).toMatch(/(UTC|GMT|[+-]\d{2}:?\d{2}|[A-Z]{2,5})/);
  });

  it("cached results keep the original scan time, not the read time", async () => {
    // The cache is read long after the scan; the displayed instant must be
    // the original scanned_at from the backend, unchanged.
    mockFetchOnce(successResponse({ scanned_at: "2025-06-01T12:00:00Z" }));
    render(<App />);
    await submitUrl();
    const time = await screen.findByText((_, el) => el?.tagName === "TIME");
    expect(time).toHaveAttribute("datetime", "2025-06-01T12:00:00Z");
  });
});

describe("Accounts, 2FA, and quotas (frontend)", () => {
  const authedMe = {
    authenticated: true,
    email: "user@example.com",
    role: "normal",
    totp_enabled: false,
    quota_used: 5,
    quota_limit: 30,
    quota_reset_at: "2026-01-02T00:00:00Z",
  };

  it("shows the anonymous quota and sign-in actions in the sidebar", async () => {
    render(<App />);
    // The identity refresh resolves; the anonymous quota line appears.
    expect(await screen.findByText(/0 of 3 free analyses used today/)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: content.signIn })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: content.register })).toBeInTheDocument();
  });

  it("signs in with email and password and refreshes identity", async () => {
    render(<App />);
    const user = userEvent.setup();
    await user.click(await screen.findByRole("button", { name: content.signIn }));

    const dialog = screen.getByRole("dialog", { name: content.loginTitle });
    mockFetchOnce({ status: "ok", user: { email: "user@example.com", role: "normal", totp_enabled: false } });
    setMe(authedMe);
    await user.type(within(dialog).getByLabelText(content.emailLabel), "user@example.com");
    await user.type(within(dialog).getByLabelText(content.passwordLabel), "long enough password");
    await user.click(within(dialog).getByRole("button", { name: content.loginSubmit }));

    // The dialog closes and the sidebar shows the authenticated identity.
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(await screen.findByText("user@example.com")).toBeInTheDocument();
    expect(screen.getByText(/5 of 30 analyses used today/)).toBeInTheDocument();
    // The login request carried the credentials.
    expect(apiCalls()).toContain("/api/auth/login");
  });

  it("completes a TOTP second factor during login", async () => {
    render(<App />);
    const user = userEvent.setup();
    await user.click(await screen.findByRole("button", { name: content.signIn }));
    const dialog = screen.getByRole("dialog", { name: content.loginTitle });

    mockFetchOnce({ status: "totp_required", pending_token: "pend-1" });
    await user.type(within(dialog).getByLabelText(content.emailLabel), "user@example.com");
    await user.type(within(dialog).getByLabelText(content.passwordLabel), "long enough password");
    await user.click(within(dialog).getByRole("button", { name: content.loginSubmit }));

    // The TOTP step replaces the credentials form.
    expect(await screen.findByText(content.totpStepBody)).toBeInTheDocument();
    mockFetchOnce({ status: "ok" });
    setMe({ ...authedMe, totp_enabled: true });
    await user.type(screen.getByLabelText(content.totpCodeLabel), "123456");
    await user.click(screen.getByRole("button", { name: content.totpSubmit }));

    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(apiCalls()).toContain("/api/auth/totp");
    expect(await screen.findByText("user@example.com")).toBeInTheDocument();
  });

  it("shows a login error on bad credentials", async () => {
    render(<App />);
    const user = userEvent.setup();
    await user.click(await screen.findByRole("button", { name: content.signIn }));
    const dialog = screen.getByRole("dialog");
    mockFetchOnce({ error: "invalid email or password" }, 401);
    await user.type(within(dialog).getByLabelText(content.emailLabel), "user@example.com");
    await user.type(within(dialog).getByLabelText(content.passwordLabel), "wrong password 123");
    await user.click(within(dialog).getByRole("button", { name: content.loginSubmit }));
    expect(await within(dialog).findByRole("alert")).toHaveTextContent("invalid email or password");
    expect(screen.getByRole("dialog")).toBeInTheDocument();
  });

  it("validates matching passwords on registration", async () => {
    render(<App />);
    const user = userEvent.setup();
    await user.click(await screen.findByRole("button", { name: content.register }));
    const dialog = screen.getByRole("dialog", { name: content.registerTitle });
    await user.type(within(dialog).getByLabelText(content.emailLabel), "new@example.com");
    await user.type(within(dialog).getByLabelText(content.passwordLabel), "long enough password");
    await user.type(within(dialog).getByLabelText(content.confirmPasswordLabel), "different password");
    await user.click(within(dialog).getByRole("button", { name: content.registerSubmit }));
    expect(await within(dialog).findByRole("alert")).toHaveTextContent(content.passwordMismatch);
    expect(apiCalls()).not.toContain("/api/auth/register");
  });

  it("shows the quota notice when the daily limit is exceeded", async () => {
    render(<App />);
    mockFetchOnce(
      {
        status: "rate_limited",
        analysis_id: "",
        bias_applicable: false,
        source_limit: 100,
        rescan_cooldown_hours: 336,
        quota_limit: 3,
        quota_used: 3,
        quota_reset_at: "2026-01-02T00:00:00Z",
      },
      429,
    );
    await submitUrl();
    expect(await screen.findByText(content.rateLimitedTitle)).toBeInTheDocument();
    expect(screen.getByText(/You have used all 3 analyses available today/)).toBeInTheDocument();
    // The notice offers sign-in.
    const notice = screen.getByRole("alert");
    expect(within(notice).getByRole("button", { name: content.signIn })).toBeInTheDocument();
  });

  it("opens the account modal and runs the 2FA setup flow with recovery codes", async () => {
    setMe(authedMe);
    render(<App />);
    const user = userEvent.setup();
    await user.click(await screen.findByRole("button", { name: content.account }));

    const dialog = screen.getByRole("dialog", { name: content.accountTitle });
    expect(within(dialog).getByText("user@example.com")).toBeInTheDocument();

    // Start 2FA setup: secret + enrollment link appear.
    mockFetchOnce({ secret: "JBSWY3DPEHPK3PXP", otpauth_uri: "otpauth://totp/Nexora:user@example.com?secret=JBSWY3DPEHPK3PXP" });
    await user.click(within(dialog).getByRole("button", { name: content.totpSetupButton }));
    expect(await within(dialog).findByText("JBSWY3DPEHPK3PXP")).toBeInTheDocument();

    // Enable with the code: recovery codes are shown once.
    mockFetchOnce({ status: "ok", recovery_codes: ["aaaa-bbbb-cccc", "dddd-eeee-ffff"] });
    setMe({ ...authedMe, totp_enabled: true });
    await user.type(within(dialog).getByLabelText(content.totpCodeLabel), "123456");
    await user.click(within(dialog).getByRole("button", { name: content.totpEnableSubmit }));

    expect(await within(dialog).findByText(content.recoveryCodesTitle)).toBeInTheDocument();
    expect(within(dialog).getByText("aaaa-bbbb-cccc")).toBeInTheDocument();
    expect(within(dialog).getByText("dddd-eeee-ffff")).toBeInTheDocument();
    expect(apiCalls()).toContain("/api/auth/totp/setup");
    expect(apiCalls()).toContain("/api/auth/totp/enable");
  });

  it("signs out and returns to the anonymous state", async () => {
    setMe(authedMe);
    render(<App />);
    const user = userEvent.setup();
    await screen.findByText("user@example.com");
    mockFetchOnce({ status: "ok" });
    setMe(anonymousMe);
    await user.click(screen.getByRole("button", { name: content.signOut }));
    expect(await screen.findByText(/0 of 3 free analyses used today/)).toBeInTheDocument();
    expect(apiCalls()).toContain("/api/auth/logout");
  });
});
