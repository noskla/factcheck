import { beforeEach, describe, expect, it } from "vitest";
import { HISTORY_LIMIT, loadHistory, saveHistoryEntry, type HistoryEntry } from "./history";

const entry = (id: string, url: string, title?: string): HistoryEntry => ({ id, url, title });

describe("history storage (front-end only)", () => {
  beforeEach(() => localStorage.clear());

  it("returns empty when nothing is stored or the data is corrupt", () => {
    expect(loadHistory()).toEqual([]);
    localStorage.setItem("nexora.history.v1", "not json{");
    expect(loadHistory()).toEqual([]);
    localStorage.setItem("nexora.history.v1", JSON.stringify([{ nope: 1 }, null, "x", { id: "", url: "" }]));
    expect(loadHistory()).toEqual([]);
  });

  it("prepends new entries and deduplicates by URL", () => {
    saveHistoryEntry(entry("a-1", "https://a.example/1", "First"));
    saveHistoryEntry(entry("a-2", "https://b.example/2", "Second"));
    expect(loadHistory().map((e) => e.id)).toEqual(["a-2", "a-1"]);

    // Re-analysing the same URL (new analysis ID) replaces the old entry.
    saveHistoryEntry(entry("a-3", "https://a.example/1", "First v2"));
    const list = loadHistory();
    expect(list.map((e) => e.id)).toEqual(["a-3", "a-2"]);
    expect(list[0].title).toBe("First v2");
  });

  it("caps the list at the limit, dropping the oldest", () => {
    for (let i = 0; i < HISTORY_LIMIT + 5; i++) {
      saveHistoryEntry(entry(`a-${i}`, `https://e.example/${i}`));
    }
    const list = loadHistory();
    expect(list).toHaveLength(HISTORY_LIMIT);
    expect(list[0].id).toBe(`a-${HISTORY_LIMIT + 4}`);
    expect(list[list.length - 1].id).toBe("a-5");
  });

  it("preserves score and timestamp fields", () => {
    saveHistoryEntry({
      id: "a-1",
      url: "https://a.example/1",
      title: "T",
      misinformationLevel: 12,
      manipulationLevel: 30,
      scannedAt: "2025-06-01T12:00:00Z",
      publisherDomain: "a.example",
    });
    const [stored] = loadHistory();
    expect(stored.misinformationLevel).toBe(12);
    expect(stored.manipulationLevel).toBe(30);
    expect(stored.scannedAt).toBe("2025-06-01T12:00:00Z");
    expect(stored.publisherDomain).toBe("a.example");
  });
});
