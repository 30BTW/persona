// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createPrng } from "../../test/mbt-engine";

const apiMock = vi.hoisted(() => vi.fn());

vi.mock("../../lib/api", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../lib/api")>();
  return {
    ...actual,
    api: (...args: unknown[]) => apiMock(...args),
  };
});

import { credentialOwner, getToken, setToken } from "../../lib/api";
import {
  clearWorkspaceCache,
  fetchWorkspaceBoard,
  fetchWorkspaceDirections,
  fetchWorkspaceRepositories,
  getCachedWorkspaceSnapshot,
  type WorkspaceDirectionItem,
  type WorkspaceRepositoryItem,
} from "./api";
import type { TodoBoardProjection } from "../../lib/todo-board-wire";

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function makeBoard(tag: string): TodoBoardProjection {
  return {
    status_groups: [],
    direction_groups: [
      {
        direction_id: tag as TodoBoardProjection["direction_groups"][number]["direction_id"],
        label: tag,
        counts: { needs_you: 0, in_progress: 0, pending_review: 0, waiting: 0, done: 0, total: 0 },
        todo_ids: [],
      },
    ],
    project_groups: [],
    pending_decisions: [],
    sidebar_tree: [],
    counts: {
      open_total: 0,
      needs_you: 0,
      in_progress: 0,
      pending_review: 0,
      waiting: 0,
      can_wait: 0,
      todo: 0,
      someday: 0,
      done: 0,
      cancelled: 0,
    },
  };
}

function makeDirections(tag: string): { directions: WorkspaceDirectionItem[] } {
  return { directions: [{ id: tag, name: tag }] };
}

function makeRepositories(tag: string): { repositories: WorkspaceRepositoryItem[] } {
  return {
    repositories: [
      {
        id: tag,
        name: tag,
        path: `/repos/${tag}`,
        canonical_url: `https://example.com/${tag}`,
        provider: "github",
      },
    ],
  };
}

describe("task-workspace api snapshot fencing", () => {
  let savedToken = "";

  beforeEach(() => {
    savedToken = getToken();
    setToken("owner-token-a");
    clearWorkspaceCache();
    apiMock.mockReset();
  });

  afterEach(() => {
    clearWorkspaceCache();
    setToken(savedToken);
    apiMock.mockReset();
  });

  it("does not poison the new owner snapshot cache when opts.owner is omitted and credentials switch mid-flight", async () => {
    const boardReq = deferred<TodoBoardProjection>();
    const dirsReq = deferred<{ directions: WorkspaceDirectionItem[] }>();
    const reposReq = deferred<{ repositories: WorkspaceRepositoryItem[] }>();

    apiMock
      .mockReturnValueOnce(boardReq.promise)
      .mockReturnValueOnce(dirsReq.promise)
      .mockReturnValueOnce(reposReq.promise);

    const pBoard = fetchWorkspaceBoard({ manager: "mgr-1" });
    const pDirs = fetchWorkspaceDirections({ manager: "mgr-1" });
    const pRepos = fetchWorkspaceRepositories({ manager: "mgr-1" });

    // Switch credentials while all three reads from owner A are in flight.
    const ownerA = credentialOwner();
    setToken("owner-token-b");
    const ownerB = credentialOwner();
    expect(ownerB).not.toBe(ownerA);

    // Every request must also have received an auth fence bound to owner A even when opts.owner was omitted.
    for (const call of apiMock.mock.calls) {
      const init = call[1] as { isAuthContextCurrent?: () => boolean } | undefined;
      expect(typeof init?.isAuthContextCurrent).toBe("function");
      expect(init?.isAuthContextCurrent?.()).toBe(false);
    }

    boardReq.resolve(makeBoard("secret-a"));
    dirsReq.resolve(makeDirections("secret-a"));
    reposReq.resolve(makeRepositories("secret-a"));
    await Promise.all([pBoard, pDirs, pRepos]);

    expect(getCachedWorkspaceSnapshot(ownerB, "mgr-1")).toBeUndefined();
  });

  it("rejects stale responses across ABA owner round-trips, cache clears, and out-of-order concurrent reads", async () => {
    const ownerA = credentialOwner();

    // 1. Out-of-order concurrent reads within the same owner: older response must not overwrite newer.
    const olderBoard = deferred<TodoBoardProjection>();
    const newerBoard = deferred<TodoBoardProjection>();
    apiMock.mockReturnValueOnce(olderBoard.promise).mockReturnValueOnce(newerBoard.promise);

    const pOlder = fetchWorkspaceBoard({ manager: "mgr-1", owner: ownerA });
    const pNewer = fetchWorkspaceBoard({ manager: "mgr-1", owner: ownerA });

    newerBoard.resolve(makeBoard("fresh-2"));
    await pNewer;
    olderBoard.resolve(makeBoard("stale-1"));
    await pOlder;

    expect(getCachedWorkspaceSnapshot(ownerA, "mgr-1")?.board?.direction_groups[0]?.direction_id).toBe("fresh-2");

    // 2. Credential switch to another token and back to the original token must not allow pre-switch reads to repopulate cache.
    const preSwitchDirs = deferred<{ directions: WorkspaceDirectionItem[] }>();
    apiMock.mockReturnValueOnce(preSwitchDirs.promise);
    const pPreSwitch = fetchWorkspaceDirections({ manager: "mgr-1", owner: ownerA });

    setToken("owner-token-b");
    setToken("owner-token-a");
    const ownerAReturned = credentialOwner();

    preSwitchDirs.resolve(makeDirections("pre-switch-a"));
    await pPreSwitch;

    expect(getCachedWorkspaceSnapshot(ownerA, "mgr-1")?.directions).toBeUndefined();
    expect(getCachedWorkspaceSnapshot(ownerAReturned, "mgr-1")?.directions).toBeUndefined();

    // 3. Explicit clearWorkspaceCache while a read is in flight must fence that read's cache commit.
    const preClearRepos = deferred<{ repositories: WorkspaceRepositoryItem[] }>();
    apiMock.mockReturnValueOnce(preClearRepos.promise);
    const pPreClear = fetchWorkspaceRepositories({ manager: "mgr-1", owner: ownerA });
    clearWorkspaceCache();
    preClearRepos.resolve(makeRepositories("pre-clear-a"));
    await pPreClear;

    expect(getCachedWorkspaceSnapshot(ownerA, "mgr-1")?.repositories).toBeUndefined();

    // 4. Aborted signal resolving concurrently must not commit to cache.
    const ac = new AbortController();
    const abortedBoard = deferred<TodoBoardProjection>();
    apiMock.mockReturnValueOnce(abortedBoard.promise);
    const pAborted = fetchWorkspaceBoard({ manager: "mgr-1", owner: ownerA, signal: ac.signal });
    ac.abort();
    abortedBoard.resolve(makeBoard("aborted-a"));
    await pAborted;

    expect(getCachedWorkspaceSnapshot(ownerA, "mgr-1")?.board).toBeUndefined();
  });

  it("maintains snapshot isolation and monotonic freshness under bounded deterministic seeded interleavings (MBT)", async () => {
    const tokens = ["mbt-owner-1", "mbt-owner-2"];
    const managers = ["mgr-a", "mgr-b"];
    const fields = ["board", "directions", "repositories"] as const;
    type Field = (typeof fields)[number];

    interface Flight {
      id: number;
      owner: string;
      manager: string;
      field: Field;
      epoch: number;
      seq: number;
      ac: AbortController;
      tag: string;
      settled: boolean;
      resolve: (value: unknown) => void;
      promise: Promise<unknown>;
    }

    const stats = {
      starts: 0,
      resolves: 0,
      ownerSwitches: 0,
      clears: 0,
      aborts: 0,
      outOfOrderBlocked: 0,
      crossEpochBlocked: 0,
      committed: 0,
    };

    for (const seed of [101, 202, 303, 404]) {
      const rng = createPrng(seed);
      let tokenIdx = 0;
      setToken(tokens[tokenIdx]!);
      clearWorkspaceCache();

      // Reference model state.
      let modelEpoch = 0;
      let modelSeq = 0;
      const modelApplied = new Map<string, { seq: number; tag: string }>();
      const flights: Flight[] = [];

      const modelKey = (owner: string, manager: string, field: Field) => `${owner}\0${manager}\0${field}`;

      const assertMatchesModel = () => {
        const curOwner = credentialOwner();
        for (const mgr of managers) {
          const snap = getCachedWorkspaceSnapshot(curOwner, mgr);
          const expBoard = modelApplied.get(modelKey(curOwner, mgr, "board"))?.tag;
          const expDirs = modelApplied.get(modelKey(curOwner, mgr, "directions"))?.tag;
          const expRepos = modelApplied.get(modelKey(curOwner, mgr, "repositories"))?.tag;
          expect(snap?.board?.direction_groups[0]?.direction_id).toBe(expBoard);
          expect(snap?.directions?.[0]?.id).toBe(expDirs);
          expect(snap?.repositories?.[0]?.id).toBe(expRepos);
        }
      };

      for (let step = 0; step < 100; step++) {
        const pending = flights.filter((f) => !f.settled);
        const roll = rng.int(100);

        if (roll < 44) {
          const manager = rng.pick(managers);
          const field = rng.pick(fields);
          const passOwner = rng.bool(0.5);
          const curOwner = credentialOwner();
          const ac = new AbortController();
          const d = deferred<unknown>();
          apiMock.mockReturnValueOnce(d.promise);
          const id = ++modelSeq;
          const tag = `${curOwner}:${manager}:${field}:${id}`;
          const opts = { manager, signal: ac.signal, ...(passOwner ? { owner: curOwner } : {}) };
          const promise =
            field === "board"
              ? fetchWorkspaceBoard(opts)
              : field === "directions"
                ? fetchWorkspaceDirections(opts)
                : fetchWorkspaceRepositories(opts);
          flights.push({
            id,
            owner: curOwner,
            manager,
            field,
            epoch: modelEpoch,
            seq: id,
            ac,
            tag,
            settled: false,
            resolve: d.resolve,
            promise,
          });
          stats.starts++;
        } else if (roll < 51) {
          tokenIdx = 1 - tokenIdx;
          setToken(tokens[tokenIdx]!);
          modelEpoch++;
          modelApplied.clear();
          stats.ownerSwitches++;
        } else if (roll < 56) {
          clearWorkspaceCache();
          modelEpoch++;
          modelApplied.clear();
          stats.clears++;
        } else if (roll < 64 && pending.length > 0) {
          const f = rng.pick(pending);
          if (!f.ac.signal.aborted) {
            f.ac.abort();
            stats.aborts++;
          }
        } else if (pending.length > 0) {
          const f = rng.pick(pending);
          f.settled = true;
          const payload =
            f.field === "board"
              ? makeBoard(f.tag)
              : f.field === "directions"
                ? makeDirections(f.tag)
                : makeRepositories(f.tag);
          f.resolve(payload);
          await f.promise;
          stats.resolves++;

          const key = modelKey(f.owner, f.manager, f.field);
          const prev = modelApplied.get(key);
          if (f.ac.signal.aborted || f.epoch !== modelEpoch || f.owner !== credentialOwner()) {
            if (f.epoch !== modelEpoch || f.owner !== credentialOwner()) stats.crossEpochBlocked++;
          } else if (prev && f.seq < prev.seq) {
            stats.outOfOrderBlocked++;
          } else {
            modelApplied.set(key, { seq: f.seq, tag: f.tag });
            stats.committed++;
          }
        }

        assertMatchesModel();
      }

      for (const f of flights.filter((item) => !item.settled)) {
        f.settled = true;
        f.resolve(
          f.field === "board"
            ? makeBoard(f.tag)
            : f.field === "directions"
              ? makeDirections(f.tag)
              : makeRepositories(f.tag),
        );
        await f.promise;
      }
    }

    // Anti-vacuity assertions.
    expect(stats.starts).toBeGreaterThan(60);
    expect(stats.resolves).toBeGreaterThan(25);
    expect(stats.ownerSwitches).toBeGreaterThan(15);
    expect(stats.clears).toBeGreaterThan(10);
    expect(stats.aborts).toBeGreaterThan(5);
    expect(stats.crossEpochBlocked).toBeGreaterThan(5);
    expect(stats.outOfOrderBlocked).toBeGreaterThan(0);
    expect(stats.committed).toBeGreaterThan(10);
  });
});
