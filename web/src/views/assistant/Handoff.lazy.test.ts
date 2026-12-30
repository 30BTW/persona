/// <reference types="node" />
import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";

const source = (file: string) => readFileSync(new URL(file, import.meta.url), "utf8");

// #50577: what a hand-off's card says comes with the first task in the transcript. One static use of the card, for a message
// that started a new Agent, had kept all of it on the first screen.
describe("a hand-off's card stays off the first screen", () => {
  it("is loaded by the feed, and only its frame is in the module the first screen has", () => {
    const tasks = source("./Tasks.tsx"), frame = source("./Handoff.tsx");
    expect(tasks).toContain('lazyPage(() => import("./HandoffGroup").then((m) => m.HandoffCard))');
    for (const file of [tasks, frame]) expect(file).not.toMatch(/^(?:import|export)\s(?!type\b)[^;]*"\.\/HandoffGroup"/m);
    expect(frame).not.toMatch(/t\("assistant-tasks\.handoff_/);
    expect(source("./HandoffGroup.tsx")).toContain("export function HandoffCard(");
  });
});
