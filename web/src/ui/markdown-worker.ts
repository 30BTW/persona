// The page side of the lazy Markdown worker (ui/markdown.worker.ts): spawns it on first use, multiplexes compile /
// warmup / highlight requests by id, forwards priority and cancellation, and falls back to the main thread if the
// Worker API is unavailable or the worker fails to load. Tests run without Worker and take the synchronous fallback
// (ui/markdown-compile.ts compileMarkdownSync, ui/stream/highlight.ts lowlight path); with a stubbed Worker they
// drive this protocol directly.
import type { CommonLowlight } from "../lib/lowlight";
import { highlightTree, splitHighlightIr, type HighlightIr, type HighlightPriority } from "../lib/markdown-highlight";
import { compileMarkdownAsync, type MarkdownCompileRequest, type MarkdownCompileResult } from "./markdown-compile";
import type { MarkdownWorkerReply, MarkdownWorkerRequest } from "./markdown-worker-protocol";

type CompileEntry = {
  kind: "compile";
  id: number;
  request: MarkdownCompileRequest;
  signal?: AbortSignal;
  resolve: (result: MarkdownCompileResult) => void;
  reject: (error: unknown) => void;
  cleanup: () => void;
  sendCancel: () => void;
};
type WarmupEntry = {
  kind: "warmup";
  id: number;
  resolve: () => void;
  reject: (error: unknown) => void;
  cleanup: () => void;
  sendCancel?: () => void;
};
type HighlightEntry = {
  kind: "highlight";
  id: number;
  className: string;
  text: string;
  priority: HighlightPriority;
  signal?: AbortSignal;
  onProgress?: (partial: HighlightIr) => void;
  chunks?: HighlightIr[];
  total?: number;
  resolve: (result: HighlightIr | null) => void;
  reject: (error: unknown) => void;
  cleanup: () => void;
  sendCancel: () => void;
};
type Entry = CompileEntry | WarmupEntry | HighlightEntry;

const MAX_WORKER_RESTARTS = 2;

let worker: Worker | null = null;
let workerFailed = false;
let workerEverReady = false;
let workerRestarts = 0;
let nextId = 1;
const pending = new Map<number, Entry>();

const abortError = () => new DOMException("aborted", "AbortError");

/** Whether this page can use the worker (Worker exists and a previous attempt did not fail to load). */
export function markdownWorkerSupported(): boolean {
  return !workerFailed && typeof Worker !== "undefined";
}

function failWorker(target?: Worker): void {
  if (target && worker !== target) return;
  const failed = worker;
  worker = null;
  if (failed) {
    failed.onmessage = null;
    failed.onerror = null;
    failed.onmessageerror = null;
    failed.terminate();
  }
  // Startup failures (never answered a request) disable the worker permanently; transient runtime crashes after
  // successful replies may restart up to MAX_WORKER_RESTARTS times while pending requests fall back cleanly.
  if (!workerEverReady || workerRestarts >= MAX_WORKER_RESTARTS) {
    workerFailed = true;
  } else {
    workerRestarts++;
  }
  void fallBackPending();
}

function postToWorker(target: Worker, message: MarkdownWorkerRequest): void {
  if (worker !== target) return;
  try {
    target.postMessage(message);
  } catch {
    failWorker(target);
  }
}

function postOptional(message: MarkdownWorkerRequest): void {
  try {
    worker?.postMessage(message);
  } catch {
    // Ignore control messages sent after the worker has failed or detached.
  }
}

function spawnWorker(): Worker | null {
  if (!markdownWorkerSupported()) return null;
  if (worker) return worker;
  try {
    const created = new Worker(new URL("./markdown.worker.ts", import.meta.url), { type: "module", name: "persona-markdown" });
    worker = created;
    created.onmessage = (event: MessageEvent<MarkdownWorkerReply>) => {
      if (worker !== created) return;
      receive(event.data);
    };
    created.onerror = (event) => {
      event.preventDefault?.();
      if (worker !== created) return;
      failWorker(created);
    };
    created.onmessageerror = () => {
      if (worker !== created) return;
      failWorker(created);
    };
    return created;
  } catch {
    workerFailed = true;
    worker = null;
    return null;
  }
}

async function mainLowlight(): Promise<CommonLowlight> {
  return (await import("../lib/lowlight")).commonLowlight();
}

async function highlightOnMainThread(entry: HighlightEntry): Promise<HighlightIr | null> {
  const low = await mainLowlight();
  if (entry.signal?.aborted) throw abortError();
  const result = highlightTree(low, entry.className, entry.text);
  if (!result) return null;
  const chunks = splitHighlightIr(result, Number.MAX_SAFE_INTEGER);
  for (const chunk of chunks) {
    if (entry.signal?.aborted) throw abortError();
    entry.onProgress?.(chunk.children ? { className: chunk.className, children: chunk.children } : { className: chunk.className });
  }
  if (entry.signal?.aborted) throw abortError();
  return result;
}

async function fallBackPending(): Promise<void> {
  const failed = [...pending.values()];
  pending.clear();
  for (const entry of failed) {
    entry.cleanup();
    if (entry.kind === "warmup") {
      mainLowlight().then(() => entry.resolve(), entry.reject);
      continue;
    }
    if (entry.signal?.aborted) {
      entry.reject(abortError());
      continue;
    }
    if (entry.kind === "compile") {
      compileMarkdownAsync(entry.request, () => Boolean(entry.signal?.aborted)).then(entry.resolve, (error) => {
        entry.reject(entry.signal?.aborted ? abortError() : error);
      });
    } else {
      highlightOnMainThread(entry).then(entry.resolve, (error) => entry.reject(entry.signal?.aborted ? abortError() : error));
    }
  }
}

function receive(reply: MarkdownWorkerReply): void {
  workerEverReady = true;
  const entry = pending.get(reply.id);
  if (!entry) return;
  switch (reply.kind) {
    case "compile-result":
      if (entry.kind !== "compile") return;
      pending.delete(reply.id);
      entry.cleanup();
      entry.resolve(reply.result);
      return;
    case "compile-error":
      if (entry.kind !== "compile") return;
      pending.delete(reply.id);
      entry.cleanup();
      entry.reject(new Error(reply.message));
      return;
    case "warmup-done":
      if (entry.kind !== "warmup") return;
      pending.delete(reply.id);
      entry.cleanup();
      if (reply.error) entry.reject(new Error(reply.error));
      else entry.resolve();
      return;
    case "highlight-error":
      if (entry.kind !== "highlight") return;
      pending.delete(reply.id);
      entry.cleanup();
      entry.reject(new Error(reply.message));
      return;
    case "highlight-result":
      if (entry.kind !== "highlight") return;
      pending.delete(reply.id);
      entry.cleanup();
      entry.resolve(reply.result);
      return;
    case "highlight-chunk": {
      if (entry.kind !== "highlight") return;
      entry.total = reply.total;
      entry.chunks ??= [];
      entry.chunks.push({ className: reply.className, children: reply.tokens });
      const partial = entry.chunks.flatMap((chunk) => chunk.children ?? []);
      const done = entry.chunks.length >= reply.total;
      if (done) {
        pending.delete(reply.id);
        entry.cleanup();
      }
      entry.onProgress?.({ className: reply.className, children: partial });
      if (done) {
        if (entry.signal?.aborted) entry.reject(abortError());
        else entry.resolve({ className: reply.className, children: partial });
      }
      return;
    }
  }
}

/** Compiles a finished Markdown block in the worker; falls back to the main-thread async path when there is no worker. */
export function compileInWorker(request: MarkdownCompileRequest, signal?: AbortSignal): Promise<MarkdownCompileResult> {
  if (signal?.aborted) return Promise.reject(abortError());
  const id = nextId++;
  const encoded: MarkdownWorkerRequest = { kind: "compile", id, request };
  const activeWorker = spawnWorker();
  if (!activeWorker) return compileMarkdownAsync(request, () => Boolean(signal?.aborted));
  return new Promise<MarkdownCompileResult>((resolve, reject) => {
    const cleanup = () => {
      signal?.removeEventListener("abort", onAbort);
    };
    const onAbort = () => {
      if (!pending.delete(id)) return;
      cleanup();
      postOptional({ kind: "cancel", id });
      reject(abortError());
    };
    const entry: CompileEntry = {
      kind: "compile",
      id,
      request,
      signal,
      resolve,
      reject,
      cleanup,
      sendCancel: () => postOptional({ kind: "cancel", id }),
    };
    signal?.addEventListener("abort", onAbort, { once: true });
    pending.set(id, entry);
    postToWorker(activeWorker, encoded);
  });
}

/** Asks the worker to load lowlight's grammars while the page is idle; resolves when they are ready. */
export function warmupMarkdownWorker(): Promise<void> {
  const activeWorker = spawnWorker();
  if (!activeWorker) return mainLowlight().then(() => undefined);
  const id = nextId++;
  return new Promise<void>((resolve, reject) => {
    const entry: WarmupEntry = { kind: "warmup", id, resolve, reject, cleanup: () => {} };
    pending.set(id, entry);
    postToWorker(activeWorker, { kind: "warmup", id });
  });
}

export interface HighlightRequestHandle {
  done: Promise<HighlightIr | null>;
  setPriority(priority: HighlightPriority): void;
}

/** Highlights one code block in the worker with viewport priority, progressive chunks and AbortSignal cancellation. */
export function requestHighlight(options: {
  className: string;
  text: string;
  priority: HighlightPriority;
  signal?: AbortSignal;
  onProgress?: (partial: HighlightIr) => void;
}): HighlightRequestHandle {
  const { className, text, priority, signal, onProgress } = options;
  if (signal?.aborted) return { done: Promise.reject(abortError()), setPriority: () => {} };
  const id = nextId++;
  const activeWorker = spawnWorker();
  if (activeWorker) {
    let currentPriority = priority;
    let resolveDone!: (result: HighlightIr | null) => void;
    let rejectDone!: (error: unknown) => void;
    const done = new Promise<HighlightIr | null>((resolve, reject) => {
      resolveDone = resolve;
      rejectDone = reject;
    });
    // Avoid an unhandled rejection when callers only use onProgress and ignore `done`.
    done.catch(() => {});
    const cleanup = () => {
      signal?.removeEventListener("abort", onAbort);
    };
    const onAbort = () => {
      if (!pending.delete(id)) return;
      cleanup();
      postOptional({ kind: "cancel", id });
      rejectDone(abortError());
    };
    const entry: HighlightEntry = {
      kind: "highlight",
      id,
      className,
      text,
      priority,
      signal,
      onProgress,
      resolve: resolveDone,
      reject: rejectDone,
      cleanup,
      sendCancel: () => postOptional({ kind: "cancel", id }),
    };
    signal?.addEventListener("abort", onAbort, { once: true });
    pending.set(id, entry);
    postToWorker(activeWorker, { kind: "highlight", id, className, text, priority });
    return {
      done,
      setPriority(next: HighlightPriority) {
        if (next === currentPriority) return;
        currentPriority = next;
        if (pending.get(id)?.kind === "highlight") {
          postOptional({ kind: "priority", id, priority: next });
        }
      },
    };
  }
  // Seamless main-thread fallback: load the grammars lazily and highlight when they arrive.
  const done = (async () => {
    const low = await mainLowlight();
    if (signal?.aborted) throw abortError();
    const result = highlightTree(low, className, text);
    if (result) onProgress?.(result);
    if (signal?.aborted) throw abortError();
    return result;
  })();
  done.catch(() => {});
  return { done, setPriority: () => {} };
}

/** Tests: terminate the worker and forget pending requests and the failed flag. */
export function resetMarkdownWorkerForTests(): void {
  if (worker) {
    worker.onmessage = null;
    worker.onerror = null;
    worker.onmessageerror = null;
    worker.terminate();
  }
  worker = null;
  workerFailed = false;
  workerEverReady = false;
  workerRestarts = 0;
  for (const entry of pending.values()) entry.cleanup();
  pending.clear();
  nextId = 1;
}
