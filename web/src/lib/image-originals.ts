// Background upload of unmodified full-resolution chat image originals to the conversation's machine
// (`POST /api/v1/machines/{mid}/files?dest=attachment` -> `~/.persona/uploads/YYYY-MM-DD/`).
// Loaded lazily when a compressed/sliced/edited image is attached or sent so it stays out of the first screen.
import { credentialOwner, onCredentialChange, subscribeCredentialOwner } from "./api";
import { attachmentPictures, getComposerImages, setComposerImageRemovedHook, setComposerImages, type Attachment } from "./composer-images";
import { fileDestination, MAX_FILE_BYTES } from "./composer-files";
import type { CommentImage, DraftImage } from "./drafts";
import type { ImageLimits } from "./image-limits";
import type { OutgoingImage } from "./composer-outgoing";
import { uploadAttachment, UPLOAD_ATTACHMENT_FEATURE } from "./file-ops";
import { getState } from "./store";

export const ORIGINAL_UPLOAD_TIMEOUT_MS = 10_000;

interface OriginalJob {
  owner: string;
  mid: string;
  dest?: string;
  controller: AbortController;
  promise: Promise<string | undefined>;
  path?: string;
  settled: boolean;
}

const jobs = new Map<string, OriginalJob>();

function currentOwner(): string {
  return credentialOwner();
}

function asNamedFile(blob: Blob, name: string): File {
  const cleanName = name.trim() || "image.png";
  if (blob instanceof File && blob.name === cleanName) return blob;
  return new File([blob], cleanName, { type: blob.type || "application/octet-stream" });
}

/** Whether uploading a preserved original to `mid` is supported and worthwhile right now. */
export function canUploadOriginal(mid: string | undefined, size: number, ownDest?: string): boolean {
  if (!mid || size <= 0 || size > MAX_FILE_BYTES) return false;
  const state = getState();
  const features = state.features ?? [];
  const machine = state.machines?.find((m) => m.id === mid);
  if (machine && !machine.online) return false;
  // Require positive evidence of durable attachment support (or an explicit custom dest such as health reports)
  // so older hubs without `upload_attachment` never receive wasted temp uploads or break legacy upload mocks.
  if (ownDest) return Boolean(fileDestination(ownDest, features));
  return features.includes(UPLOAD_ATTACHMENT_FEATURE);
}

/** Start uploading `blob` as the full-resolution original for attachment `id` on machine `mid`.
 *  Safe to call repeatedly with the same `(id, mid, dest)`: an existing in-flight or completed upload is reused.
 *  Never rejects; upload failures resolve to `undefined` so message sending falls back cleanly to inline images. */
export function startOriginalUpload(
  id: string,
  mid: string,
  blob: Blob,
  name: string,
  ownDest?: string,
): Promise<string | undefined> {
  if (!canUploadOriginal(mid, blob.size, ownDest)) return Promise.resolve(undefined);
  const owner = currentOwner();
  const dest = fileDestination(ownDest, getState().features ?? []);
  const existing = jobs.get(id);
  if (existing && existing.owner === owner && existing.mid === mid && existing.dest === dest) {
    return existing.promise;
  }
  if (existing) cancelOriginalUpload(id);

  const controller = new AbortController();
  const file = asNamedFile(blob, name);
  const job: OriginalJob = {
    owner,
    mid,
    dest,
    controller,
    settled: false,
    promise: Promise.resolve(undefined),
  };

  job.promise = uploadAttachment(mid, file, { name: file.name, dest, signal: controller.signal })
    .then((uploaded) => {
      if (jobs.get(id) !== job || currentOwner() !== owner || controller.signal.aborted) return undefined;
      const path = uploaded?.path?.trim() || undefined;
      job.path = path;
      job.settled = true;
      return path;
    })
    .catch(() => {
      if (jobs.get(id) === job) job.settled = true;
      return undefined;
    });

  jobs.set(id, job);
  return job.promise;
}

/** Returns the already-uploaded path for attachment `id` on machine `mid`, if ready. */
export function readyOriginalPath(id: string, mid: string): string | undefined {
  const job = jobs.get(id);
  if (!job || job.owner !== currentOwner() || job.mid !== mid) return undefined;
  return job.path;
}

/** Cancel and discard any background original upload for attachment `id`. */
export function cancelOriginalUpload(id: string): void {
  const job = jobs.get(id);
  if (!job) return;
  jobs.delete(id);
  if (!job.settled) job.controller.abort();
}

/** Wait for an original upload (starting one if needed when `blob` is supplied) up to `timeoutMs`.
 *  Always resolves; returns `undefined` on timeout, offline machine, cancellation, or error. */
export async function awaitOriginalPath(
  id: string,
  mid: string | undefined,
  opts: {
    existingPath?: string;
    existingMachineId?: string;
    blob?: Blob;
    name?: string;
    dest?: string;
    timeoutMs?: number;
    signal?: AbortSignal;
  } = {},
): Promise<string | undefined> {
  if (!mid || opts.signal?.aborted) return undefined;
  if (opts.existingPath && (!opts.existingMachineId || opts.existingMachineId === mid)) {
    return opts.existingPath;
  }
  const owner = currentOwner();
  let job = jobs.get(id);
  if (job && (job.owner !== owner || job.mid !== mid)) {
    cancelOriginalUpload(id);
    job = undefined;
  }
  if (!job) {
    if (!opts.blob) return undefined;
    const promise = startOriginalUpload(id, mid, opts.blob, opts.name ?? "image.png", opts.dest);
    job = jobs.get(id);
    if (!job) return promise;
  }
  if (job.settled) return job.path;
  const timeoutMs = opts.timeoutMs ?? ORIGINAL_UPLOAD_TIMEOUT_MS;
  const signal = opts.signal;
  if (timeoutMs <= 0 && !signal) return job.promise;
  let timer: ReturnType<typeof setTimeout> | undefined;
  let onAbort: (() => void) | undefined;
  try {
    const waiters: Promise<string | undefined>[] = [job.promise];
    if (timeoutMs > 0) {
      waiters.push(new Promise<undefined>((resolve) => {
        timer = setTimeout(() => resolve(undefined), timeoutMs);
      }));
    }
    if (signal) {
      waiters.push(new Promise<undefined>((resolve) => {
        onAbort = () => resolve(undefined);
        if (signal.aborted) resolve(undefined);
        else signal.addEventListener("abort", onAbort, { once: true });
      }));
    }
    return await Promise.race(waiters);
  } finally {
    if (timer !== undefined) clearTimeout(timer);
    if (signal && onAbort) signal.removeEventListener("abort", onAbort);
  }
}

/** Fit an edited high-resolution blob for the model if needed and upload the full-resolution edit as the preserved original. */
export async function prepareEditedOriginal(
  draftKey: string,
  id: string,
  machineId: string,
  blob: Blob,
  image: DraftImage,
  uploadDest: string | undefined,
  limits: ImageLimits,
  canWrite: () => boolean,
  isCurrentEdit?: (live: Attachment) => boolean,
): Promise<void> {
  try {
    const { fitPicture } = await import("./image-scale");
    const fitted = await fitPicture(blob, limits);
    if (!canWrite()) return;
    let preserved = false;
    if (fitted) {
      preserved = Boolean(fitted.originalPreserved);
      if (!preserved && (fitted.data !== image.data || fitted.mime !== image.mime)) {
        const cur = getComposerImages(draftKey);
        const live = cur.find((a) => a.id === id);
        if (!live || (isCurrentEdit && !isCurrentEdit(live))) return;
        setComposerImages(draftKey, cur.map((a) => (a.id === id ? { ...a, mime: fitted.mime, data: fitted.data, originalPreserved: undefined } : a)));
      }
    }
    if (!preserved && canWrite()) {
      const path = await startOriginalUpload(id, machineId, blob, image.name, uploadDest);
      if (!path || !canWrite()) return;
      const cur = getComposerImages(draftKey);
      const live = cur.find((a) => a.id === id);
      if (!live || (isCurrentEdit && !isCurrentEdit(live))) return;
      setComposerImages(draftKey, cur.map((a) => (a.id === id ? { ...a, originalPath: path, originalMachineId: machineId } : a)));
    }
  } catch {
    // Keep the rendered inline image on any scaling/upload error.
  }
}

/** Resolve all outgoing message images, awaiting any in-flight preserved-original uploads for `machineId`. */
export async function resolveOutgoingImages(
  sent: readonly Attachment[],
  commentImages: readonly CommentImage[],
  machineId: string,
  uploadDest?: string,
): Promise<OutgoingImage[]> {
  const [sentPaths, commentPaths] = await Promise.all([
    Promise.all(sent.map((a) => (
      a.originalPreserved
        ? Promise.resolve(undefined)
        : awaitOriginalPath(a.id, machineId, {
            existingPath: a.originalPath,
            existingMachineId: a.originalMachineId,
            blob: a.editedOriginal ?? (a.edited ? undefined : a.original),
            name: a.name,
            dest: uploadDest,
          })
    ))),
    Promise.all(commentImages.map((c) => (
      c.originalPreserved
        ? Promise.resolve(undefined)
        : awaitOriginalPath(c.id, machineId, {
            existingPath: c.originalPath,
            existingMachineId: c.originalMachineId,
            name: c.name,
            dest: uploadDest,
          })
    ))),
  ]);
  return [
    ...sent.flatMap((a, idx) => {
      const path = sentPaths[idx];
      return attachmentPictures(a).map((s) => (path ? { mime: s.mime, data: s.data, original_path: path } : { mime: s.mime, data: s.data }));
    }),
    ...commentImages.map((c, idx) => {
      const path = commentPaths[idx];
      return path ? { mime: c.mime, data: c.data, original_path: path } : { mime: c.mime, data: c.data };
    }),
  ];
}

/** Upload a one-shot original image (used by flows without a persistent composer draft, e.g. new-agent delivery). */
export async function uploadOriginalOnce(
  mid: string | undefined,
  blob: Blob,
  name: string,
  opts: { dest?: string; timeoutMs?: number; signal?: AbortSignal } = {},
): Promise<string | undefined> {
  if (!mid || opts.signal?.aborted || !canUploadOriginal(mid, blob.size, opts.dest)) return undefined;
  const id = `oneshot-${Date.now()}-${Math.random().toString(36).slice(2, 8)}`;
  try {
    return await awaitOriginalPath(id, mid, { blob, name, dest: opts.dest, timeoutMs: opts.timeoutMs, signal: opts.signal });
  } finally {
    cancelOriginalUpload(id);
  }
}

function clearAllJobs() {
  for (const job of jobs.values()) {
    if (!job.settled) job.controller.abort();
  }
  jobs.clear();
}

export function resetOriginalUploadsForTests() {
  clearAllJobs();
}

setComposerImageRemovedHook(cancelOriginalUpload);

if (typeof window === "undefined") onCredentialChange(clearAllJobs);
else subscribeCredentialOwner(clearAllJobs);
