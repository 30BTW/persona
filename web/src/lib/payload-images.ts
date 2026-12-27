// Durable image payloads for recovery records whose words live in localStorage: in-flight outbox pictures and
// comment images attached to an unsent quote. localStorage deliberately keeps only the image count; this small
// IndexedDB store keeps the base64 pictures across a real document reload. Every record is deleted with the message
// or quote it belongs to. A failed write is remembered and reported to sign-in preservation so an explicit reload
// cannot silently discard the only durable copy.

export interface PayloadImage {
  mime: string;
  data: string;
  original_path?: string;
}

const tails = new Map<string, Promise<void>>();
const failedRecords = new Map<string, unknown>();
const loadStore = () => import("./payload-images-idb");

function recordKey(namespace: string, id: string) {
  return JSON.stringify([namespace, id]);
}

function enqueue(namespace: string, id: string, write: () => Promise<void>, recordFailure = true): Promise<void> {
  const key = recordKey(namespace, id);
  const previous = tails.get(key) ?? Promise.resolve();
  const next = previous.catch(() => {}).then(async () => {
    await write();
    failedRecords.delete(key);
  }).catch((error) => {
    // Failed deletes do not block a reload: the record is no longer needed for recovery.
    if (recordFailure) failedRecords.set(key, error);
    else failedRecords.delete(key);
  });
  tails.set(key, next);
  void next.then(() => { if (tails.get(key) === next) tails.delete(key); });
  return next;
}

export function savePayloadImages(namespace: string, id: string, images: readonly PayloadImage[]): Promise<void> {
  if (!images.length) return deletePayloadImages(namespace, id);
  return enqueue(namespace, id, async () => {
    const db = await loadStore();
    await db.put({ namespace, id, updatedAt: Date.now(), images: images.map((image) => ({ ...image })) });
  });
}

export function deletePayloadImages(namespace: string, id: string): Promise<void> {
  failedRecords.delete(recordKey(namespace, id));
  return enqueue(namespace, id, async () => (await loadStore()).remove(namespace, id), false);
}

/** Reads after any queued write for the same record, so a flush followed by a reload observes the latest payload. */
export async function readPayloadImages<T extends PayloadImage = PayloadImage>(namespace: string, id: string): Promise<T[] | undefined> {
  const key = recordKey(namespace, id);
  const pending = tails.get(key);
  if (pending) await pending;
  try {
    const record = await (await loadStore()).get(namespace, id);
    return record?.images?.length ? record.images.map((image) => ({ ...image })) as T[] : undefined;
  } catch {
    return undefined;
  }
}

/** Deletes one exact namespace (a conversation's quote images), never a prefix shared by sibling conversations. */
export async function deletePayloadImageNamespace(namespace: string): Promise<void> {
  await flushPayloadImages();
  for (const key of [...failedRecords.keys()]) {
    try {
      const parsed: unknown = JSON.parse(key);
      if (Array.isArray(parsed) && parsed[0] === namespace) failedRecords.delete(key);
    } catch {
      // Ignore an unrecognised diagnostics key.
    }
  }
  try {
    await (await loadStore()).removeNamespace(namespace);
  } catch {
    // Storage may be unavailable; the record is already absent from this page's memory.
  }
}

/** Waits for every queued write and returns false when any record is still failed. */
export async function flushPayloadImages(): Promise<boolean> {
  await Promise.allSettled([...tails.values()]);
  return failedRecords.size === 0;
}

export function payloadImageWriteFailureCount(): number {
  return failedRecords.size;
}

/** Credential changes drop every private image payload. Durable text/metadata may still recover as lost-image records. */
export async function clearPayloadImages(): Promise<void> {
  await flushPayloadImages();
  failedRecords.clear();
  try {
    await (await loadStore()).clear();
  } catch {
    // No database or blocked storage: there is nothing this call can remove.
  }
}

export async function resetPayloadImagesForTests(): Promise<void> {
  await flushPayloadImages();
  await (await loadStore()).closeForTests();
  tails.clear();
  failedRecords.clear();
}
