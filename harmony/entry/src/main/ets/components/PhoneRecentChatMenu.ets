import { SymbolGlyphModifier } from '@kit.ArkUI';
import { CONVERSATION_ORDER_UNSUPPORTED } from '../core/ConversationOrder';
import { Symbols } from '../design/Symbols';
import { tr, trError } from '../design/Strings';
import { ClientModel } from '../models/ClientModel';
import { BoundRow } from '../models/RowBinding';
import { toastCenter } from '../models/ToastCenter';
import { ResourceRow, Wire } from '../models/Wire';
import { Haptics } from '../platform/Haptics';

export function recentSessionIds(bindings: BoundRow<ResourceRow>[]): string[] {
  return bindings.map((binding: BoundRow<ResourceRow>): string => binding.value.session || binding.value.id);
}

export function isBackgroundSupervisorChat(model: ClientModel, row: ResourceRow): boolean {
  const bg = Wire.text(Wire.parse(model.sidebarConfig), 'background_supervisor');
  return !!bg && (row.session || row.id) === bg;
}

export function canReorderRecentChat(model: ClientModel, row: ResourceRow, rowCount: number): boolean {
  return !isBackgroundSupervisorChat(model, row) && (rowCount > 1 || model.conversationOrder.length > 0);
}

export function reportRecentOrderFailure(model: ClientModel): void {
  Haptics.error();
  const msg = model.error === CONVERSATION_ORDER_UNSUPPORTED
    ? tr('conversation_order_unsupported')
    : tr('conversation_order_save_failed').replace('{error}', trError(model.error || 'failed'));
  toastCenter.error(msg);
}

export async function moveRecentConversation(
  model: ClientModel,
  bindings: BoundRow<ResourceRow>[],
  from: number,
  to: number
): Promise<boolean> {
  const fromRow = bindings[from]?.value;
  const toRow = bindings[to]?.value;
  if (!fromRow || !toRow || isBackgroundSupervisorChat(model, fromRow) || isBackgroundSupervisorChat(model, toRow)) {
    return false;
  }
  Haptics.selection();
  const ok = await model.moveConversation(recentSessionIds(bindings), from, to);
  if (!ok) reportRecentOrderFailure(model);
  return ok;
}

export async function stepRecentConversation(
  model: ClientModel,
  bindings: BoundRow<ResourceRow>[],
  row: ResourceRow,
  step: -1 | 1
): Promise<void> {
  if (isBackgroundSupervisorChat(model, row)) return;
  const id = row.session || row.id;
  Haptics.selection();
  const ok = await model.stepConversation(id, step, recentSessionIds(bindings));
  if (!ok) reportRecentOrderFailure(model);
}

export async function resetRecentConversationOrder(model: ClientModel): Promise<void> {
  Haptics.tap();
  const before = await model.resetConversationOrder();
  if (!before) {
    reportRecentOrderFailure(model);
    return;
  }
  toastCenter.success(tr('conversation_order_reset_done'), tr('undo'), () => {
    if (model.conversationOrder.length > 0) {
      toastCenter.info(tr('conversation_order_undo_stale'));
      return;
    }
    model.saveConversationOrder(before).then((restored: boolean) => {
      if (!restored) reportRecentOrderFailure(model);
    }).catch(() => {
      reportRecentOrderFailure(model);
    });
  });
}

@ComponentV2
export struct PhoneRecentChatMenu {
  @Param @Require model: ClientModel;
  @Param @Require row: ResourceRow;
  @Param @Require bindings: BoundRow<ResourceRow>[];

  private sessionIndex(): number {
    return recentSessionIds(this.bindings).indexOf(this.row.session || this.row.id);
  }

  build() {
    Menu() {
      if (!isBackgroundSupervisorChat(this.model, this.row)) {
        MenuItem({ content: tr('conversation_order_move_up'), symbolStartIcon: new SymbolGlyphModifier(Symbols.up) })
          .enabled(this.sessionIndex() > 0)
          .onClick(() => { stepRecentConversation(this.model, this.bindings, this.row, -1).catch(() => {}); })
          .id('recent.action.move_up')
        MenuItem({ content: tr('conversation_order_move_down'), symbolStartIcon: new SymbolGlyphModifier(Symbols.down) })
          .enabled(this.sessionIndex() >= 0 && this.sessionIndex() < this.bindings.length - 1)
          .onClick(() => { stepRecentConversation(this.model, this.bindings, this.row, 1).catch(() => {}); })
          .id('recent.action.move_down')
      }
      if (this.model.conversationOrder.length > 0) {
        MenuItem({ content: tr('conversation_order_reset'), symbolStartIcon: new SymbolGlyphModifier($r('sys.symbol.clock')) })
          .onClick(() => { resetRecentConversationOrder(this.model).catch(() => {}); })
          .id('recent.action.reset_order')
      }
    }
  }
}
