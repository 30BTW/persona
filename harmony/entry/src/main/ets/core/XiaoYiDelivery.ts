import { messageCustody } from './TransportPolicy.ts';
import type { MessageReceiptTarget } from './TransportPolicy.ts';
import { utf8Bytes } from './TranscriptCache.ts';

export interface XiaoYiTranscriptEntry {
  seq: number;
  kind: string;
  role: string;
  text: string;
  clientMsgId?: string;
  withdrawn?: boolean;
  truncated?: boolean;
}

/** Transport success can also acknowledge custody. Only the manager owns retries. */
export type XiaoYiDelivery = 'submitted' | 'waiting' | 'failed' | 'pending' | 'unknown';

export function xiaoYiDelivery(reply: Record<string, Object>, operation: string,
  target: MessageReceiptTarget = 'agent'): XiaoYiDelivery {
  const state = reply['state'], delivered = reply['delivered'];
  if (state === 'unknown' || delivered === 'unknown' || reply['error'] !== undefined) return 'unknown';
  if (state === 'pending' || delivered === 'pending') return 'pending';
  if (delivered === 'later') {
    if (messageCustody(reply, operation, target) !== 'held') return 'unknown';
    const held = reply['undelivered'] as Record<string, Object>;
    return held['state'] === 'waiting' ? 'waiting' : 'failed';
  }
  if (reply['ok'] === false || state === 'failed' || delivered === 'none') return 'failed';
  // Older 200 responses have no delivery field. A new, unrecognized outcome is never success.
  if (delivered !== undefined && delivered !== 'yes') return 'unknown';
  if (state !== undefined && state !== 'done' && state !== 'delivered') return 'unknown';
  return 'submitted';
}

export function xiaoYiIntentStatus(delivery: XiaoYiDelivery): string {
  if (delivery === 'waiting') return 'queued';
  if (delivery === 'failed') return 'needs_screen';
  return delivery === 'submitted' ? 'ok' : delivery;
}

const MAX_ANSWER_BYTES: number = 128 * 1024;
const MAX_ANSWER_SEGMENTS: number = 512;

/**
 * One submitted question owns the interval from its exact echo to the next owner input.
 * The cursor covers lines, including lines with no visible item. Never combine history
 * generations, skip a missing page, or emit an earlier answer while waiting for the echo.
 */
export class XiaoYiReplyWindow {
  cursor: number;
  closed: boolean = false;
  private readonly operation: string;
  private readonly prompt: string;
  private history: string;
  private matched: boolean = false;
  private legacy: boolean;
  private segments: string[] = [];
  private bytes: number = 0;

  constructor(operation: string, prompt: string, baseline: number, history: string, legacy: boolean) {
    this.operation = operation;
    this.prompt = prompt;
    this.cursor = baseline;
    this.history = history;
    this.legacy = legacy;
  }

  private append(text: string): boolean {
    const clean = text.trim();
    if (!clean) return true;
    if (this.segments.length >= MAX_ANSWER_SEGMENTS || clean.length > MAX_ANSWER_BYTES) return false;
    this.bytes += utf8Bytes(clean) + (this.segments.length > 0 ? 2 : 0);
    if (this.bytes > MAX_ANSWER_BYTES) return false;
    this.segments.push(clean);
    return true;
  }

  advance(items: readonly XiaoYiTranscriptEntry[], from: number, to: number, history: string, more: boolean): boolean {
    if (history && this.history && history !== this.history) return false;
    if (history) this.history = history;
    if (!Number.isSafeInteger(from) || !Number.isSafeInteger(to) || from > this.cursor ||
      (to >= 0 && to < this.cursor)) return false;
    if (to >= 0 || from >= 0 || history || more) this.legacy = false;
    let last = this.cursor;
    for (const item of items) {
      if (!Number.isSafeInteger(item.seq) || item.seq <= 0 || (to >= 0 && item.seq > to)) return false;
      if (item.seq <= this.cursor) continue;
      if (item.seq < last) return false;
      last = item.seq;
      if (this.closed) continue;
      if (item.role === 'user') {
        const own = item.clientMsgId === this.operation;
        if (own && item.withdrawn) return false;
        if (item.withdrawn) continue;
        if (this.matched) {
          if (!own) this.closed = true;
          continue;
        }
        this.segments = [];
        this.bytes = 0;
        this.matched = own || (!item.clientMsgId && this.legacy && item.text.trim() === this.prompt);
        continue;
      }
      if (item.role !== 'assistant' || item.kind !== 'text' || item.withdrawn) continue;
      if (!this.matched) continue;
      if (item.truncated || !this.append(item.text)) return false;
    }
    const next = to < 0 ? last : to;
    if (more && next <= this.cursor) return false;
    this.cursor = next;
    return true;
  }

  acceptsQuestion(): boolean { return !this.closed && this.matched; }
  answer(): string { return this.matched ? this.segments.join('\n\n') : ''; }
}
