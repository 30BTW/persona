import { util } from '@kit.ArkTS';
import type { ClientModel } from './ClientModel';
import type { HubRepository } from './HubRepository';
import type { MutationRecord } from './MutationStore';
import { InboxDraftStore } from './InboxDraftStore';
import { Wire } from './Wire';

// The revision identifies a user edit, even if the user types and erases a character.
// The operation ID identifies a single confirmed delivery, not the editable successor.
export class InboxMailComposeSnapshot {
  readonly accountId: string;
  readonly to: string;
  readonly cc: string;
  readonly bcc: string;
  readonly subject: string;
  readonly text: string;
  readonly operationId: string;
  readonly revision: number;

  constructor(accountId: string, to: string, cc: string, bcc: string, subject: string, text: string,
    operationId: string, revision: number) {
    this.accountId = accountId; this.to = to; this.cc = cc; this.bcc = bcc; this.subject = subject;
    this.text = text; this.operationId = operationId; this.revision = revision;
  }

  fields(): Record<string, Object> {
    return Wire.payload(['account_id', 'to', 'cc', 'bcc', 'subject', 'text'],
      [this.accountId, this.to, this.cc, this.bcc, this.subject, this.text]);
  }
}

// One editor and ordered write stream per storage lease. The sheet can detach while a
// write or a delivery is pending. The captured lease never follows a new account.
@ObservedV2
export class InboxMailDraft {
  private static editors: WeakMap<InboxDraftStore, InboxMailDraft> = new WeakMap();

  static acquire(client: ClientModel, key: string, accountId: string): InboxMailDraft {
    const store = InboxDraftStore.acquire(client, key);
    let draft = InboxMailDraft.editors.get(store);
    if (!draft) {
      draft = new InboxMailDraft(store, accountId);
      InboxMailDraft.editors.set(store, draft);
    }
    draft.readers++;
    return draft;
  }

  readonly accountId: string;
  readonly loaded: Promise<void>;
  private readonly store: InboxDraftStore;
  private submitted: InboxMailComposeSnapshot | undefined = undefined;
  private writes: Promise<void> = Promise.resolve();
  private readers: number = 0;
  private storeEpoch: number = 0;
  private clearPending: boolean = false;
  private stopObserving?: () => void;
  @Trace ready: boolean = false;
  @Trace busy: boolean = false;
  @Trace state: string = 'draft';
  @Trace error: string = '';
  @Trace to: string = '';
  @Trace cc: string = '';
  @Trace bcc: string = '';
  @Trace subject: string = '';
  @Trace text: string = '';

  private constructor(store: InboxDraftStore, accountId: string) {
    this.store = store; this.accountId = accountId;
    this.loaded = this.restore();
  }

  private async restore(): Promise<void> {
    try {
      await this.store.load();
      this.storeEpoch = this.store.epoch();
      const raw = this.store.value();
      if (raw) {
        const record = Wire.parse(raw);
        if (Wire.text(record, 'account_id', this.accountId) !== this.accountId) throw new Error('account_changed');
        this.to = Wire.text(record, 'to'); this.cc = Wire.text(record, 'cc'); this.bcc = Wire.text(record, 'bcc');
        this.subject = Wire.text(record, 'subject'); this.text = Wire.text(record, 'text');
        // A pre-upgrade 'sending' record may have crossed the wire before a restart.
        this.state = Wire.text(record, 'state', 'draft');
        if (this.state === 'sending') this.state = 'unknown';
        if (this.state === 'sent' && !this.text) this.state = 'draft';
        const id = Wire.text(record, 'operation_id');
        if (id && (this.state === 'pending' || this.state === 'unknown')) {
          const successor = Wire.has(record, 'submitted');
          const sent = successor ? Wire.object(record, 'submitted') : record;
          if (Wire.text(sent, 'account_id') !== this.accountId) throw new Error('account_changed');
          this.submitted = new InboxMailComposeSnapshot(this.accountId, Wire.text(sent, 'to'), Wire.text(sent, 'cc'),
            Wire.text(sent, 'bcc'), Wire.text(sent, 'subject'), Wire.text(sent, 'text'), id, this.store.edits.capture());
          // Presence of the immutable handoff proves an intervening edit, even when all fields match again.
          if (successor) this.store.edits.edit();
        }
      }
      this.ready = true;
    } catch (_) {
      this.error = 'draft_restore_failed';
    }
  }

  release(): void {
    if (--this.readers === 0) this.stopWatching();
    this.store.release();
  }
  private stopWatching(): void {
    this.stopObserving?.();
    this.stopObserving = undefined;
  }
  flushed(): Promise<void> { return this.writes; }

  blocked(): boolean {
    return this.state === 'unknown' || this.state === 'pending' || this.state === 'sent' && !!this.text;
  }

  // The local journal is scoped to the captured Hub and manager. Only an exact terminal
  // receipt can consume an uncertain delivery. Missing, pending and unknown all stay blocked.
  async reconcile(repo: HubRepository, manager: string, clientOps: boolean = false, current?: () => boolean): Promise<void> {
    if (this.clearPending && this.store.epoch() !== this.storeEpoch) {
      this.clearPending = false;
    }
    if (this.readers && this.ready && !this.busy && this.clearPending && this.store.valid() &&
      this.store.epoch() === this.storeEpoch && (!current || current())) {
      if (await this.persist() === 'saved' && this.state === 'sent' && !this.text) this.state = 'draft';
    }
    const sent = this.submitted, journal = repo.mutations;
    if (!this.readers || !sent || !journal || this.busy || !this.ready || !this.blocked()) return;
    const valid = (): boolean => this.readers > 0 && (!current || current()) && this.submitted === sent &&
      this.store.valid() && !this.busy;
    try {
      await journal.load();
      if (!valid()) return;
      const record = journal.record(sent.operationId);
      if (record) {
        if (record.method !== 'POST' || record.path !== '/api/v1/mail/send' || record.manager && record.manager !== manager) return;
        this.stopWatching();
        this.stopObserving = journal.observeTerminal(record, (row: MutationRecord): void => this.resolve(sent, row.state));
        await this.flushed();
        return;
      }
      // A terminal row can fall out of the bounded journal while the sheet is closed.
      // Never infer delivery from eviction or replay a send to discover its outcome.
      if (!clientOps || !current) return;
      const receipt = await repo.call('/api/v1/ops/' + encodeURIComponent(sent.operationId));
      if (!valid() || !journal.ownsReceipt(sent.operationId, '/api/v1/mail/send', receipt)) return;
      const state = Wire.text(receipt, 'state');
      if (state === 'done' || state === 'failed') this.resolve(sent, state);
      await this.flushed();
    } catch (_) {
      if (valid()) this.error = 'result_unknown';
    }
  }

  private resolve(sent: InboxMailComposeSnapshot, state: string): void {
    if (!this.readers || this.submitted !== sent || this.busy || !this.store.valid() ||
      !['done', 'failed', 'checked'].includes(state)) return;
    this.stopWatching();
    this.error = '';
    this.complete(sent, state === 'done');
    void this.persist().then((result: 'saved' | 'conflict' | 'failed'): void => {
      if (result === 'failed') this.clearPending = true;
    });
  }

  private complete(sent: InboxMailComposeSnapshot, delivered: boolean): void {
    if (delivered && this.matches(sent) && this.store.edits.consume(sent.revision)) {
      this.to = ''; this.cc = ''; this.bcc = ''; this.subject = ''; this.text = '';
      this.state = 'sent';
    } else {
      // A failure or a manually reviewed unknown is still editable. A new attempt
      // always needs a fresh confirmation, including when the text did not change.
      this.store.edits.reset();
      this.state = 'draft';
    }
    this.submitted = undefined;
  }

  snapshot(confirm: boolean): InboxMailComposeSnapshot {
    return new InboxMailComposeSnapshot(this.accountId, this.to, this.cc, this.bcc, this.subject, this.text,
      confirm ? util.generateRandomUUID() : '', this.store.edits.capture());
  }

  matches(snapshot: InboxMailComposeSnapshot): boolean {
    return this.ready && this.store.valid() && this.accountId === snapshot.accountId && this.store.edits.current(snapshot.revision) &&
      this.to === snapshot.to && this.cc === snapshot.cc && this.bcc === snapshot.bcc &&
      this.subject === snapshot.subject && this.text === snapshot.text;
  }

  edit(field: string, value: string): void {
    if (!this.ready || this.blocked()) return;
    if (field === 'to' && this.to !== value) this.to = value;
    else if (field === 'cc' && this.cc !== value) this.cc = value;
    else if (field === 'bcc' && this.bcc !== value) this.bcc = value;
    else if (field === 'subject' && this.subject !== value) this.subject = value;
    else if (field === 'text' && this.text !== value) this.text = value;
    else return;
    this.store.edits.edit();
    if (this.state !== 'sending') this.state = 'draft';
    this.error = '';
    void this.persist();
  }

  // Persist both sides of the handoff together. Original keys stay readable by
  // older clients. A changed editor must never erase the pending receipt barrier.
  private persist(): Promise<'saved' | 'conflict' | 'failed'> {
    const record = this.snapshot(false).fields();
    record['state'] = this.state;
    record['operation_id'] = this.submitted?.operationId || '';
    if (this.submitted && !this.store.edits.current(this.submitted.revision) && this.state !== 'sent') {
      record['submitted'] = this.submitted.fields();
    }
    const write = this.store.saveAtEpoch(this.storeEpoch, JSON.stringify(record)).then((): 'saved' | 'conflict' | 'failed' => {
      this.clearPending = false;
      if (this.error === 'draft_save_failed' || this.error === 'request_updated') this.error = '';
      return 'saved';
    }, (failure: Error): 'saved' | 'conflict' | 'failed' => {
      const conflict = failure.message === 'request_updated';
      if (conflict) this.clearPending = false;
      this.error = conflict ? 'request_updated' : 'draft_save_failed';
      return conflict ? 'conflict' : 'failed';
    });
    this.writes = write.then((): void => {});
    return write;
  }

  async begin(snapshot: InboxMailComposeSnapshot): Promise<boolean> {
    if (this.busy || this.blocked() || !this.matches(snapshot)) return false;
    this.store.retain();
    this.busy = true;
    this.error = '';
    this.submitted = snapshot;
    this.state = 'sending';
    const result = await this.persist();
    if (result === 'saved') return true;
    if (result === 'conflict') {
      // External storage already advanced past this draft's baseline; roll back
      // only local state without writing over the newer external draft.
      this.clearPending = false;
      this.error = 'request_updated';
      this.complete(snapshot, false);
      this.busy = false;
      this.store.release();
      return false;
    }
    await this.finish(snapshot, 'draft', 'draft_save_failed');
    return false;
  }

  async finish(snapshot: InboxMailComposeSnapshot, outcome: string, error: string): Promise<boolean> {
    if (this.submitted !== snapshot) return false;
    this.error = error;
    this.state = outcome;
    if (outcome === 'sent' || outcome === 'draft') this.complete(snapshot, outcome === 'sent');
    let result: 'saved' | 'conflict' | 'failed' = 'failed';
    try {
      result = await this.persist();
      if (result === 'failed' && outcome === 'sent') this.clearPending = true;
    } finally {
      this.busy = false;
      this.store.release();
    }
    return result === 'saved';
  }
}
