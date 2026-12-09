// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { createThrottledHtmlMorpher, MORPH_DEFAULT_MS, morphChildren } from "./morphdom";

afterEach(() => {
  vi.useRealTimers();
});

describe("morphdom streaming controller and form state", () => {
  it("makes commit() idempotent so deferred scripts never execute more than once", () => {
    const container = document.createElement("div");
    document.body.append(container);
    const committed: string[][] = [];

    const morpher = createThrottledHtmlMorpher({
      targetRoot: container,
      onCommitScripts: (scripts) => committed.push([...scripts]),
    });

    const first = morpher.commit("<p>final</p><script>initOnce()</script>");
    expect(first).toEqual(["initOnce()"]);
    expect(committed).toEqual([["initOnce()"]]);
    expect(morpher.appliedCount).toBe(1);

    // Calling commit() again must be a no-op and must not re-run scripts or mutate the DOM.
    const second = morpher.commit("<p>duplicate</p><script>initOnce()</script>");
    expect(second).toEqual([]);
    expect(committed).toEqual([["initOnce()"]]);
    expect(morpher.appliedCount).toBe(1);
    expect(container.innerHTML).toBe("<p>final</p>");

    morpher.dispose();
    container.remove();
  });

  it("syncs removed checked and value attributes on unfocused inputs while preserving focused input state", () => {
    const host = document.createElement("div");
    document.body.append(host);
    host.innerHTML = '<input id="cb" type="checkbox" checked /><input id="txt" type="text" value="old" /><input id="active" type="text" value="a" />';

    const cb = host.querySelector<HTMLInputElement>("#cb")!;
    const txt = host.querySelector<HTMLInputElement>("#txt")!;
    const active = host.querySelector<HTMLInputElement>("#active")!;
    // Dirty the unfocused controls (as happens once a user interacts and moves focus away).
    cb.checked = true;
    txt.value = "old-dirty";

    active.focus();
    active.value = "typed";

    const next = document.createElement("div");
    next.innerHTML = '<input id="cb" type="checkbox" /><input id="txt" type="text" /><input id="active" type="text" value="reset" />';
    morphChildren(host, next);

    expect(cb.checked).toBe(false);
    expect(txt.value).toBe("");
    expect(active.value).toBe("typed");

    host.remove();
  });

  it("falls back to MORPH_DEFAULT_MS when intervalMs is non-finite", () => {
    vi.useFakeTimers();
    const container = document.createElement("div");
    document.body.append(container);

    const morpher = createThrottledHtmlMorpher({
      targetRoot: container,
      intervalMs: Number.NaN,
    });

    expect(morpher.intervalMs).toBe(MORPH_DEFAULT_MS);
    morpher.push("<p>step1</p>");
    expect(morpher.appliedCount).toBe(1);

    morpher.push("<p>step2</p>");
    vi.advanceTimersByTime(10);
    expect(morpher.appliedCount).toBe(1);

    vi.advanceTimersByTime(MORPH_DEFAULT_MS);
    expect(morpher.appliedCount).toBe(2);
    expect(container.innerHTML).toBe("<p>step2</p>");

    morpher.dispose();
    container.remove();
  });
});
