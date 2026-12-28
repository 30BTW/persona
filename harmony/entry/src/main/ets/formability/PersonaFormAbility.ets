import { Want } from '@kit.AbilityKit';
import { FormExtensionAbility, formBindingData, formInfo, formProvider } from '@kit.FormKit';
import {
  WIDGET_STORE_CARDS_KEY,
  WIDGET_STORE_FORM_DIMS_KEY,
  WIDGET_STORE_FORM_IDS_KEY,
  WIDGET_STORE_FORM_NAMES_KEY,
  WIDGET_STORE_NAME,
  WIDGET_STORE_PENDING_TOGGLES_KEY,
  WIDGET_STORE_SNAPSHOT_KEY,
  applyOptimisticTodoToggle,
  isPermanentFormUpdateError,
  normalizeWidgetFormName,
  WIDGET_FORM_LIMIT,
  validFormId,
  parseFormIds,
  parseFormDims,
  parseFormNames,
  parsePendingTodoToggles,
  parseWidgetCardsSnapshot,
  parseWidgetFormEvent,
  serializePendingTodoToggles,
  serializeWidgetCardsSnapshot,
  toCardFormBindingObject,
  toOverviewWidgetBindingObject
} from '../core/WidgetCards';
import type { WidgetCardsSnapshot, WidgetFormName, WidgetTodoIntent } from '../core/WidgetCards';
import { widgetDeliveryQueue } from '../core/WidgetDeliveryQueue';
import {
  buildWidgetSnapshot,
  parseWidgetSnapshot,
  serializeWidgetSnapshot
} from '../core/WidgetSnapshot';
import type { WidgetSnapshot } from '../core/WidgetSnapshot';
import { widgetSharedStore } from '../platform/WidgetSharedStore';
import type { WidgetStoreMutation } from '../platform/WidgetSharedStore';

export const WIDGET_PREFS_NAME: string = WIDGET_STORE_NAME;
export const WIDGET_SNAPSHOT_KEY: string = WIDGET_STORE_SNAPSHOT_KEY;
export const WIDGET_FORM_IDS_KEY: string = WIDGET_STORE_FORM_IDS_KEY;
export const WIDGET_FORM_DIMS_KEY: string = WIDGET_STORE_FORM_DIMS_KEY;
export const WIDGET_FORM_NAMES_KEY: string = WIDGET_STORE_FORM_NAMES_KEY;
export const WIDGET_CARDS_SNAPSHOT_KEY: string = WIDGET_STORE_CARDS_KEY;
export const WIDGET_PENDING_TODO_TOGGLES_KEY: string = WIDGET_STORE_PENDING_TOGGLES_KEY;

function dimensionLabel(rawDimension: Object | undefined): string {
  const num = typeof rawDimension === 'number' ? rawDimension : Number(rawDimension);
  if (num === formInfo.FormDimension.Dimension_2_2) return '2*2';
  if (num === formInfo.FormDimension.Dimension_4_4) return '4*4';
  return '2*4';
}

interface ToggleCommitOutput {
  changed: boolean;
  legacy: WidgetSnapshot;
  cards: WidgetCardsSnapshot;
  targets: string[];
  dims: Record<string, string>;
  names: Record<string, WidgetFormName>;
}

export default class PersonaFormAbility extends FormExtensionAbility {
  private formEpochs: Map<string, number> = new Map();
  private addedForms: Set<string> = new Set();
  private removedForms: Set<string> = new Set();
  private latestDims: Map<string, string> = new Map();
  private latestNames: Map<string, WidgetFormName> = new Map();

  private bumpFormEpoch(formId: string, removed: boolean): number {
    const next = (this.formEpochs.get(formId) ?? 0) + 1;
    this.formEpochs.set(formId, next);
    if (removed) {
      this.addedForms.delete(formId);
      this.removedForms.add(formId);
      this.latestDims.delete(formId);
      this.latestNames.delete(formId);
    } else {
      this.removedForms.delete(formId);
    }
    return next;
  }

  private isFormEpochCurrent(formId: string, expectedEpoch?: number): boolean {
    if (this.removedForms.has(formId)) return false;
    if (expectedEpoch !== undefined && (this.formEpochs.get(formId) ?? 0) !== expectedEpoch) return false;
    return true;
  }

  private buildBindingForForm(
    formName: WidgetFormName,
    dim: string,
    legacySnapshot: WidgetSnapshot,
    cardsSnapshot: WidgetCardsSnapshot
  ): formBindingData.FormBindingData {
    if (formName === 'PersonaWidgetCard') {
      return formBindingData.createFormBindingData(toOverviewWidgetBindingObject(legacySnapshot, cardsSnapshot, dim));
    }
    return formBindingData.createFormBindingData(toCardFormBindingObject(formName, cardsSnapshot, dim));
  }

  private async recordForm(
    formId: string,
    dimension?: string,
    formName?: WidgetFormName,
    expectedEpoch?: number
  ): Promise<boolean> {
    if (!validFormId(formId) || !this.isFormEpochCurrent(formId, expectedEpoch)) return false;
    try {
      return await widgetSharedStore.update<boolean>(
        this.context,
        [WIDGET_FORM_IDS_KEY, WIDGET_FORM_DIMS_KEY, WIDGET_FORM_NAMES_KEY],
        (current: Record<string, string>): WidgetStoreMutation<boolean> => {
          if (!this.isFormEpochCurrent(formId, expectedEpoch)) {
            return { writes: {}, result: false };
          }
          const ids = parseFormIds(current[WIDGET_FORM_IDS_KEY] || '');
          const dims = parseFormDims(current[WIDGET_FORM_DIMS_KEY] || '');
          const names = parseFormNames(current[WIDGET_FORM_NAMES_KEY] || '');
          const writes: Record<string, string> = {};
          if (!ids.includes(formId)) {
            if (ids.length >= WIDGET_FORM_LIMIT) return { writes: writes, result: false };
            ids.push(formId);
            writes[WIDGET_FORM_IDS_KEY] = JSON.stringify(ids);
          }
          if (dimension) {
            dims[formId] = dimension;
            writes[WIDGET_FORM_DIMS_KEY] = JSON.stringify(dims);
          }
          if (formName) {
            names[formId] = formName;
            writes[WIDGET_FORM_NAMES_KEY] = JSON.stringify(names);
          }
          return { writes: writes, result: true };
        },
        WIDGET_PREFS_NAME
      );
    } catch (_) {
      return false;
    }
  }

  private async forgetForm(formId: string, expectedEpoch?: number): Promise<void> {
    if (!validFormId(formId)) return;
    try {
      await widgetSharedStore.update<void>(
        this.context,
        [WIDGET_FORM_IDS_KEY, WIDGET_FORM_DIMS_KEY, WIDGET_FORM_NAMES_KEY],
        (current: Record<string, string>): WidgetStoreMutation<void> => {
          if (expectedEpoch !== undefined && (this.formEpochs.get(formId) ?? 0) !== expectedEpoch) {
            return { writes: {}, result: undefined };
          }
          const ids = parseFormIds(current[WIDGET_FORM_IDS_KEY] || '').filter((id: string) => id !== formId);
          const dims = parseFormDims(current[WIDGET_FORM_DIMS_KEY] || '');
          const names = parseFormNames(current[WIDGET_FORM_NAMES_KEY] || '');
          const nextDims: Record<string, string> = {};
          for (const key of Object.keys(dims)) {
            if (key !== formId) nextDims[key] = dims[key];
          }
          const nextNames: Record<string, WidgetFormName> = {};
          for (const key of Object.keys(names)) {
            if (key !== formId) nextNames[key] = names[key];
          }
          const writes: Record<string, string> = {};
          writes[WIDGET_FORM_IDS_KEY] = JSON.stringify(ids);
          writes[WIDGET_FORM_DIMS_KEY] = JSON.stringify(nextDims);
          writes[WIDGET_FORM_NAMES_KEY] = JSON.stringify(nextNames);
          return { writes: writes, result: undefined };
        },
        WIDGET_PREFS_NAME
      );
    } catch (_) {}
  }

  private async deliverSingleForm(
    formId: string,
    formName: WidgetFormName,
    dim: string,
    legacy: WidgetSnapshot,
    cards: WidgetCardsSnapshot,
    minSeq: number,
    expectedEpoch?: number
  ): Promise<boolean> {
    if (widgetDeliveryQueue.clearedSince(minSeq) || !this.isFormEpochCurrent(formId, expectedEpoch)) return false;
    const binding = this.buildBindingForForm(formName, dim, legacy, cards);
    try {
      await formProvider.updateForm(formId, binding);
      return true;
    } catch (err) {
      if (isPermanentFormUpdateError(err as Object) && this.isFormEpochCurrent(formId, expectedEpoch)) {
        if (this.addedForms.has(formId)) {
          const removeEpoch = this.bumpFormEpoch(formId, true);
          await this.forgetForm(formId, removeEpoch);
        } else {
          const pruneEpoch = this.bumpFormEpoch(formId, false);
          this.latestDims.delete(formId);
          this.latestNames.delete(formId);
          await this.forgetForm(formId, pruneEpoch);
        }
      }
      return false;
    }
  }

  private async pushFormUpdate(
    formId: string,
    dimension?: string,
    formNameOverride?: WidgetFormName,
    expectedEpoch?: number
  ): Promise<void> {
    if (!validFormId(formId) || !this.isFormEpochCurrent(formId, expectedEpoch)) return;
    const minSeq = widgetDeliveryQueue.currentSeq();
    await widgetDeliveryQueue.enqueue(async (): Promise<boolean> => {
      if (widgetDeliveryQueue.clearedSince(minSeq) || !this.isFormEpochCurrent(formId, expectedEpoch)) return false;
      try {
        const data = await widgetSharedStore.getMany(
          this.context,
          [WIDGET_SNAPSHOT_KEY, WIDGET_CARDS_SNAPSHOT_KEY, WIDGET_FORM_DIMS_KEY, WIDGET_FORM_NAMES_KEY],
          WIDGET_PREFS_NAME
        );
        if (widgetDeliveryQueue.clearedSince(minSeq) || !this.isFormEpochCurrent(formId, expectedEpoch)) return false;
        const legacy = parseWidgetSnapshot(data[WIDGET_SNAPSHOT_KEY] || '');
        const cards = parseWidgetCardsSnapshot(data[WIDGET_CARDS_SNAPSHOT_KEY] || '');
        const dims = parseFormDims(data[WIDGET_FORM_DIMS_KEY] || '');
        const names = parseFormNames(data[WIDGET_FORM_NAMES_KEY] || '');
        const dim = dimension || this.latestDims.get(formId) || dims[formId] || '2*4';
        const formName = formNameOverride || this.latestNames.get(formId) || names[formId] || 'PersonaWidgetCard';
        return this.deliverSingleForm(formId, formName, dim, legacy, cards, minSeq, expectedEpoch);
      } catch (_) {
        return false;
      }
    });
  }

  private async handleInteractiveTodoToggle(
    formId: string,
    intent: WidgetTodoIntent,
    expectedEpoch: number
  ): Promise<void> {
    if (!validFormId(formId) || !this.isFormEpochCurrent(formId, expectedEpoch)) return;
    const minSeq = widgetDeliveryQueue.currentSeq();
    await widgetDeliveryQueue.enqueue(async (): Promise<boolean> => {
      if (widgetDeliveryQueue.clearedSince(minSeq) || !this.isFormEpochCurrent(formId, expectedEpoch)) return false;
      try {
        const committed = await widgetSharedStore.update<ToggleCommitOutput>(
          this.context,
          [
            WIDGET_SNAPSHOT_KEY,
            WIDGET_CARDS_SNAPSHOT_KEY,
            WIDGET_PENDING_TODO_TOGGLES_KEY,
            WIDGET_FORM_IDS_KEY,
            WIDGET_FORM_DIMS_KEY,
            WIDGET_FORM_NAMES_KEY
          ],
          (current: Record<string, string>): WidgetStoreMutation<ToggleCommitOutput> => {
            const cards = parseWidgetCardsSnapshot(current[WIDGET_CARDS_SNAPSHOT_KEY] || '');
            const queue = parsePendingTodoToggles(current[WIDGET_PENDING_TODO_TOGGLES_KEY] || '');
            const legacy = parseWidgetSnapshot(current[WIDGET_SNAPSHOT_KEY] || '');
            const formIds = parseFormIds(current[WIDGET_FORM_IDS_KEY] || '');
            const dims = parseFormDims(current[WIDGET_FORM_DIMS_KEY] || '');
            const names = parseFormNames(current[WIDGET_FORM_NAMES_KEY] || '');

            const applied = applyOptimisticTodoToggle(cards, queue, intent, Date.now());
            if (widgetDeliveryQueue.clearedSince(minSeq) || !this.isFormEpochCurrent(formId, expectedEpoch) ||
              !applied.changed || !formIds.includes(formId) || names[formId] !== 'TodosInteractiveWidget') {
              return {
                writes: {},
                result: {
                  changed: false,
                  legacy: legacy,
                  cards: cards,
                  targets: [formId],
                  dims: dims,
                  names: names
                }
              };
            }

            const nextLegacy = buildWidgetSnapshot({
              needsYouCount: legacy.needsYouCount,
              workingCount: legacy.workingCount,
              unreadCount: legacy.unreadCount,
              topTitle: legacy.topTitle,
              todayTokens: legacy.todayTokens,
              openTodos: applied.snapshot.openTodos,
              updatedAt: applied.snapshot.updatedAt,
              demoMode: legacy.demoMode
            });

            const writes: Record<string, string> = {};
            writes[WIDGET_CARDS_SNAPSHOT_KEY] = serializeWidgetCardsSnapshot(applied.snapshot);
            writes[WIDGET_PENDING_TODO_TOGGLES_KEY] = serializePendingTodoToggles(applied.pendingToggles);
            writes[WIDGET_SNAPSHOT_KEY] = serializeWidgetSnapshot(nextLegacy);

            const targets = formIds.includes(formId) || this.removedForms.has(formId) ? formIds : formIds.concat([formId]);
            return {
              writes: writes,
              result: {
                changed: true,
                legacy: nextLegacy,
                cards: applied.snapshot,
                targets: targets,
                dims: dims,
                names: names
              }
            };
          },
          WIDGET_PREFS_NAME
        );

        if (widgetDeliveryQueue.clearedSince(minSeq)) return false;
        if (!committed.changed) {
          if ((!committed.cards.profileId && !committed.cards.demoMode) || !this.isFormEpochCurrent(formId, expectedEpoch)) {
            return false;
          }
          const dim = this.latestDims.get(formId) || committed.dims[formId] || '2*4';
          const formName = this.latestNames.get(formId) || committed.names[formId] || 'PersonaWidgetCard';
          return this.deliverSingleForm(formId, formName, dim, committed.legacy, committed.cards, minSeq, expectedEpoch);
        }

        widgetDeliveryQueue.markExternalMutation();
        for (let i = 0; i < committed.targets.length; i++) {
          const targetId = committed.targets[i];
          if (widgetDeliveryQueue.clearedSince(minSeq) || this.removedForms.has(targetId)) continue;
          const targetEpoch = targetId === formId ? expectedEpoch : (this.formEpochs.get(targetId) ?? 0);
          if (!this.isFormEpochCurrent(targetId, targetEpoch)) continue;
          const dim = this.latestDims.get(targetId) || committed.dims[targetId] || '2*4';
          const formName = this.latestNames.get(targetId) || committed.names[targetId] ||
            (targetId === formId ? 'TodosInteractiveWidget' : 'PersonaWidgetCard');
          await this.deliverSingleForm(targetId, formName, dim, committed.legacy, committed.cards, minSeq, targetEpoch);
        }
        return true;
      } catch (_) {
        return false;
      }
    });
  }

  onAddForm(want: Want): formBindingData.FormBindingData {
    const params = want.parameters || {};
    const rawId = params[formInfo.FormParam.IDENTITY_KEY];
    const formId = typeof rawId === 'string' ? rawId : rawId !== undefined ? String(rawId) : '';
    const dim = dimensionLabel(params[formInfo.FormParam.DIMENSION_KEY]);
    const formName = normalizeWidgetFormName(params[formInfo.FormParam.NAME_KEY]);

    // Synchronous initial return uses cache-invalidated mirror; immediately followed by atomic SQLite WAL registration + authoritative refresh.
    const initialLegacy = parseWidgetSnapshot(
      widgetSharedStore.readSyncMirror(this.context, WIDGET_SNAPSHOT_KEY, WIDGET_PREFS_NAME)
    );
    const initialCards = parseWidgetCardsSnapshot(
      widgetSharedStore.readSyncMirror(this.context, WIDGET_CARDS_SNAPSHOT_KEY, WIDGET_PREFS_NAME)
    );

    if (validFormId(formId)) {
      const epoch = this.bumpFormEpoch(formId, false);
      this.addedForms.add(formId);
      this.latestDims.set(formId, dim);
      this.latestNames.set(formId, formName);
      this.recordForm(formId, dim, formName, epoch)
        .then((ok: boolean) => {
          if (ok) return this.pushFormUpdate(formId, dim, formName, epoch);
          return undefined;
        })
        .catch(() => {});
    }
    return this.buildBindingForForm(formName, dim, initialLegacy, initialCards);
  }

  onCastToNormalForm(formId: string): void {
    if (!validFormId(formId) || this.removedForms.has(formId)) return;
    const epoch = this.bumpFormEpoch(formId, false);
    void this.recordForm(formId, this.latestDims.get(formId), this.latestNames.get(formId), epoch);
  }

  onUpdateForm(formId: string, _wantParams?: Record<string, Object>): void {
    if (!validFormId(formId) || this.removedForms.has(formId)) return;
    const epoch = this.formEpochs.get(formId) ?? 0;
    void this.pushFormUpdate(formId, undefined, undefined, epoch);
  }

  onFormEvent(formId: string, message: string): void {
    if (!validFormId(formId) || this.removedForms.has(formId)) return;
    const epoch = this.formEpochs.get(formId) ?? 0;
    const parsed = parseWidgetFormEvent(message);
    if (parsed.op === 'toggle_todo' && parsed.intent) {
      void this.handleInteractiveTodoToggle(formId, parsed.intent, epoch);
      return;
    }
    void this.pushFormUpdate(formId, undefined, undefined, epoch);
  }

  onSizeChanged(formId: string, newDimension: formInfo.FormDimension, _newRect: formInfo.Rect): void {
    if (!validFormId(formId) || this.removedForms.has(formId)) return;
    const dim = dimensionLabel(newDimension);
    const epoch = this.bumpFormEpoch(formId, false);
    this.latestDims.set(formId, dim);
    const knownName = this.latestNames.get(formId);
    this.recordForm(formId, dim, knownName, epoch)
      .then((ok: boolean) => {
        if (ok) return this.pushFormUpdate(formId, dim, knownName, epoch);
        return undefined;
      })
      .catch(() => {});
  }

  onRemoveForm(formId: string): void {
    if (!validFormId(formId)) return;
    const epoch = this.bumpFormEpoch(formId, true);
    void this.forgetForm(formId, epoch);
  }
}
