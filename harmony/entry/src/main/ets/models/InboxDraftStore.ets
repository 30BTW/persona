import { EditorRevision } from '../core/EditorRevision';
import type { ClientModel, ClientViewLease } from './ClientModel';
import { Wire } from './Wire';

export class InboxReplyChoice {
  readonly id: string;
  readonly revision: number;
  readonly record: string;
  readonly text: string;
  readonly summary: string;

  constructor(id: string, revision: number, record: string) {
    this.id = id;
    this.revision = revision;
    this.record = record;
    const data = Wire.parse(record);
    this.text = Wire.text(data, 'text');
    const changes = Wire.rows(Wire.object(data, 'agent'), 'changes');
    const lines = changes.map((change: Record<string, Object>): string =>
      [Wire.text(change, 'ref'), Wire.text(change, 'field'), Wire.text(change, 'value')].join(' · '));
    const mentions = Wire.rows(data, 'mentions').map((mention: Record<string, Object>): string =>
      '@' + Wire.text(mention, 'name') + ' · ' + Wire.text(mention, 'ref'));
    const replyTo = Wire.text(data, 'reply_to');
    this.summary = [this.text].concat(mentions, lines, replyTo ? ['↪ ' + replyTo] : []).join('\n').trim();
  }
}

// The top-level record is still readable by earlier releases. A stale editor
// keeps a separate recoverable branch, updated in place on subsequent input.
function replyVersions(raw: string): Map<string, string> {
  const versions = new Map<string, string>();
  const primary = raw ? Wire.parse(raw) : Wire.payload(['text'], ['']);
  const variants = Wire.rows(primary, 'reply_variants');
  primary['reply_variants'] = [];
  versions.set('', JSON.stringify(primary));
  for (const variant of variants) {
    const id = Wire.text(variant, 'id'), record = Wire.text(variant, 'record');
    if (id && record) versions.set(id, record);
  }
  return versions;
}

class InboxReplyEdit {
  readonly editor: string;
  readonly payload: string;
  constructor(editor: string, payload: string) {
    this.editor = editor;
    this.payload = payload;
  }

  branch(raw: string): string {
    const versions = replyVersions(raw);
    versions.set(this.editor, this.payload);
    const primary = Wire.parse(versions.get('') || '{}');
    const variants: Record<string, Object>[] = [];
    for (const pair of versions) {
      if (pair[0]) variants.push(Wire.payload(['id', 'record'], [pair[0], pair[1]]));
    }
    primary['reply_variants'] = variants;
    return JSON.stringify(primary);
  }
}

class DraftLeaseBinding {
  readonly valid: () => boolean;
  readonly read: () => Promise<string>;
  readonly write: (value: string) => Promise<void>;
  readonly compareAndWrite?: (expected: string, value: string) => Promise<void>;
  constructor(key: string, client: ClientModel, lease?: ClientViewLease) {
    const scope = client.scope();
    this.valid = lease ? lease.valid : (): boolean => client.scope() === scope;
    this.read = lease ? lease.read : (): Promise<string> => client.loadView(key);
    this.write = lease ? lease.write : (value: string): Promise<void> => client.saveView(key, value);
    this.compareAndWrite = lease?.compareAndWrite;
  }
}

function isClosedHandleError(failure: Error): boolean {
  return failure.message === 'storage_unavailable' || failure.message === 'cache_unavailable';
}

// Windows on a draft share the edit clock and ordered writes. A closed sheet
// releases its reader, but a pending delivery or unsaved edit retains the draft.
export class InboxDraftStore {
  private static stores: WeakMap<Object, Map<string, InboxDraftStore>> = new WeakMap();

  static acquire(client: ClientModel, key: string): InboxDraftStore {
    const lease = client.captureView?.(key);
    const owner = lease?.storageOwner || client;
    const identity = JSON.stringify([lease?.storageKey || JSON.stringify([client.scope(), key]), lease?.epoch || 0]);
    let store = InboxDraftStore.stores.get(owner);
    if (!store) {
      store = new Map<string, InboxDraftStore>();
      InboxDraftStore.stores.set(owner, store);
    }
    for (const pair of store) {
      if (!pair[1].valid()) store.delete(pair[0]);
    }
    let draft = store.get(identity);
    if (!draft || !draft.valid()) {
      draft = new InboxDraftStore(store, identity, key, client, lease);
      store.set(identity, draft);
    } else {
      draft.attachBinding(client, lease);
    }
    draft.retain();
    return draft;
  }

  readonly key: string;
  readonly edits: EditorRevision = new EditorRevision();
  private readonly store: Map<string, InboxDraftStore>;
  private readonly identity: string;
  private readonly bindings: Map<ClientModel, DraftLeaseBinding> = new Map();
  private readonly listeners: Set<() => void> = new Set();
  private readonly deliveryListeners: Set<(state: string, clearedRevision: number) => Promise<void>> = new Set();
  private deliveryId: string = '';
  private deliveryRevision: number = 0;
  private readers: number = 0;
  private saved: string | undefined = undefined;
  private latest: string | undefined = undefined;
  private writes: Promise<void> = Promise.resolve();
  private pending: number = 0;
  private pendingEdits: number = 0;
  private pendingEdit: InboxReplyEdit | undefined = undefined;
  private conflictEpoch: number = 0;
  private unsaved: boolean = false;

  private constructor(store: Map<string, InboxDraftStore>, identity: string, key: string, client: ClientModel,
    lease?: ClientViewLease) {
    this.store = store; this.identity = identity; this.key = key;
    this.attachBinding(client, lease);
  }

  private attachBinding(client: ClientModel, lease?: ClientViewLease): void {
    const next = new DraftLeaseBinding(this.key, client, lease);
    this.bindings.set(client, next);
    for (const pair of Array.from(this.bindings.entries())) {
      if (pair[0] !== client && !pair[1].valid()) this.bindings.delete(pair[0]);
    }
  }

  private liveBindings(): DraftLeaseBinding[] {
    const out: DraftLeaseBinding[] = [];
    for (const pair of Array.from(this.bindings.entries())) {
      if (pair[1].valid()) out.push(pair[1]);
      else this.bindings.delete(pair[0]);
    }
    return out;
  }

  private async readLease(): Promise<string> {
    const candidates = this.liveBindings();
    if (!candidates.length) throw new Error('request_updated');
    let lastError: Error | undefined = undefined;
    for (let i = 0; i < candidates.length; i++) {
      try {
        return await candidates[i].read();
      } catch (failure) {
        const err = failure as Error;
        if (!isClosedHandleError(err) || i === candidates.length - 1) throw err;
        lastError = err;
      }
    }
    throw lastError || new Error('storage_unavailable');
  }

  valid(): boolean { return this.liveBindings().length > 0; }
  epoch(): number { return this.conflictEpoch; }
  retain(): void { this.readers++; }
  release(): void { this.readers--; this.prune(); }
  private prune(): void {
    if (!this.readers && !this.pending && (!this.unsaved || !this.valid()) && this.store.get(this.identity) === this) {
      this.store.delete(this.identity);
    }
  }

  async load(stillCurrent?: () => boolean): Promise<void> {
    if (!this.valid()) throw new Error('request_updated');
    if (this.saved !== undefined && this.latest !== undefined) return;
    const version = this.edits.capture();
    const raw = await this.readLease();
    if (!this.valid()) throw new Error('request_updated');
    if (stillCurrent && !stillCurrent()) return;
    if (this.saved === undefined) {
      if (this.edits.current(version) && this.latest === undefined) {
        this.saved = raw;
        this.latest = raw;
      } else if (this.unsaved && this.pendingEdit) {
        this.saved = raw;
        this.latest = this.pendingEdit.branch(raw);
        this.edits.edit();
        this.publishConflict();
      }
    }
  }

  hasBaseline(): boolean { return this.saved !== undefined; }
  value(): string { return this.latest || ''; }
  failed(): boolean { return this.unsaved; }

  sendingReply(): boolean { return !!this.deliveryId; }

  onReplyDelivery(listener: (state: string, clearedRevision: number) => Promise<void>): () => void {
    this.deliveryListeners.add(listener);
    return (): void => { this.deliveryListeners.delete(listener); };
  }

  // Route dismissal releases a reader, never an admitted delivery. A reopened
  // editor shares this lease until the operation settles or the epoch retires.
  beginReplyDelivery(id: string, revision: number): boolean {
    if (!id || this.deliveryId || !this.valid() || !this.edits.current(revision) || this.replyChoices().length) return false;
    this.deliveryId = id;
    this.deliveryRevision = revision;
    this.retain();
    for (const listener of Array.from(this.deliveryListeners)) void listener('sending', -1);
    return true;
  }

  async finishReplyDelivery(id: string, state: string): Promise<void> {
    if (this.deliveryId !== id) return;
    try {
      let clearedRevision = -1;
      if (state === 'sent' && this.valid() && this.edits.consume(this.deliveryRevision)) {
        clearedRevision = this.edits.capture();
        // Preserve the compare-and-write predecessor even if an earlier local
        // save discovers an external edit while the receipt waits in the queue.
        try {
          const clearRaw = JSON.stringify(Wire.payload(['text', 'reply_to', 'thread'], ['', '', false]));
          await this.saveReplyState(clearRaw);
          if (this.latest === clearRaw) clearedRevision = this.edits.capture();
        } catch (error) {
          if ((error as Error).message !== 'request_updated') state = 'draft_save_failed';
        }
      }
      this.deliveryId = '';
      await Promise.allSettled(Array.from(this.deliveryListeners).map(
        (listener: (state: string, cleared: number) => Promise<void>) => listener(state, clearedRevision)));
    } finally {
      this.release();
    }
  }

  onReplyConflict(listener: () => void): () => void {
    this.listeners.add(listener);
    return (): void => { this.listeners.delete(listener); };
  }

  private publishConflict(): void {
    for (const notify of Array.from(this.listeners)) notify();
  }

  replyChoices(): InboxReplyChoice[] {
    const raw = this.value();
    if (!raw.includes('"reply_variants"')) return [];
    const versions = replyVersions(raw);
    const choices: InboxReplyChoice[] = [];
    if (versions.size > 1) {
      for (const pair of versions) choices.push(new InboxReplyChoice(pair[0], this.edits.capture(), pair[1]));
    }
    return choices;
  }

  // Capture the writer's displayed revision before advancing the shared clock.
  editReply(displayed: number, editor: string, payload: string): Promise<void> {
    if (this.saved === undefined && this.pendingEdits === 0) {
      return this.ordered(async (): Promise<void> => {
        throw new Error('request_updated');
      });
    }
    const edit = new InboxReplyEdit(editor, payload);
    const conflict = !this.edits.current(displayed) || this.replyChoices().length > 0;
    const next = conflict ? edit.branch(this.value()) : payload;
    this.edits.edit();
    const write = this.persist(next, edit);
    if (conflict) this.publishConflict();
    return write;
  }

  async chooseReply(choice: InboxReplyChoice): Promise<boolean> {
    let chosen = false;
    await this.ordered(async (): Promise<void> => {
      if (!this.valid() || this.saved === undefined || !this.edits.current(choice.revision)) return;
      const versions = replyVersions(this.value());
      if (versions.size < 2 || versions.get(choice.id) !== choice.record) return;
      try {
        await this.write(this.saved, choice.record);
      } catch (failure) {
        if ((failure as Error).message === 'request_updated' && this.valid()) {
          const external = await this.readLease();
          if (this.edits.consume(choice.revision)) {
            this.saved = external;
            this.latest = external;
            this.publishConflict();
          }
        }
        throw failure as Error;
      }
      this.saved = choice.record;
      // A third edit made while this transaction waited already queued a full
      // conflict snapshot. It must still be presented for explicit resolution.
      if (!this.edits.consume(choice.revision)) return;
      this.latest = choice.record;
      this.unsaved = false;
      chosen = true;
      this.publishConflict();
    });
    return chosen;
  }

  save(raw: string): Promise<void> { return this.persist(raw); }

  saveAtEpoch(expectedEpoch: number, raw: string): Promise<void> {
    return this.persist(raw, undefined, undefined, expectedEpoch);
  }

  // Automatic writebacks may consume only the value known when admitted.
  // A queued edit can discover an external conflict before an ACK runs.
  saveReplyState(raw: string): Promise<void> { return this.persist(raw, undefined, this.value()); }

  private async write(expected: string, raw: string): Promise<void> {
    const candidates = this.liveBindings();
    if (!candidates.length) throw new Error('request_updated');
    let lastError: Error | undefined = undefined;
    for (let i = 0; i < candidates.length; i++) {
      try {
        const binding = candidates[i];
        if (binding.compareAndWrite) await binding.compareAndWrite(expected, raw);
        else await binding.write(raw);
        return;
      } catch (failure) {
        const err = failure as Error;
        if (!isClosedHandleError(err) || i === candidates.length - 1) throw err;
        lastError = err;
      }
    }
    throw lastError || new Error('storage_unavailable');
  }

  private persist(raw: string, edit?: InboxReplyEdit, predecessor?: string, expectedEpoch?: number): Promise<void> {
    const epoch = expectedEpoch !== undefined ? expectedEpoch : this.conflictEpoch;
    if (edit) {
      if (this.saved === undefined && this.pendingEdits === 0) {
        return this.ordered(async (): Promise<void> => {
          throw new Error('request_updated');
        });
      }
      this.pendingEdits++;
      this.pendingEdit = edit;
      this.latest = raw;
      return this.ordered(async (): Promise<void> => {
        let branched = false;
        let sawConflict = false;
        let resolvedExpected: string | undefined = undefined;
        let branchedSnapshot = raw;
        try {
          if (!this.valid()) throw new Error('request_updated');
          const rebasedFromConflict = epoch !== this.conflictEpoch;
          if (rebasedFromConflict) sawConflict = true;
          if (this.saved === undefined) {
            this.saved = await this.readLease();
            if (!this.valid()) throw new Error('request_updated');
          }
          let expected = this.saved;
          resolvedExpected = expected;
          // An external writer or preceding non-edit reload may have advanced the
          // baseline while this user edit waited in the queue. Preserve both branches.
          let next = rebasedFromConflict || (expected.includes('"reply_variants"') && replyVersions(expected).size > 1) ?
            edit.branch(expected) : raw;
          if (next !== raw) {
            branched = true;
            branchedSnapshot = next;
          }
          for (let attempt = 0; ; attempt++) {
            try {
              await this.write(expected, next);
              break;
            } catch (failure) {
              if ((failure as Error).message !== 'request_updated' || !this.valid() || attempt >= 2) throw failure as Error;
              sawConflict = true;
              expected = await this.readLease();
              resolvedExpected = expected;
              next = edit.branch(expected);
              branched = true;
              branchedSnapshot = next;
            }
          }
          this.saved = next;
          this.unsaved = false;
          if (this.pendingEdit === edit) this.pendingEdit = undefined;
          if (this.latest === raw && next !== raw) {
            this.latest = next;
            this.edits.edit();
            this.publishConflict();
          }
        } catch (failure) {
          const conflict = (failure as Error).message === 'request_updated';
          // On a failed rebase (or missing baseline), never leave an unbranched
          // latest paired with a plain external saved baseline: force future edits
          // and reopens to keep both the external draft and this local branch.
          if (branched || sawConflict || resolvedExpected === undefined || conflict) {
            this.conflictEpoch++;
            if (conflict || (sawConflict && !branched)) this.saved = undefined;
            else if (resolvedExpected !== undefined) this.saved = resolvedExpected;
            if (branched && this.latest === raw) {
              this.latest = branchedSnapshot;
              this.edits.edit();
              this.publishConflict();
            }
          }
          this.unsaved = this.valid();
          throw failure as Error;
        } finally {
          this.pendingEdits--;
        }
      });
    }

    if (this.saved === undefined || epoch !== this.conflictEpoch) {
      return this.ordered(async (): Promise<void> => {
        throw new Error('request_updated');
      });
    }
    const writeRevision = this.edits.capture();
    if (this.pendingEdits === 0) this.latest = raw;
    return this.ordered(async (): Promise<void> => {
      try {
        if (epoch !== this.conflictEpoch || this.saved === undefined) throw new Error('request_updated');
        const expected = this.saved;
        if (predecessor !== undefined && predecessor !== expected && !this.unsaved) {
          if (this.pendingEdits === 0 && this.latest === raw) {
            this.latest = expected;
            this.edits.reset();
            this.publishConflict();
          }
          return;
        }
        await this.write(expected, raw);
        this.saved = raw;
        if (this.pendingEdits === 0 && this.edits.current(writeRevision)) {
          if (this.latest !== raw) {
            this.latest = raw;
            this.edits.edit();
          }
          this.unsaved = false;
          this.pendingEdit = undefined;
        }
      } catch (failure) {
        // ACKs and previews cannot rebase on an external edit. Transient I/O
        // errors retain the unsaved value across the last reader detaching.
        if (epoch !== this.conflictEpoch) throw failure as Error;
        const conflict = (failure as Error).message === 'request_updated';
        if (conflict) {
          this.conflictEpoch++;
          this.saved = undefined;
          if (this.pendingEdits === 0) {
            this.latest = undefined;
            this.edits.reset();
            this.unsaved = false;
          } else {
            this.unsaved = this.valid();
          }
          if (this.valid()) {
            try {
              const external = await this.readLease();
              if (this.valid() && this.saved === undefined) {
                this.saved = external;
                if (this.pendingEdits === 0) {
                  this.latest = external;
                  this.edits.reset();
                }
              }
            } catch (_) {
              if (this.pendingEdits === 0) this.unsaved = false;
            }
          }
          if (this.pendingEdits === 0) this.publishConflict();
        } else {
          if (this.pendingEdits === 0 && this.edits.current(writeRevision)) {
            if (this.latest !== raw) {
              this.latest = raw;
              this.edits.edit();
            }
            this.pendingEdit = undefined;
          }
          this.unsaved = (this.saved !== undefined || this.pendingEdits > 0) && this.valid();
        }
        throw failure as Error;
      }
    });
  }

  private ordered(commit: () => Promise<void>): Promise<void> {
    this.pending++;
    const write = this.writes.then(commit).finally((): void => {
      this.pending--;
      this.prune();
    });
    this.writes = write.then((): void => undefined, (): void => undefined);
    return write;
  }
}
