import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { DatabaseSync } from 'node:sqlite';
import { resolveArkTSImport } from './support/arkts-import.mjs';

registerHooks({
  resolve(specifier, context, next) {
    if (specifier.startsWith('@kit.') || specifier.startsWith('@ohos.')) {
      return { url: 'archive-close-kit:' + specifier, shortCircuit: true };
    }
    if (specifier.startsWith('.') && context.parentURL?.includes('/entry/src/main/ets/')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('archive-close-kit:')) {
      return {
        format: 'module',
        shortCircuit: true,
        source: 'export const relationalStore = { SecurityLevel: { S3: 3 } }; export const common = {};'
      };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const cleaned = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(cleaned, { mode: 'transform' }) };
    }
    return next(url, context);
  }
});

const { IndexedArchiveStore, setIndexedArchiveRdbFactoryForTest } = await import(
  '../entry/src/main/ets/platform/IndexedArchiveStore.ets'
);

function createStrictSqliteAdapter(db, hooks = {}) {
  let closed = false;
  let activeQueries = 0;
  let closedWhileActive = false;
  let useAfterClose = 0;

  const adapter = {
    stats: {
      get closed() { return closed; },
      get closedWhileActive() { return closedWhileActive; },
      get useAfterClose() { return useAfterClose; }
    },
    async executeSql(sql, bindArgs = []) {
      if (closed) {
        useAfterClose++;
        throw new Error('database_closed');
      }
      if (hooks.onExecuteSql) await hooks.onExecuteSql(sql, bindArgs);
      if (closed) {
        useAfterClose++;
        throw new Error('database_closed');
      }
      if (!bindArgs || bindArgs.length === 0) {
        db.exec(sql);
        return;
      }
      db.prepare(sql).run(...bindArgs);
    },
    async querySql(sql, bindArgs = []) {
      if (closed) {
        useAfterClose++;
        throw new Error('database_closed');
      }
      activeQueries++;
      try {
        if (hooks.onQuerySql) await hooks.onQuerySql(sql, bindArgs);
        if (closed) {
          useAfterClose++;
          throw new Error('database_closed');
        }
        const rows = db.prepare(sql).all(...(bindArgs || []));
        let index = -1;
        const valuesAt = (row) => (row ? Object.values(row) : []);
        return {
          goToFirstRow() {
            if (rows.length === 0) return false;
            index = 0;
            return true;
          },
          goToNextRow() {
            if (index + 1 >= rows.length) return false;
            index += 1;
            return true;
          },
          getString(col) {
            const v = valuesAt(rows[index])[col];
            return v === null || v === undefined ? '' : String(v);
          },
          getLong(col) {
            const v = valuesAt(rows[index])[col];
            return typeof v === 'number' ? Math.trunc(v) : Number(v || 0);
          },
          close() {}
        };
      } finally {
        activeQueries--;
      }
    },
    beginTransaction() {
      if (closed) {
        useAfterClose++;
        throw new Error('database_closed');
      }
      db.exec('BEGIN IMMEDIATE');
    },
    commit() {
      db.exec('COMMIT');
    },
    rollBack() {
      db.exec('ROLLBACK');
    },
    async close() {
      if (activeQueries > 0) closedWhileActive = true;
      closed = true;
    }
  };
  return adapter;
}

function makeRng(seed) {
  let s = seed >>> 0;
  return () => {
    s = (Math.imul(1664525, s) + 1013904223) >>> 0;
    return s / 0x100000000;
  };
}

test('close() waits for in-flight search() before closing SQLite handle and search resolves cleanly to []', async (t) => {
  const db = new DatabaseSync(':memory:');
  t.after(() => {
    setIndexedArchiveRdbFactoryForTest(undefined);
    db.close();
  });

  let ftsEntered;
  let releaseFts;
  const ftsStarted = new Promise((r) => { ftsEntered = r; });
  const ftsGate = new Promise((r) => { releaseFts = r; });
  let interceptMatch = false;
  let adapter;

  setIndexedArchiveRdbFactoryForTest(async () => {
    adapter = createStrictSqliteAdapter(db, {
      async onQuerySql(sql) {
        if (interceptMatch && /archive_fts MATCH/i.test(sql)) {
          interceptMatch = false;
          ftsEntered();
          await ftsGate;
        }
      }
    });
    return adapter;
  });

  const store = new IndexedArchiveStore('test_close_search_race.db');
  await store.open();
  const scope = store.scopeFor('hub-1', 'mgr');
  await store.indexConversations(scope, [
    { id: 'c1', title: 'Quarterly planning', summary: 'Roadmap goals', updatedAt: 1000 }
  ]);

  interceptMatch = true;
  const searchPromise = store.search(scope, 'Quarterly');
  await ftsStarted;

  // Trigger close() while FTS query is actively executing.
  const closePromise = store.close();
  await new Promise((r) => setImmediate(r));

  assert.equal(
    adapter.stats.closedWhileActive,
    false,
    'close() must wait for active search() queries before closing the underlying RDB handle'
  );
  assert.equal(adapter.stats.closed, false, 'db.close() must not run while search() is still inside querySql');

  releaseFts();
  const [hits] = await Promise.all([searchPromise, closePromise]);

  assert.deepEqual(hits, [], 'search() racing with close() must resolve cleanly to [] instead of throwing');
  assert.equal(adapter.stats.closed, true);
  assert.equal(adapter.stats.useAfterClose, 0, 'search() must never fall through to LIKE on a closed RDB handle');
});

test('stale search() FTS failure on a retired handle does not disable fts5Enabled on a reopened store', async (t) => {
  const db = new DatabaseSync(':memory:');
  t.after(() => {
    setIndexedArchiveRdbFactoryForTest(undefined);
    db.close();
  });

  let ftsEntered;
  let failFts;
  const ftsStarted = new Promise((r) => { ftsEntered = r; });
  const ftsGate = new Promise((_r, rej) => { failFts = rej; });
  let handleIdx = 0;

  setIndexedArchiveRdbFactoryForTest(async () => {
    const myIdx = ++handleIdx;
    return createStrictSqliteAdapter(db, {
      async onQuerySql(sql, bindArgs) {
        if (myIdx === 1 && /archive_fts MATCH/i.test(sql) && bindArgs?.[0] !== 'persona_fts_probe') {
          // Intercept the first non-probe FTS search on handle 1.
          ftsEntered();
          await ftsGate;
        }
      }
    });
  });

  const store = new IndexedArchiveStore('test_reopen_fts_poison.db');
  await store.open();
  const scope = store.scopeFor('hub-1', 'mgr');
  await store.indexConversations(scope, [
    { id: 'c1', title: 'Alpha release', summary: 'Shipping notes', updatedAt: 1000 }
  ]);

  const staleSearch = store.search(scope, 'Alpha');
  await ftsStarted;

  // Close and immediately reopen a fresh store handle while staleSearch is suspended.
  const closing = store.close();
  const reopening = store.open();
  await reopening;
  assert.equal(store.isFts5Available(), true, 'reopened store must have FTS5 available');

  // Old handle's FTS query now rejects -> must NOT poison the new handle's fts5Enabled!
  failFts(new Error('handle_retired'));
  const [hits] = await Promise.all([staleSearch, closing]);

  assert.deepEqual(hits, []);
  assert.equal(
    store.isFts5Available(),
    true,
    'stale FTS query error from a retired handle must not disable FTS5 on the reopened store'
  );
  await store.close();
});

test('purgeHub() mid-search aborts remaining N+1 metadata lookups for the retired scope', async (t) => {
  const db = new DatabaseSync(':memory:');
  t.after(() => {
    setIndexedArchiveRdbFactoryForTest(undefined);
    db.close();
  });

  let metaEntered;
  let releaseMeta;
  const metaStarted = new Promise((r) => { metaEntered = r; });
  const metaGate = new Promise((r) => { releaseMeta = r; });
  let metaCalls = 0;

  setIndexedArchiveRdbFactoryForTest(async () => createStrictSqliteAdapter(db, {
    async onQuerySql(sql) {
      if (/FROM archive_conversations WHERE scope = \? AND id = \?/i.test(sql)) {
        metaCalls++;
        if (metaCalls === 1) {
          metaEntered();
          await metaGate;
        }
      }
    }
  }));

  const store = new IndexedArchiveStore('test_purge_abort_n1.db');
  await store.open();
  const scope = store.scopeFor('hub-secret', 'mgr');
  await store.indexConversations(scope, [
    { id: 'c1', title: 'Secret alpha', summary: 'one', updatedAt: 1000 },
    { id: 'c2', title: 'Secret beta', summary: 'two', updatedAt: 1001 },
    { id: 'c3', title: 'Secret gamma', summary: 'three', updatedAt: 1002 },
    { id: 'c4', title: 'Secret delta', summary: 'four', updatedAt: 1003 }
  ]);

  const searching = store.search(scope, 'Secret');
  await metaStarted;

  // Purge the hub while the first metadata lookup is paused.
  const purging = store.purgeHub('hub-secret');
  releaseMeta();
  const [hits] = await Promise.all([searching, purging]);

  assert.deepEqual(hits, []);
  assert.equal(
    metaCalls,
    1,
    'queryFtsCandidates must stop issuing further N+1 metadata queries once scope is purged'
  );
  await store.close();
});

test('close() waits for in-flight CJK LIKE fallback search() before closing handle', async (t) => {
  const db = new DatabaseSync(':memory:');
  t.after(() => {
    setIndexedArchiveRdbFactoryForTest(undefined);
    db.close();
  });

  let likeEntered;
  let releaseLike;
  const likeStarted = new Promise((r) => { likeEntered = r; });
  const likeGate = new Promise((r) => { releaseLike = r; });
  let interceptLike = false;
  let adapter;

  setIndexedArchiveRdbFactoryForTest(async () => {
    adapter = createStrictSqliteAdapter(db, {
      async onQuerySql(sql) {
        if (interceptLike && /LIKE \? ESCAPE/i.test(sql)) {
          interceptLike = false;
          likeEntered();
          await likeGate;
        }
      }
    });
    return adapter;
  });

  const store = new IndexedArchiveStore('test_close_like_race.db');
  await store.open();
  const scope = store.scopeFor('hub-1', 'mgr');
  await store.indexConversations(scope, [
    { id: 'c1', title: 'Schedule', summary: 'Meeting notes', updatedAt: 1000 }
  ]);

  interceptLike = true;
  // Non-ASCII query forces fallback to LIKE when FTS returns 0 hits.
  const searchPromise = store.search(scope, '\u30e1\u30e2');
  await likeStarted;

  const closePromise = store.close();
  await new Promise((r) => setImmediate(r));
  assert.equal(adapter.stats.closedWhileActive, false, 'close() must wait for active LIKE fallback query');
  assert.equal(adapter.stats.closed, false);

  releaseLike();
  const [hits] = await Promise.all([searchPromise, closePromise]);
  assert.deepEqual(hits, []);
  assert.equal(adapter.stats.useAfterClose, 0);
});

test('seeded interleaving: 40 seeds of open, index, FTS/LIKE search, purgeHub, and close have zero use-after-close errors', async (t) => {
  t.after(() => {
    setIndexedArchiveRdbFactoryForTest(undefined);
  });

  for (let seed = 1; seed <= 40; seed++) {
    const rng = makeRng(seed);
    const db = new DatabaseSync(':memory:');
    const adapters = [];

    setIndexedArchiveRdbFactoryForTest(async () => {
      const a = createStrictSqliteAdapter(db, {
        async onQuerySql() {
          if (rng() < 0.35) await new Promise((r) => setImmediate(r));
        },
        async onExecuteSql() {
          if (rng() < 0.25) await new Promise((r) => setImmediate(r));
        }
      });
      adapters.push(a);
      return a;
    });

    const store = new IndexedArchiveStore(`test_seed_${seed}.db`);
    await store.open();
    const ops = [];
    let itemCounter = 1;

    for (let step = 0; step < 25; step++) {
      const r = rng();
      const hub = rng() < 0.5 ? 'hub-a' : 'hub-b';
      if (r < 0.22) {
        const sc = store.scopeFor(hub, 'mgr');
        const n = itemCounter++;
        ops.push(store.indexConversations(sc, [
          { id: `c-${n}`, title: `Project ${hub} ${n}`, summary: `Summary ${n}`, updatedAt: 1000 + n }
        ]).catch(() => {}));
      } else if (r < 0.48) {
        const sc = store.scopeFor(hub, 'mgr');
        const query = rng() < 0.7 ? 'Project' : '\u30c6\u30b9\u30c8';
        ops.push(store.search(sc, query));
      } else if (r < 0.62) {
        ops.push(store.purgeHub(hub).catch(() => {}));
      } else if (r < 0.72) {
        store.allowHub(hub);
      } else if (r < 0.85) {
        ops.push(store.close().catch(() => {}));
      } else {
        ops.push(store.open().catch(() => {}));
      }
      await new Promise((resolve) => setImmediate(resolve));
    }

    const settled = await Promise.allSettled(ops);
    await store.close();

    for (let i = 0; i < settled.length; i++) {
      assert.equal(
        settled[i].status,
        'fulfilled',
        `seed=${seed} op[${i}] rejected unexpectedly: ${settled[i].status === 'rejected' ? settled[i].reason : ''}`
      );
    }
    for (let i = 0; i < adapters.length; i++) {
      assert.equal(adapters[i].stats.closedWhileActive, false, `seed=${seed} adapter[${i}] closed while query active`);
      assert.equal(adapters[i].stats.useAfterClose, 0, `seed=${seed} adapter[${i}] suffered use-after-close`);
    }
    db.close();
  }
});
