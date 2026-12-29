// Keep the side editor separate from the main composer, but bind its exact
// revision to the same durable client message ID as the send controller.
export class SideReplyAttempt {
  readonly key: string;
  readonly version: number;
  owner: Object | undefined;

  constructor(key: string, version: number, owner: Object) {
    this.key = key;
    this.version = version;
    this.owner = owner;
  }
}

interface SideDraftObserver {
  changed: (text: string) => void;
  settled: (operation: string, sourceOwner?: Object, state?: string) => void;
}

class SideReplyDraft {
  text: string = '';
  version: number = 0;
  operation: string = '';
  sending?: SideReplyAttempt;
  readonly listeners: Set<SideDraftObserver> = new Set();
}

export class SideReplyDrafts {
  private readonly drafts: Map<string, SideReplyDraft> = new Map();
  private static readonly retainedLimit: number = 64;

  key(target: string, pairing: number): string {
    return JSON.stringify([target, pairing]);
  }

  private touch(key: string, draft: SideReplyDraft): void {
    this.drafts.delete(key);
    this.drafts.set(key, draft);
  }

  private prune(key: string, draft: SideReplyDraft): void {
    if (!draft.text && !draft.listeners.size && !draft.sending) this.drafts.delete(key);
    let retained = 0;
    for (const candidate of this.drafts.values()) {
      if (candidate.text || candidate.sending) retained++;
    }
    if (retained <= SideReplyDrafts.retainedLimit) return;
    for (const old of this.drafts.keys()) {
      if (old === key) continue;
      const candidate = this.drafts.get(old);
      if (!candidate || candidate.listeners.size || candidate.sending || !candidate.text) continue;
      this.drafts.delete(old);
      retained--;
      if (retained <= SideReplyDrafts.retainedLimit) break;
    }
  }

  observe(
    key: string,
    changed: (text: string) => void,
    settled: (operation: string, sourceOwner?: Object, state?: string) => void
  ): () => void {
    const draft = this.drafts.get(key) || new SideReplyDraft();
    const observer: SideDraftObserver = { changed: changed, settled: settled };
    this.touch(key, draft);
    draft.listeners.add(observer);
    changed(draft.text);
    this.prune(key, draft);
    return (): void => {
      draft.listeners.delete(observer);
      this.prune(key, draft);
    };
  }

  edit(key: string, text: string): void {
    const draft = this.drafts.get(key);
    if (!draft || draft.text === text) return;
    draft.version++;
    draft.text = text;
    draft.operation = '';
    if (draft.text || draft.listeners.size || draft.sending) this.touch(key, draft);
    for (const observer of Array.from(draft.listeners)) {
      try {
        observer.changed(text);
      } catch (err) {
        // One listener failure must not block peer observers.
        console.warn('side_reply_drafts:changed_observer_failed', err instanceof Error ? err.message : 'error');
      }
    }
    this.prune(key, draft);
  }

  begin(key: string, owner: Object): SideReplyAttempt | undefined {
    const draft = this.drafts.get(key);
    if (!draft || !draft.text.trim() || draft.sending) return undefined;
    const attempt = new SideReplyAttempt(key, draft.version, owner);
    draft.sending = attempt;
    return attempt;
  }

  staged(owner: Object, target: string, pairing: number, id: string): void {
    const draft = this.drafts.get(this.key(target, pairing));
    const attempt = draft?.sending;
    if (!draft || !attempt || attempt.owner !== owner || draft.version !== attempt.version) return;
    draft.operation = id;
    attempt.owner = undefined;
  }

  finish(attempt: SideReplyAttempt, accepted: boolean): void {
    const draft = this.drafts.get(attempt.key);
    if (!draft || draft.sending !== attempt) return;
    draft.sending = undefined;
    // An ambiguous HTTP result leaves the operation bound until its echo or a new edit.
    // A mid-flight edit advances draft.version, so release the send lock without erasing it.
    if (accepted && draft.version === attempt.version) this.edit(attempt.key, '');
    else this.prune(attempt.key, draft);
  }

  acknowledge(target: string, pairing: number, operation: string): void {
    if (!operation) return;
    const key = this.key(target, pairing);
    if (this.drafts.get(key)?.operation === operation) this.edit(key, '');
  }

  // A replacement view may already hold the previous pending row. Only ask
  // it to reload once the corresponding outbox transition is durable.
  settled(target: string, pairing: number, operation: string, sourceOwner?: Object, state?: string): void {
    if (!operation) return;
    const draft = this.drafts.get(this.key(target, pairing));
    if (!draft) return;
    for (const observer of Array.from(draft.listeners)) {
      try {
        observer.settled(operation, sourceOwner, state);
      } catch (err) {
        // One listener failure must not block peer observers.
        console.warn('side_reply_drafts:settled_observer_failed', err instanceof Error ? err.message : 'error');
      }
    }
  }
}

export const sideReplyDrafts: SideReplyDrafts = new SideReplyDrafts();
