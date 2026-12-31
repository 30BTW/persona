// A stand-in for ego's task space that keeps ego's rule for snapshot refs: every page.cdp call makes the page forget
// them, so a later click on "@N" fails with "Stale ref" (#30247). The page starts with refs from an earlier
// browser_look. It prints every page.cdp and task.cdp call on a line of its own after the result line.
import { readFileSync } from "node:fs";

const source = readFileSync(process.argv[2], "utf8");
const scenario = process.env.PERSONA_BROWSER_REFS_SCENARIO || "target";
const AsyncFunction = Object.getPrototypeOf(async function () {}).constructor;
const log = console.log.bind(console);
const pageCalls = [];
const taskCalls = [];

class FakePage {
  constructor(targetId) {
    if (scenario !== "no-target") this.targetId = targetId;
    this.current = "https://allowed.example/";
    this.refsFresh = true;
  }
  async url() { return this.current; }
  async title() { return "Fake page"; }
  async cdp(method, params = {}) {
    pageCalls.push({ target: this.targetId || "", method, params });
    this.refsFresh = false;
    if (method === "Page.getFrameTree") return { frameTree: { frame: { id: this.targetId || "main" } } };
    return {};
  }
  async events() { return []; }
  async snapshot() { this.refsFresh = true; return "snapshot"; }
  async click(target) {
    if (String(target).startsWith("@") && !this.refsFresh) throw new Error("Stale ref " + target);
  }
}

const first = new FakePage("T1");
const pages = [first];
const task = {
  page: () => first,
  getPage: async () => first,
  pages: async () => pages,
  newPage: async () => { const p = new FakePage("T" + (pages.length + 1)); pages.push(p); return p; },
  cdp: async (method, params = {}) => {
    taskCalls.push({ method, params });
    if (method === "Target.getTargets") {
      return { targetInfos: pages.map((p) => ({ targetId: p.targetId, type: "page", browserContextId: "C1" })) };
    }
    if (method === "Browser.setDownloadBehavior" && scenario === "task-cdp-fails") throw new Error("not allowed");
    return {};
  },
  finish: async () => ({}),
};

globalThis.taskSpace = async () => task;

try {
  await new AsyncFunction(source)();
} catch (error) {
  console.error(error && error.stack || String(error));
  process.exitCode = 1;
}
log("@@calls@@" + JSON.stringify({ page: pageCalls, task: taskCalls }));
setTimeout(() => process.exit(process.exitCode || 0), 20).unref();
