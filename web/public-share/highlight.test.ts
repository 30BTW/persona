// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";

interface Deferred<T> {
  promise: Promise<T>;
  resolve: (value: T) => void;
  reject: (err: unknown) => void;
}

function deferred<T>(): Deferred<T> {
  let resolve!: (value: T) => void;
  let reject!: (err: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

class FakeIntersectionObserver {
  static instances: FakeIntersectionObserver[] = [];
  observed = new Set<Element>();
  disconnected = false;
  constructor(private readonly callback: IntersectionObserverCallback) {
    FakeIntersectionObserver.instances.push(this);
  }
  observe(target: Element): void {
    this.observed.add(target);
  }
  unobserve(target: Element): void {
    this.observed.delete(target);
  }
  disconnect(): void {
    this.disconnected = true;
    this.observed.clear();
  }
  trigger(target: Element): void {
    if (this.disconnected || !this.observed.has(target)) return;
    this.callback([{ target, isIntersecting: true } as IntersectionObserverEntry], this as unknown as IntersectionObserver);
  }
}

function makeFakeLowlight() {
  return {
    registered: (lang: string) => lang === "javascript" || lang === "typescript",
    highlight: (_lang: string, source: string) => ({
      type: "root",
      children: [{ type: "element", tagName: "span", properties: { className: ["hljs-keyword"] }, children: [{ type: "text", value: source }] }],
    }),
  };
}

function mulberry32(seed: number): () => number {
  let a = seed >>> 0;
  return () => {
    a = (a + 0x6d2b79f5) >>> 0;
    let t = Math.imul(a ^ (a >>> 15), 1 | a);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

describe("public-share lazy syntax highlighter", () => {
  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
    vi.doUnmock("lowlight");
    vi.resetModules();
    document.body.replaceChildren();
    FakeIntersectionObserver.instances = [];
  });

  it("does not treat Object.prototype keys as language aliases or crash on fenced prototype names", async () => {
    vi.resetModules();
    const { normalizeLanguage, applyHighlight, scheduleHighlight } = await import("./highlight");
    const fakeLowlight = makeFakeLowlight();

    for (const raw of ["constructor", "toString", "valueOf", "hasOwnProperty", "__proto__"]) {
      const normalized = normalizeLanguage(raw);
      expect(typeof normalized).toBe("string");
      expect(normalized).toBe(raw.toLowerCase());
      const pre = document.createElement("pre");
      const code = document.createElement("code");
      code.textContent = "x";
      pre.append(code);
      document.body.append(pre);
      expect(() => applyHighlight(code, fakeLowlight as never, raw, "x")).not.toThrow();
      expect(() => scheduleHighlight(code, raw, "x")).not.toThrow();
    }
  });

  it("does not highlight superseded blocks or let a stale flush timer fire across disconnectHighlighter", async () => {
    vi.useFakeTimers();
    vi.stubGlobal("IntersectionObserver", FakeIntersectionObserver);
    const gate = deferred<{ createLowlight: () => ReturnType<typeof makeFakeLowlight>; common: Record<string, never> }>();
    vi.doMock("lowlight", () => gate.promise);

    vi.resetModules();
    const { scheduleHighlight, disconnectHighlighter, loadHighlighter } = await import("./highlight");

    // Generation 1: schedule two blocks, intersect one so lowlight import starts.
    const pre1 = document.createElement("pre");
    const code1 = document.createElement("code");
    code1.textContent = "const a = 1;";
    pre1.append(code1);
    const pre2 = document.createElement("pre");
    const code2 = document.createElement("code");
    code2.textContent = "const b = 2;";
    pre2.append(code2);
    document.body.append(pre1, pre2);

    scheduleHighlight(code1, "ts", "const a = 1;");
    scheduleHighlight(code2, "ts", "const b = 2;");
    const observer1 = FakeIntersectionObserver.instances[0]!;
    observer1.trigger(pre1);

    // Before lowlight resolves, the share view re-renders: old DOM disconnects and highlighter resets.
    pre1.remove();
    pre2.remove();
    disconnectHighlighter();

    // Generation 2 mounts a new offscreen block (NOT intersected yet) while lowlight is still loading.
    const pre3 = document.createElement("pre");
    const code3 = document.createElement("code");
    code3.textContent = "const c = 3;";
    pre3.append(code3);
    document.body.append(pre3);
    scheduleHighlight(code3, "ts", "const c = 3;");

    // Now lowlight resolves. Neither the superseded gen-1 blocks nor the un-intersected gen-2 block may be mutated.
    gate.resolve({ createLowlight: makeFakeLowlight, common: {} });
    await loadHighlighter();
    await Promise.resolve();
    await Promise.resolve();
    vi.runAllTimers();

    expect(code1.classList.contains("hljs")).toBe(false);
    expect(code2.classList.contains("hljs")).toBe(false);
    expect(code3.classList.contains("hljs")).toBe(false);
  });

  it("fences async highlight and flush transitions across deterministic seeded interleavings", async () => {
    for (let seed = 1; seed <= 32; seed += 1) {
      vi.useFakeTimers();
      vi.stubGlobal("IntersectionObserver", FakeIntersectionObserver);
      FakeIntersectionObserver.instances = [];
      const gate = deferred<{ createLowlight: () => ReturnType<typeof makeFakeLowlight>; common: Record<string, never> }>();
      vi.doMock("lowlight", () => gate.promise);
      vi.resetModules();
      const { scheduleHighlight, disconnectHighlighter, loadHighlighter } = await import("./highlight");

      const rng = mulberry32(seed);
      let gen = 0;
      let resolved = false;
      let loaderStarted = false;
      const disconnectedUntouched = new Set<HTMLElement>();
      const blocks: Array<{ pre: HTMLElement; code: HTMLElement; gen: number; detached: boolean }> = [];

      for (let step = 0; step < 24; step += 1) {
        const roll = rng();
        if (roll < 0.35) {
          const pre = document.createElement("pre");
          const code = document.createElement("code");
          code.textContent = `const v${step} = ${step};`;
          pre.append(code);
          document.body.append(pre);
          scheduleHighlight(code, "js", code.textContent);
          blocks.push({ pre, code, gen, detached: false });
        } else if (roll < 0.55) {
          const obs = FakeIntersectionObserver.instances.at(-1);
          const candidates = blocks.filter((b) => b.gen === gen && !b.detached && obs?.observed.has(b.pre));
          if (obs && candidates.length > 0) {
            const pick = candidates[Math.floor(rng() * candidates.length)]!;
            loaderStarted = true;
            obs.trigger(pick.pre);
          }
        } else if (roll < 0.7) {
          const live = blocks.filter((b) => !b.detached);
          if (live.length > 0) {
            const pick = live[Math.floor(rng() * live.length)]!;
            pick.pre.remove();
            pick.detached = true;
            if (!pick.code.classList.contains("hljs")) disconnectedUntouched.add(pick.code);
          }
        } else if (roll < 0.82) {
          for (const b of blocks) {
            if (b.gen === gen) {
              b.pre.remove();
              b.detached = true;
              if (!b.code.classList.contains("hljs")) disconnectedUntouched.add(b.code);
            }
          }
          disconnectHighlighter();
          gen += 1;
        } else if (roll < 0.92 && !resolved && loaderStarted) {
          resolved = true;
          gate.resolve({ createLowlight: makeFakeLowlight, common: {} });
          await loadHighlighter();
          await Promise.resolve();
          await Promise.resolve();
        } else {
          vi.advanceTimersByTime(1);
          await Promise.resolve();
        }

        // Invariant: any element already detached or belonging to a disconnected generation is never mutated later.
        for (const code of disconnectedUntouched) {
          expect(code.classList.contains("hljs")).toBe(false);
        }
      }

      if (!resolved) {
        gate.resolve({ createLowlight: makeFakeLowlight, common: {} });
        if (loaderStarted) await loadHighlighter();
        await Promise.resolve();
        await Promise.resolve();
      }
      vi.runAllTimers();
      for (const code of disconnectedUntouched) {
        expect(code.classList.contains("hljs")).toBe(false);
      }

      vi.useRealTimers();
      vi.doUnmock("lowlight");
      document.body.replaceChildren();
    }
  });
});
