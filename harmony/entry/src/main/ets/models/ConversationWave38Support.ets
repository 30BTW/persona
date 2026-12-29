import { unifiedDataChannel, uniformTypeDescriptor } from '@kit.ArkData';
import type { RawDropRecord } from '../core/DragDropPayload';
import { Wire } from './Wire';
import type { ClientModel } from './ClientModel';
import type { ChatAttachments } from './ChatAttachments';
import {
  aggregateExchangeReplyUsages,
  collectReplyModelCatalogIds,
  parseCatalogPricesResponse
} from '../core/ChatDiagnostics';
import type {
  ExchangeReplyUsageLookup,
  ModelListPrice,
  ReplyTokenUsage
} from '../core/ChatDiagnostics';
import type { TranscriptItem } from '../core/Domain';
import type { ChatMessage } from './Wire';
import type { InlinePasteOffer } from '../core/ComposerPastePrompt';
import { mergeDroppedTextIntoDraft } from '../core/DragDropPayload';
import type { NativeClipboardOfferWatcher } from '../platform/NativeClipboardOffer';
import { restoreModelErrorKey, restoreModelPath } from '../core/ModelFallback';
import { Haptics } from '../platform/Haptics';
import { toastCenter } from './ToastCenter';
import { tr } from '../design/Strings';
import { Tokens } from '../design/Tokens';

export function extractUnifiedDropRecords(data: unifiedDataChannel.UnifiedData | undefined): RawDropRecord[] {
  if (!data) return [];
  const extracted: RawDropRecord[] = [];
  const records = data.getRecords();
  for (const record of records) {
    if (!record) continue;
    const typeId = record.getType();
    if (typeId === uniformTypeDescriptor.UniformDataType.PLAIN_TEXT || typeId === uniformTypeDescriptor.UniformDataType.TEXT) {
      const plain = record as unifiedDataChannel.PlainText;
      const textVal = typeof plain.textContent === 'string' && plain.textContent ? plain.textContent :
        typeof record.getValue() === 'string' ? (record.getValue() as string) : '';
      if (textVal) extracted.push({ kind: 'text', text: textVal });
      continue;
    }
    if (typeId === uniformTypeDescriptor.UniformDataType.IMAGE || typeId === uniformTypeDescriptor.UniformDataType.FILE_URI) {
      const fileRec = record as unifiedDataChannel.File;
      const imgRec = record as unifiedDataChannel.Image;
      const uriVal = (typeof imgRec.imageUri === 'string' && imgRec.imageUri) ? imgRec.imageUri :
        (typeof fileRec.uri === 'string' && fileRec.uri) ? fileRec.uri :
        typeof record.getValue() === 'string' ? (record.getValue() as string) : '';
      if (uriVal) extracted.push({ kind: typeId === uniformTypeDescriptor.UniformDataType.IMAGE ? 'image' : 'file', uri: uriVal });
      continue;
    }
    try {
      const textEntry = record.getEntry(uniformTypeDescriptor.UniformDataType.PLAIN_TEXT);
      if (typeof textEntry === 'string' && textEntry) extracted.push({ kind: 'text', text: textEntry });
    } catch (_) {}
    try {
      const uriEntry = record.getEntry(uniformTypeDescriptor.UniformDataType.FILE_URI);
      if (typeof uriEntry === 'string' && uriEntry) extracted.push({ kind: 'file', uri: uriEntry });
    } catch (_) {}
  }
  return extracted;
}

export function computeMessageExchangeUsages(rawItems: readonly TranscriptItem[]): ExchangeReplyUsageLookup {
  return aggregateExchangeReplyUsages(rawItems);
}

export function resolveEffectiveReplyUsage(
  message: ChatMessage,
  lookup: ExchangeReplyUsageLookup | null
): ReplyTokenUsage | null {
  if (!message || message.role !== 'assistant') return null;
  const itemKey = message.itemId || message.id;
  if (lookup && itemKey && lookup.rawItemIds.has(itemKey)) {
    return lookup.byAnswerId.get(itemKey) ?? null;
  }
  return message.replyUsage;
}

export function collectMissingReplyCatalogIds(
  messages: readonly ChatMessage[],
  cachedPrices: Map<string, ModelListPrice | null>,
  inFlightIds: Set<string>,
  lookup: ExchangeReplyUsageLookup | null = null
): string[] {
  const missing: string[] = [];
  for (let i = 0; i < messages.length; i++) {
    const msg = messages[i];
    const usage = resolveEffectiveReplyUsage(msg, lookup);
    if (!usage) continue;
    const ids = collectReplyModelCatalogIds(usage, msg.replyModel);
    for (let j = 0; j < ids.length; j++) {
      const id = ids[j];
      if (!cachedPrices.has(id) && !inFlightIds.has(id) && !missing.includes(id)) {
        missing.push(id);
      }
    }
  }
  return missing;
}

interface ReleasablePixelMap {
  release(): Promise<void> | void;
}

const activeCatalogFetchOwners: Map<Set<string>, Map<string, number>> = new Map();
let nextCatalogFetchToken: number = 0;

async function releasePixelMapSafely(pixelMap: Object | undefined): Promise<void> {
  if (!pixelMap) return;
  const target = pixelMap as ReleasablePixelMap;
  if (typeof target.release !== 'function') return;
  try {
    await Promise.resolve(target.release());
  } catch (_) {}
}

export async function fetchCatalogPricesForIds(
  owner: ClientModel,
  ids: string[],
  cachedPrices: Map<string, ModelListPrice | null>,
  inFlightIds: Set<string>,
  admit: () => boolean,
  onUpdated: () => void
): Promise<void> {
  if (!admit()) return;
  const seen = new Set<string>();
  const toFetch: string[] = [];
  for (let i = 0; i < ids.length; i++) {
    const id = ids[i];
    if (!id || seen.has(id) || cachedPrices.has(id) || inFlightIds.has(id)) continue;
    seen.add(id);
    toFetch.push(id);
  }
  if (toFetch.length === 0) return;
  let owners = activeCatalogFetchOwners.get(inFlightIds);
  if (!owners) {
    owners = new Map<string, number>();
    activeCatalogFetchOwners.set(inFlightIds, owners);
  }
  const token = ++nextCatalogFetchToken;
  for (let i = 0; i < toFetch.length; i++) {
    inFlightIds.add(toFetch[i]);
    owners.set(toFetch[i], token);
  }
  try {
    const resp = await owner.repo().call(
      '/api/v1/launchers/catalog',
      'POST',
      Wire.payload(['ids'], [toFetch]),
      '',
      admit,
      false,
      undefined,
      true
    );
    if (!admit()) return;
    const parsed = parseCatalogPricesResponse(resp);
    for (let i = 0; i < toFetch.length; i++) {
      const id = toFetch[i];
      cachedPrices.set(id, parsed.get(id) ?? null);
    }
    onUpdated();
  } catch (_) {
  } finally {
    const currentOwners = activeCatalogFetchOwners.get(inFlightIds);
    for (let i = 0; i < toFetch.length; i++) {
      const id = toFetch[i];
      if (currentOwners && currentOwners.get(id) === token) {
        currentOwners.delete(id);
        inFlightIds.delete(id);
      }
    }
    if (currentOwners && currentOwners.size === 0) {
      activeCatalogFetchOwners.delete(inFlightIds);
    }
  }
}

export async function executeInlinePasteAction(
  owner: ClientModel,
  attachments: ChatAttachments,
  clipboardOffer: NativeClipboardOfferWatcher,
  offer: InlinePasteOffer,
  stillMountedTarget: () => boolean
): Promise<void> {
  const current = offer.kind === 'image' ? attachments.capturePasteOwner(owner, stillMountedTarget) : stillMountedTarget;
  if (!current()) return;
  Haptics.tap();
  const payload = await clipboardOffer.readInlinePasteOnTap();
  if (!payload) return;
  if (!current()) {
    await releasePixelMapSafely(payload.pixelMap);
    return;
  }
  if (offer.kind === 'image') {
    if (payload.pixelMap) {
      const attached = await attachments.attachPastedPixelMap(payload.pixelMap, current);
      if (attached && current()) toastCenter.success(tr('composer_paste_pasted_image'));
      return;
    }
    if (payload.uri) {
      const added = await attachments.addDroppedUris([payload.uri], current);
      if (added > 0 && current()) toastCenter.success(tr('composer_paste_pasted_image'));
      return;
    }
  } else if (payload.pixelMap) {
    await releasePixelMapSafely(payload.pixelMap);
  }
  if (payload.text) {
    owner.updateDraft(mergeDroppedTextIntoDraft(owner.draft, payload.text, Tokens.maxMessage));
  } else if (payload.uri) {
    owner.updateDraft(mergeDroppedTextIntoDraft(owner.draft, payload.uri, Tokens.maxMessage));
  }
}

export interface FallbackRestoreResult {
  succeeded: boolean;
  errorMessage: string;
}

interface ErrorWithCode {
  code?: string;
  message?: string;
}

export async function switchBackFromFallbackAction(
  owner: ClientModel,
  machine: string,
  sessionId: string,
  admit: () => boolean
): Promise<FallbackRestoreResult> {
  if (!admit()) return { succeeded: false, errorMessage: '' };
  const path = restoreModelPath(machine, sessionId);
  if (owner.operationBlocked(path)) {
    return { succeeded: false, errorMessage: tr('pending_action') };
  }
  try {
    await owner.repo().call(path, 'POST', {}, '', admit, false, undefined, true);
    if (admit()) {
      Haptics.success();
      try { await owner.refresh(); } catch (_) {}
      return { succeeded: true, errorMessage: '' };
    }
  } catch (error) {
    if (admit()) {
      Haptics.error();
      const err = error as Object as ErrorWithCode;
      const key = restoreModelErrorKey(err?.code);
      return {
        succeeded: false,
        errorMessage: key === 'failed' && err?.message ? err.message : tr(key)
      };
    }
  }
  return { succeeded: false, errorMessage: '' };
}
