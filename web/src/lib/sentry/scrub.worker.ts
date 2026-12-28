// Dedicated Web Worker for Sentry envelope scrubbing and gzip compression.
// Runs scrubEnvelope + CompressionStream("gzip") off the main thread so large rrweb DOM snapshots and JS profiles
// never block UI frames. Zero DOM dependencies: unknown page URLs are requested from the main thread once and cached.

import { pathPattern, scrubText } from "../error-reports";
import { scrubEnvelope, type Scrubbers } from "./scrub";

export interface ScrubWorkerRequest {
  id: number;
  body: string;
  origin: string;
  base: string;
  gzipFrom: number;
  needsScrub: boolean;
  pages: Record<string, string>;
}

export type ScrubWorkerReply =
  | { kind: "done"; id: number; body: ArrayBuffer | null; gzip: boolean }
  | { kind: "need-pages"; id: number; urls: string[] }
  | { kind: "error"; id: number };

const ENCODER = new TextEncoder();
const MAX_KNOWN_PAGES = 256;
const knownPages = new Map<string, string>();

function rememberPage(url: string, page: string): void {
  if (!knownPages.has(url) && knownPages.size >= MAX_KNOWN_PAGES) {
    const oldest = knownPages.keys().next().value;
    if (oldest !== undefined) knownPages.delete(oldest);
  }
  knownPages.set(url, page);
}

async function gzipBytes(bytes: Uint8Array): Promise<ArrayBuffer> {
  return new Response(
    new ReadableStream<BufferSource>({
      start(c) {
        c.enqueue(bytes as BufferSource);
        c.close();
      },
    }).pipeThrough(new CompressionStream("gzip")),
  ).arrayBuffer();
}

async function handle(req: ScrubWorkerRequest): Promise<void> {
  for (const [url, page] of Object.entries(req.pages)) rememberPage(url, page);

  let text: string | null = req.body;
  if (req.needsScrub) {
    const missing = new Set<string>();
    const scrubbers: Scrubbers = {
      pathPattern,
      scrubText,
      page: (url: string) => {
        const known = knownPages.get(url);
        if (known !== undefined) return known;
        missing.add(url);
        return "other";
      },
      control: () => "",
      origin: req.origin,
      base: req.base,
    };
    text = scrubEnvelope(req.body, scrubbers);
    if (missing.size > 0) {
      const reply: ScrubWorkerReply = { kind: "need-pages", id: req.id, urls: [...missing] };
      self.postMessage(reply);
      return;
    }
  }

  if (text === null) {
    const reply: ScrubWorkerReply = { kind: "done", id: req.id, body: null, gzip: false };
    self.postMessage(reply);
    return;
  }

  const encoded = ENCODER.encode(text);
  if (encoded.length > req.gzipFrom && typeof CompressionStream === "function" && typeof ReadableStream === "function") {
    try {
      const gz = await gzipBytes(encoded);
      const reply: ScrubWorkerReply = { kind: "done", id: req.id, body: gz, gzip: true };
      self.postMessage(reply, { transfer: [gz] });
      return;
    } catch {
      // Compression failed: fall back to transferring uncompressed bytes rather than dropping the envelope.
    }
  }
  const buf = encoded.buffer.slice(encoded.byteOffset, encoded.byteOffset + encoded.byteLength);
  const reply: ScrubWorkerReply = { kind: "done", id: req.id, body: buf, gzip: false };
  self.postMessage(reply, { transfer: [buf] });
}

self.onmessage = (event: MessageEvent<ScrubWorkerRequest>) => {
  const req = event.data;
  void handle(req).catch(() => {
    const reply: ScrubWorkerReply = { kind: "error", id: req.id };
    self.postMessage(reply);
  });
};
