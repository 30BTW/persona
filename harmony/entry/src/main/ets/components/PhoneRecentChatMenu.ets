import { SymbolGlyphModifier } from '@kit.ArkUI';
import { afterConversationMove, CONVERSATION_ORDER_UNSUPPORTED, moveConversationIndices, sameConversationOrder } from '../core/ConversationOrder';
import { Symbols } from '../design/Symbols';
import { tr, trError } from '../design/Strings';
import { ClientModel } from '../models/ClientModel';
import { BoundRow } from '../models/RowBinding';
import { toastCenter } from '../models/ToastCenter';
import { ResourceRow, Wire } from '../models/Wire';
import { GroupOwner } from '../models/AllChatActions';
import { Haptics } from '../platform/Haptics';

export function recentSessionIds(bindings: BoundRow<ResourceRow>[]): string[] {
  return bindings.map((binding: BoundRow<ResourceRow>): string => binding.value.session || binding.value.id);
}

/** Order gestures need the same captured Hub identity, even when group editing is unavailable. */
export function captureConversationOrderOwner(model: ClientModel): GroupOwner | undefined {
  try {
    return new GroupOwner(model);
  } catch (_) {
    return undefined;
  }
}

function ownsOrder(model: ClientModel, owner: GroupOwner | undefined): boolean {
  return !!owner && owner.client === model && owner.active();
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

export interface RecentOrderSnapshot {
  readonly ids: string[];
  readonly arranged: string[];
  readonly saved: string[];
}

export async function moveRecentConversation(
  model: ClientModel,
  order: RecentOrderSnapshot,
  from: number,
  to: number,
  owner: GroupOwner,
  current: () => boolean
): Promise<boolean> {
  if (!ownsOrder(model, owner) || !current() || !sameConversationOrder(model.conversationOrder, order.saved)) return false;
  const move = moveConversationIndices(order.ids, from, to);
  const background = Wire.text(Wire.parse(model.sidebarConfig), 'background_supervisor');
  if (!move || move.from === background || move.to === background) return false;
  Haptics.selection();
  const ok = await model.saveConversationOrder(afterConversationMove(order.arranged, order.saved, move.from, move.to));
  if (!ok && ownsOrder(model, owner) && current()) reportRecentOrderFailure(model);
  return ok;
}

export async function stepRecentConversation(
  model: ClientModel,
  bindings: BoundRow<ResourceRow>[],
  row: ResourceRow,
  step: -1 | 1,
  owner: GroupOwner | undefined,
  current: () => boolean
): Promise<void> {
  if (!ownsOrder(model, owner) || !current() || isBackgroundSupervisorChat(model, row)) return;
  const id = row.session || row.id;
  Haptics.selection();
  const ok = await model.stepConversation(id, step, recentSessionIds(bindings));
  if (!ok && ownsOrder(model, owner) && current()) reportRecentOrderFailure(model);
}

export async function resetRecentConversationOrder(
  model: ClientModel,
  owner: GroupOwner | undefined,
  current: () => boolean
): Promise<void> {
  if (!ownsOrder(model, owner) || !current()) return;
  Haptics.tap();
  const before = await model.resetConversationOrder();
  if (!ownsOrder(model, owner) || !current()) return;
  if (!before) {
    reportRecentOrderFailure(model);
    return;
  }
  // Undo is valid only for the empty order produced by this Reset, under the same owner and view.
  toastCenter.success(tr('conversation_order_reset_done'), tr('undo'), () => {
    if (!ownsOrder(model, owner) || !current()) return;
    if (!sameConversationOrder(model.conversationOrder, [])) {
      toastCenter.info(tr('conversation_order_undo_stale'));
      return;
    }
    model.saveConversationOrder(before).then((restored: boolean) => {
      if (!restored && ownsOrder(model, owner) && current()) reportRecentOrderFailure(model);
    }).catch(() => {
      if (ownsOrder(model, owner) && current()) reportRecentOrderFailure(model);
    });
  });
}

@ComponentV2
export struct PhoneRecentChatMenu {
  @Param @Require @Once model: ClientModel;
  @Param @Require @Once row: ResourceRow;
  @Param @Require bindings: BoundRow<ResourceRow>[];
  @Param @Once orderOwner: GroupOwner | undefined = undefined;
  @Param @Require @Once current: () => boolean;

  private orderIndex(): number { return recentSessionIds(this.bindings).indexOf(this.row.session || this.row.id); }

  private reset(): void {
    // This predicate belongs to the sidebar. Dismissing this native menu is not a change of target.
    void resetRecentConversationOrder(this.model, this.orderOwner, this.current);
  }

  build() {
    Menu() {
      if (!isBackgroundSupervisorChat(this.model, this.row)) {
        MenuItem({ content: tr('conversation_order_move_up'), symbolStartIcon: new SymbolGlyphModifier(Symbols.up) })
          .enabled(!!this.orderOwner?.active() && this.orderIndex() > 0)
          .onClick(() => { void stepRecentConversation(this.model, this.bindings, this.row, -1, this.orderOwner, this.current); })
          .id('recent.action.move_up')
        MenuItem({ content: tr('conversation_order_move_down'), symbolStartIcon: new SymbolGlyphModifier(Symbols.down) })
          .enabled(!!this.orderOwner?.active() && this.orderIndex() >= 0 && this.orderIndex() < this.bindings.length - 1)
          .onClick(() => { void stepRecentConversation(this.model, this.bindings, this.row, 1, this.orderOwner, this.current); })
          .id('recent.action.move_down')
      }
      if (this.model.conversationOrder.length > 0) {
        MenuItem({ content: tr('conversation_order_reset'), symbolStartIcon: new SymbolGlyphModifier($r('sys.symbol.clock')) })
          .enabled(!!this.orderOwner?.active())
          .onClick(() => this.reset())
          .id('recent.action.reset_order')
      }
    }
  }
}
