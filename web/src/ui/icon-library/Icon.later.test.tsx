// @vitest-environment jsdom
// An icon from nodes-rest.ts draws whenever those icons arrive, also between its first drawing and its effect (#39882).
// React runs both through its scheduler, which takes setImmediate as it loads: the test holds those tasks back and lets
// the icons in between the two.
import { afterEach, beforeEach, expect, it, vi } from "vitest";

const tasks: (() => void)[] = [];
const runTasks = async () => {
  await Promise.resolve();
  for (const task of tasks.splice(0)) task();
  await Promise.resolve();
};

beforeEach(() => {
  vi.stubGlobal("setImmediate", (task: () => void) => tasks.push(task));
  vi.stubGlobal("requestAnimationFrame", () => 0); // Icon.tsx loads the later icons after the first frame by itself
  vi.resetModules(); // the setup file has loaded them already
});
afterEach(() => {
  tasks.length = 0;
  vi.unstubAllGlobals();
});

it("draws an icon whose nodes arrive after its first drawing and before its effect", async () => {
  const { createRoot } = await import("react-dom/client");
  const { Icon, loadLaterIcons } = await import("./Icon");
  const host = document.createElement("div");
  const root = createRoot(host);
  root.render(<Icon name="archive" />);
  await runTasks();
  expect(host.querySelector("svg")?.childElementCount).toBe(0); // drawn once, as an empty frame; its effect is still held
  expect(tasks.length).toBeGreaterThan(0);
  await loadLaterIcons();
  for (let i = 0; i < 4; i++) await runTasks();
  expect(host.querySelector("svg")?.childElementCount).toBeGreaterThan(0);
  root.unmount();
  await runTasks();
});
