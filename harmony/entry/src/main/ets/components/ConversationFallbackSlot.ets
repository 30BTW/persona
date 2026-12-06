import { parseModelFallbackView } from '../core/ModelFallback';
import type { FallbackView } from '../core/ModelFallback';
import { Tokens } from '../design/Tokens';
import type { ClientModel } from '../models/ClientModel';
import { switchBackFromFallbackAction } from '../models/ConversationWave38Support';
import { Wire } from '../models/Wire';
import { ModelFallbackCard } from './ModelFallbackCard';

@ComponentV2
export struct ConversationFallbackSlot {
  @Param @Require model: ClientModel;
  @Param sessionData: Record<string, Object> | undefined = undefined;
  @Param viewingHistory: boolean = false;
  @Param active: boolean = false;

  @Local private dismissedRevision: string = '';
  @Local private busy: boolean = false;
  @Local private errorMessage: string = '';

  @Monitor('model.selected')
  private selectedChanged(): void {
    this.dismissedRevision = '';
    this.errorMessage = '';
  }

  private resolvedData(): Record<string, Object> | undefined {
    const selected = this.model.selected;
    if (!selected) return undefined;
    if (selected.kind === 'session') return this.sessionData || selected.data();
    if (selected.kind === 'conversation') return selected.data();
    return undefined;
  }

  private activeFallback(): FallbackView | null {
    const selected = this.model.selected;
    if (!selected || (selected.kind !== 'session' && selected.kind !== 'conversation') || this.viewingHistory) return null;
    const view = parseModelFallbackView(this.resolvedData());
    if (!view || view.revisionKey === this.dismissedRevision) return null;
    return view;
  }

  private isWorking(): boolean {
    const data = this.resolvedData();
    return Wire.text(data || {}, 'state') === 'working' || this.model.turnWorking();
  }

  private async handleSwitchBack(): Promise<void> {
    const owner = this.model;
    const row = owner.selected;
    if (!row || (row.kind !== 'session' && row.kind !== 'conversation') || !row.machine || !(row.session || row.id) || this.busy) return;
    const generation = owner.connectionGeneration();
    const scope = owner.scope();
    const target = owner.target();
    const admit = (): boolean => this.active && this.model === owner &&
      owner.owns(generation, scope) && owner.target() === target;
    this.busy = true;
    this.errorMessage = '';
    try {
      const result = await switchBackFromFallbackAction(owner, row.machine, row.session || row.id, admit);
      if (admit() && result.errorMessage) {
        this.errorMessage = result.errorMessage;
      }
    } finally {
      if (this.model === owner && owner.target() === target) {
        this.busy = false;
      }
    }
  }

  build() {
    if (this.activeFallback() !== null) {
      Column() {
        ModelFallbackCard({
          fallback: this.activeFallback()!,
          busy: this.busy,
          working: this.isWorking(),
          errorMessage: this.errorMessage,
          canSwitchBack: this.model.connected && !this.model.demo,
          onSwitchBack: (): void => { void this.handleSwitchBack(); },
          onDismiss: (): void => {
            const current = this.activeFallback();
            if (current) this.dismissedRevision = current.revisionKey;
            this.errorMessage = '';
          }
        })
      }
      .width('100%')
      .padding({ left: Tokens.page, right: Tokens.page })
      .id('chat.fallback.slot')
    }
  }
}
