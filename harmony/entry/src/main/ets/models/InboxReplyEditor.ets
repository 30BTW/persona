import type { InboxDocChange } from '../core/InboxActions';
import type { InboxReplyPreview, InboxWorkspace } from './InboxWorkspace';

/** One proposal per mounted sheet. Nothing here is a write to the user's reply. */
@ObservedV2
export class InboxReplyEditor {
  @Trace draftText: string = '';
  @Trace generating: boolean = false;
  @Trace generationError: string = '';
  @Trace private preview: InboxReplyPreview | null = null;
  private request: number = 0;
  private edits: number = 0;
  private itemId: string = '';
  private inbox: InboxWorkspace | undefined;

  get draftReplyChanges(): InboxDocChange[] {
    return this.preview && this.preview.current() ? this.preview.changes : [];
  }

  open(inbox: InboxWorkspace, itemId: string): void {
    if (this.inbox === inbox && this.itemId === itemId) return;
    this.close();
    this.inbox = inbox;
    this.itemId = itemId;
    this.preview = inbox.savedReplyPreview(itemId);
    this.draftText = this.preview?.draft || '';
    if (!this.draftText && itemId) void this.generate('');
  }

  close(): void {
    this.request++;
    this.generating = false;
    this.generationError = '';
    this.itemId = '';
    this.inbox = undefined;
    this.draftText = '';
    this.preview = null;
  }

  edit(text: string): void {
    if (text === this.draftText) return;
    this.edits++;
    this.draftText = text;
  }

  async generate(prompt: string): Promise<void> {
    const inbox = this.inbox, itemId = this.itemId;
    if (!inbox || !itemId || this.generating) return;
    const request = ++this.request, edits = this.edits;
    this.generating = true;
    this.generationError = '';
    try {
      const result = await inbox.fetchDraftReply(itemId, prompt);
      if (request !== this.request || edits !== this.edits) return;
      if (!result || !result.current()) { this.generationError = 'request_updated'; return; }
      this.preview = result;
      this.draftText = result.draft;
    } catch (error) {
      if (request === this.request && edits === this.edits) this.generationError = (error as Error).message || 'failed';
    } finally {
      if (request === this.request) this.generating = false;
    }
  }

  apply(includeChanges: boolean, accept: (text: string, changes: InboxDocChange[], preview: InboxReplyPreview) => boolean): boolean {
    const preview = this.preview;
    if (!preview || !preview.current()) { this.generationError = 'request_updated'; return false; }
    const changes = includeChanges ? preview.changes : [];
    if (!this.draftText.trim() && !changes.length) return false;
    if (accept(this.draftText, changes, preview)) return true;
    this.generationError = 'request_updated';
    return false;
  }
}
