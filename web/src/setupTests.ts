import "@testing-library/jest-dom/vitest";

// The jsdom environment used here exposes document/window but not
// localStorage, so provide a minimal in-memory Storage implementation for
// tests of front-end-only persistence (history.ts). Browsers use the real
// localStorage; this only affects the test environment.
if (typeof localStorage === "undefined") {
  class MemoryStorage implements Storage {
    private map = new Map<string, string>();

    get length(): number {
      return this.map.size;
    }

    clear(): void {
      this.map.clear();
    }

    getItem(key: string): string | null {
      return this.map.has(key) ? (this.map.get(key) as string) : null;
    }

    key(index: number): string | null {
      return Array.from(this.map.keys())[index] ?? null;
    }

    removeItem(key: string): void {
      this.map.delete(key);
    }

    setItem(key: string, value: string): void {
      this.map.set(key, String(value));
    }
  }

  const storage = new MemoryStorage();
  Object.defineProperty(globalThis, "localStorage", { value: storage, configurable: true });
}
