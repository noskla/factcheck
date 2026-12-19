// Front-end-only history of recently analysed articles, persisted in
// localStorage. No backend involvement: entries never leave the browser.

export interface HistoryEntry {
  /** Analysis ID, used to reload the cached result via the API. */
  id: string;
  /** Submitted article URL (display text and dedup key). */
  url: string;
  title?: string;
  misinformationLevel?: number;
  manipulationLevel?: number;
  scannedAt?: string;
  publisherDomain?: string;
}

const STORAGE_KEY = "nexora.history.v1";

/** Maximum number of entries kept; the oldest are dropped. */
export const HISTORY_LIMIT = 10;

function isEntry(value: unknown): value is HistoryEntry {
  if (typeof value !== "object" || value === null) return false;
  const e = value as Record<string, unknown>;
  return typeof e.id === "string" && e.id !== "" && typeof e.url === "string" && e.url !== "";
}

/** Load the stored history; corrupted or invalid data yields an empty list. */
export function loadHistory(storage: Storage = localStorage): HistoryEntry[] {
  try {
    const raw = storage.getItem(STORAGE_KEY);
    if (!raw) return [];
    const parsed: unknown = JSON.parse(raw);
    if (!Array.isArray(parsed)) return [];
    return parsed.filter(isEntry);
  } catch {
    return [];
  }
}

/**
 * Prepend an entry, replacing any existing entry for the same URL (a rescan
 * creates a new analysis ID but is the same article), and cap the list at
 * HISTORY_LIMIT. Returns the new list. Storage failures (quota, disabled
 * storage) are ignored so the in-memory list still updates.
 */
export function saveHistoryEntry(entry: HistoryEntry, storage: Storage = localStorage): HistoryEntry[] {
  const rest = loadHistory(storage).filter((e) => e.url !== entry.url && e.id !== entry.id);
  const next = [entry, ...rest].slice(0, HISTORY_LIMIT);
  try {
    storage.setItem(STORAGE_KEY, JSON.stringify(next));
  } catch {
    // Storage unavailable (private mode, quota): keep the in-memory list.
  }
  return next;
}
