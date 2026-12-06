export interface TimelineMessage {
  readonly id: string;
  readonly role: string;
  readonly at: number;
}
export interface TimelineCard {
  readonly id: string;
  readonly at: number;
}
export interface TimelineEntry {
  readonly id: string;
  readonly messageId: string;
  readonly cardId: string;
}

/** A card follows its exchange, before the next input, so it never splits a streamed answer. */
export function mergeConversationTimeline(messages: readonly TimelineMessage[], cards: readonly TimelineCard[]): TimelineEntry[] {
  const byId = new Map<string, TimelineCard>();
  for (const card of cards) if (card.id) byId.set(card.id, card);
  const ordered = [...byId.values()].sort((a, b) => a.at - b.at || a.id.localeCompare(b.id));
  const result: TimelineEntry[] = [];
  let cursor = 0;
  const appendCard = (card: TimelineCard): void => { result.push({ id: 'feed:' + card.id, messageId: '', cardId: card.id }); };
  for (const message of messages) {
    if (message.role === 'user' && message.at > 0) {
      while (cursor < ordered.length && ordered[cursor].at < message.at) appendCard(ordered[cursor++]);
    }
    result.push({ id: 'message:' + message.id, messageId: message.id, cardId: '' });
  }
  while (cursor < ordered.length) appendCard(ordered[cursor++]);
  return result;
}

export interface TimelineRowIdentity { readonly id: string; }

// Limit positional arguments when a long cached history is opened in one pass.
function insertTimelineRange<T>(current: T[], at: number, next: readonly T[], start: number, end: number): void {
  const chunk = 2048;
  for (let i = start; i < end; i += chunk) {
    current.splice(at + i - start, 0, ...next.slice(i, Math.min(i + chunk, end)));
  }
}

/** Keep one observed array and describe insertion positions to native Repeat/List. */
export function reconcileTimelineRows<T extends TimelineRowIdentity>(current: T[], next: readonly T[], same: (a: T, b: T) => boolean = (a, b) => a === b): void {
  let start = 0, oldEnd = current.length, newEnd = next.length;
  while (start < oldEnd && start < newEnd && current[start].id === next[start].id) {
    if (!same(current[start], next[start])) current[start] = next[start];
    start++;
  }
  while (oldEnd > start && newEnd > start && current[oldEnd - 1].id === next[newEnd - 1].id) {
    oldEnd--; newEnd--;
    if (!same(current[oldEnd], next[newEnd])) current[oldEnd] = next[newEnd];
  }
  if (oldEnd === start || newEnd === start) {
    if (oldEnd > start) current.splice(start, oldEnd - start);
    if (newEnd > start) insertTimelineRange(current, start, next, start, newEnd);
    return;
  }

  const wanted = new Set<string>();
  for (let i = start; i < newEnd; i++) wanted.add(next[i].id);
  const retained = new Set<string>();
  for (let end = oldEnd; end > start;) {
    if (wanted.has(current[end - 1].id)) {
      retained.add(current[--end].id);
    } else {
      let begin = end - 1;
      while (begin > start && !wanted.has(current[begin - 1].id)) begin--;
      current.splice(begin, end - begin);
      end = begin;
    }
  }
  for (let index = start; index < newEnd;) {
    if (current[index]?.id === next[index].id) {
      if (!same(current[index], next[index])) current[index] = next[index];
      index++;
    } else if (retained.has(next[index].id)) {
      const previous = current.findIndex((row: T, i: number) => i > index && row.id === next[index].id);
      current.splice(previous, 1); current.splice(index, 0, next[index]); index++;
    } else {
      let end = index + 1;
      while (end < newEnd && !retained.has(next[end].id)) end++;
      insertTimelineRange(current, index, next, index, end);
      index = end;
    }
  }
}
