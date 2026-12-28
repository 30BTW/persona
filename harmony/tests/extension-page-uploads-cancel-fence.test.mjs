import test from 'node:test';
import assert from 'node:assert/strict';
import { uploadExtensionFiles } from '../entry/src/main/ets/core/ExtensionPageUploads.ts';

function makeSource(name, size) {
  return {
    name,
    size,
    async readChunk(_offset, length) {
      return new Uint8Array(length).fill(1).buffer;
    }
  };
}

function makeRng(seed) {
  let state = seed >>> 0;
  return () => {
    state = (Math.imul(state, 1664525) + 1013904223) >>> 0;
    return state / 0x100000000;
  };
}

test('uploadExtensionFiles rejects and cancels server uploads when cancelled during final putChunk or zero-byte startUpload', async () => {
  // Case 1: cancellation arrives while the final putChunk is in flight
  let cancelled = false;
  const deleted = [];
  const progress = [];
  await assert.rejects(
    uploadExtensionFiles({
      extensionId: 'bookshelf',
      uiId: 'library',
      managerId: 'mgr-1',
      files: [makeSource('chapter.epub', 1024)],
      isCancelled: () => cancelled,
      onProgress: (p) => progress.push(p),
      transport: {
        startUpload: async () => ({ id: 'up_final', chunk_bytes: 65536 }),
        putChunk: async () => {
          cancelled = true;
          return { received: 1024 };
        },
        cancelUpload: async (p) => { deleted.push(p); }
      }
    }),
    /upload_cancelled/
  );
  assert.deepEqual(deleted, ['/api/v1/extensions/bookshelf/-/uploads/up_final']);
  // Progress must not report 1024/1024 completion after cancellation fired during putChunk.
  assert.equal(progress.some((p) => p.sent === 1024), false);

  // Case 2: cancellation arrives while startUpload is in flight for a 0-byte file
  let cancelledZero = false;
  const deletedZero = [];
  await assert.rejects(
    uploadExtensionFiles({
      extensionId: 'bookshelf',
      uiId: 'library',
      files: [makeSource('empty.txt', 0)],
      isCancelled: () => cancelledZero,
      transport: {
        startUpload: async () => {
          cancelledZero = true;
          return { id: 'up_zero', chunk_bytes: 65536 };
        },
        putChunk: async () => ({ received: 0 }),
        cancelUpload: async (p) => { deletedZero.push(p); }
      }
    }),
    /upload_cancelled/
  );
  assert.deepEqual(deletedZero, ['/api/v1/extensions/bookshelf/-/uploads/up_zero']);
});

test('seeded interleaving: cancellation at any await boundary never resolves tokens and always cleans up every created upload', async () => {
  const SEEDS = 64;
  for (let seed = 1; seed <= SEEDS; seed++) {
    const rng = makeRng(seed);
    const fileCount = 1 + Math.floor(rng() * 3);
    const files = [];
    for (let i = 0; i < fileCount; i++) {
      const sizePick = Math.floor(rng() * 3);
      const size = sizePick === 0 ? 0 : sizePick === 1 ? 1024 : 140000;
      files.push(makeSource(`f${i}.txt`, size));
    }
    const created = [];
    const cancelledUploads = [];
    let cancelled = false;
    let step = 0;
    const totalExpectedSteps = files.reduce(
      (acc, f) => acc + 1 + (f.size === 0 ? 0 : Math.ceil(f.size / 65536) * 2),
      0
    );
    const cancelAtStep = 1 + Math.floor(rng() * totalExpectedSteps);

    const wrappedFiles = files.map((f) => ({
      name: f.name,
      size: f.size,
      async readChunk(offset, length) {
        step++;
        if (step === cancelAtStep) cancelled = true;
        return await f.readChunk(offset, length);
      }
    }));

    let seq = 0;
    await assert.rejects(
      uploadExtensionFiles({
        extensionId: 'ext',
        uiId: 'ui',
        files: wrappedFiles,
        isCancelled: () => cancelled,
        transport: {
          startUpload: async () => {
            const id = `up_${seed}_${++seq}`;
            created.push(id);
            step++;
            if (step === cancelAtStep) cancelled = true;
            return { id, chunk_bytes: 65536 };
          },
          putChunk: async () => {
            step++;
            if (step === cancelAtStep) cancelled = true;
            return { received: 1 };
          },
          cancelUpload: async (p) => {
            cancelledUploads.push(p);
          }
        }
      }),
      /upload_cancelled/,
      `seed=${seed} cancelAtStep=${cancelAtStep} must reject with upload_cancelled`
    );
    assert.deepEqual(
      cancelledUploads,
      created.map((id) => `/api/v1/extensions/ext/-/uploads/${id}`),
      `seed=${seed} must cancel every created upload token`
    );
  }
});
