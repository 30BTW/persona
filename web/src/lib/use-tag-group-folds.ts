// Per-browser persisted fold state for dynamic pinned tag groups in the sidebar (`fold:tag-group:<encoded-tag>`).
// Uses the same storage, fold-all, and active-row reveal rules as useFolded without calling hooks in a dynamic loop.
import { useCallback, useContext, useEffect, useMemo, useState } from "react";
import { tagGroupFoldKey, type ConversationTagGroup } from "./conversation-groups";
import { foldedNow } from "./fold";
import { foldDecided, FoldMissed, missedFoldAll } from "./fold-all";
import { onFoldAll } from "./sidebar-api";
import type { Session } from "./types";
import { FoldScope, LocateGeneration } from "./use-folded";

function readFoldStorage(key: string): string | null {
  try {
    return localStorage.getItem(`fold:${key}`);
  } catch {
    return null;
  }
}

function writeFoldStorage(key: string, value: "0" | "1"): void {
  try {
    localStorage.setItem(`fold:${key}`, value);
  } catch {
    // Storage unavailable: fold still updates in memory for this session.
  }
}

export function useTagGroupFolds<T extends Pick<Session, "session_id" | "tags">>(
  groups: readonly ConversationTagGroup<T>[],
  activeKey: string,
  explicitLocateGen?: number,
): { isFolded: (tag: string) => boolean; toggle: (tag: string) => void } {
  const within = useContext(FoldScope);
  const region = useContext(FoldMissed);
  const ctxLocateGen = useContext(LocateGeneration);
  const locateGen = explicitLocateGen ?? ctxLocateGen;
  const [stored, setStored] = useState<Record<string, string | null>>({});
  const [opened, setOpened] = useState<Record<string, boolean>>({});
  const [held, setHeld] = useState<Record<string, boolean>>({});
  const [seenLocate, setSeenLocate] = useState(locateGen);
  const locating = seenLocate !== locateGen;
  if (locating) setSeenLocate(locateGen);

  // Synchronize newly seen tags, removed tags, and active-row holds during render so revealed rows lay out on the same frame.
  let nextStored: Record<string, string | null> | null = null;
  let nextOpened: Record<string, boolean> | null = null;
  let nextHeld: Record<string, boolean> | null = null;

  const currentTags = new Set(groups.map((g) => g.tag));
  for (const tag of Object.keys(stored)) {
    if (!currentTags.has(tag)) {
      nextStored ??= { ...stored };
      delete nextStored[tag];
    }
  }
  for (const tag of Object.keys(held)) {
    if (!currentTags.has(tag)) {
      nextHeld ??= { ...held };
      delete nextHeld[tag];
    }
  }
  for (const tag of Object.keys(opened)) {
    if (!currentTags.has(tag)) {
      nextOpened ??= { ...opened };
      delete nextOpened[tag];
    }
  }

  for (const group of groups) {
    const tag = group.tag;
    const key = tagGroupFoldKey(tag);
    const hasActive = group.items.some((c) => activeKey === `j:${c.session_id}`);
    if (!Object.hasOwn(stored, tag)) {
      const missed = missedFoldAll(key, within, region.since);
      let value: string | null;
      if (missed !== undefined) {
        const next: "0" | "1" = missed ? "1" : "0";
        writeFoldStorage(key, next);
        value = next;
      } else {
        value = readFoldStorage(key);
      }
      nextStored ??= { ...stored };
      nextStored[tag] = value;
      nextHeld ??= { ...held };
      nextHeld[tag] = hasActive;
      if (hasActive) {
        nextOpened ??= { ...opened };
        nextOpened[tag] = true;
      }
    } else if (Boolean(held[tag]) !== hasActive) {
      nextHeld ??= { ...held };
      nextHeld[tag] = hasActive;
      if (hasActive) {
        nextOpened ??= { ...opened };
        nextOpened[tag] = true;
      }
    } else if (locating && hasActive && !opened[tag]) {
      nextOpened ??= { ...opened };
      nextOpened[tag] = true;
    }
  }
  if (nextStored) setStored(nextStored);
  if (nextHeld) setHeld(nextHeld);
  if (nextOpened) setOpened(nextOpened);

  const tagsSignature = groups.map((g) => g.tag).join("\u0000");
  useEffect(() => {
    if (!tagsSignature) return;
    const tags = tagsSignature.split("\u0000");
    return onFoldAll((folded) => {
      const next: "0" | "1" = folded ? "1" : "0";
      setStored((prev) => {
        const updated = { ...prev };
        for (const tag of tags) {
          const key = tagGroupFoldKey(tag);
          writeFoldStorage(key, next);
          foldDecided(key);
          updated[tag] = next;
        }
        return updated;
      });
      setOpened({});
    }, within);
  }, [tagsSignature, within]);

  const effectiveStored = nextStored ?? stored;
  const effectiveOpened = nextOpened ?? opened;
  const emptyByTag = useMemo(() => new Map(groups.map((g) => [g.tag, g.items.length === 0])), [groups]);

  const isFolded = useCallback((tag: string): boolean => {
    if (effectiveOpened[tag]) return false;
    const initial = emptyByTag.get(tag) ?? false;
    return foldedNow(effectiveStored[tag] ?? null, initial);
  }, [effectiveOpened, effectiveStored, emptyByTag]);

  const toggle = useCallback((tag: string): void => {
    const key = tagGroupFoldKey(tag);
    const currentlyFolded = isFolded(tag);
    const next: "0" | "1" = currentlyFolded ? "0" : "1";
    writeFoldStorage(key, next);
    foldDecided(key);
    setStored((prev) => ({ ...prev, [tag]: next }));
    setOpened((prev) => {
      if (!prev[tag]) return prev;
      const copy = { ...prev };
      delete copy[tag];
      return copy;
    });
  }, [isFolded]);

  return { isFolded, toggle };
}
