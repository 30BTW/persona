// On-demand paginated history loader for the Task Workspace Completed / Cancelled folds (#23203).
// Fetches zero bytes on initial mount; loads only when a fold is expanded, refreshes page 1 on
// filter/query/refresh changes, appends cursor pages deduplicated by task ID, and smoothly flags
// 404 for older hubs without `/modules/task-workspace/history`.
import { useCallback, useEffect, useRef, useState } from "react";
import { credentialOwner } from "../../lib/api";
import {
  DEFAULT_HISTORY_LIMIT,
  fetchWorkspaceHistory,
  isAbortLikeError,
  isWorkspaceModuleUnavailableError,
  mergeWorkspaceHistoryItems,
  type WorkspaceHistoryItem,
  type WorkspaceHistoryStatus,
} from "./api";

export interface UseWorkspaceHistoryOptions {
  enabled: boolean;
  status: WorkspaceHistoryStatus;
  direction?: string;
  repositories: readonly string[];
  q: string;
  manager?: string;
  owner: string;
  refreshKey: number;
  pageSize?: number;
}

export interface WorkspaceHistoryFeed {
  items: WorkspaceHistoryItem[];
  totalCount: number | null;
  nextCursor?: string;
  loading: boolean;
  loadingMore: boolean;
  error: unknown;
  fallback404: boolean;
  loadMore: () => void;
  retry: () => void;
}

interface FeedState {
  filterKey: string;
  items: WorkspaceHistoryItem[];
  totalCount: number | null;
  nextCursor?: string;
  loading: boolean;
  loadingMore: boolean;
  error: unknown;
  fallback404: boolean;
}

const INITIAL_STATE: FeedState = {
  filterKey: "",
  items: [],
  totalCount: null,
  nextCursor: undefined,
  loading: false,
  loadingMore: false,
  error: null,
  fallback404: false,
};

export function useWorkspaceHistoryFeed({
  enabled,
  status,
  direction,
  repositories,
  q,
  manager,
  owner,
  refreshKey,
  pageSize = DEFAULT_HISTORY_LIMIT,
}: UseWorkspaceHistoryOptions): WorkspaceHistoryFeed {
  const normalizedDirection = direction?.trim() || "";
  const normalizedQ = q.trim();
  const repositoriesKey = repositories.join("\u0000");
  const scopeKey = `${owner}\u0000${manager?.trim() || ""}`;
  const filterKey = `${scopeKey}\u0000${status}\u0000${normalizedDirection}\u0000${repositoriesKey}\u0000${normalizedQ}`;

  const [state, setState] = useState<FeedState>(INITIAL_STATE);
  const [retryTick, setRetryTick] = useState(0);

  const activeFilterRef = useRef(filterKey);
  activeFilterRef.current = filterKey;
  const loadMoreAbortRef = useRef<AbortController | null>(null);
  const stateRef = useRef(state);
  stateRef.current = state;

  // Reset state whenever auth owner or target manager changes.
  useEffect(() => {
    loadMoreAbortRef.current?.abort();
    loadMoreAbortRef.current = null;
    setState(INITIAL_STATE);
  }, [scopeKey]);

  // Abort any in-flight pagination call on unmount or when disabled.
  useEffect(() => {
    if (!enabled) {
      loadMoreAbortRef.current?.abort();
      loadMoreAbortRef.current = null;
    }
    return () => {
      loadMoreAbortRef.current?.abort();
      loadMoreAbortRef.current = null;
    };
  }, [enabled]);

  // Load page 1 whenever enabled and scope/filter/query/refresh/retry changes.
  useEffect(() => {
    if (!enabled) return;

    loadMoreAbortRef.current?.abort();
    loadMoreAbortRef.current = null;

    const ac = new AbortController();
    const repoList = repositoriesKey ? repositoriesKey.split("\u0000") : undefined;

    setState((prev) => {
      const sameFilter = prev.filterKey === filterKey;
      // Clear stale items immediately when switching direction/repo/search so previous direction rows never flash.
      // Keep `fallback404` sticky within the same (owner, manager) scope until a 200 response clears it so
      // fallback title hydration is not aborted and re-fetched across filter changes on older hubs.
      return {
        filterKey,
        items: sameFilter ? prev.items : [],
        totalCount: sameFilter ? prev.totalCount : null,
        nextCursor: sameFilter ? prev.nextCursor : undefined,
        loading: true,
        loadingMore: false,
        error: null,
        fallback404: prev.fallback404,
      };
    });

    fetchWorkspaceHistory({
      manager,
      owner,
      status,
      direction: normalizedDirection || undefined,
      repositories: repoList,
      q: normalizedQ || undefined,
      limit: pageSize,
      signal: ac.signal,
    })
      .then((page) => {
        if (ac.signal.aborted || credentialOwner() !== owner || activeFilterRef.current !== filterKey) return;
        setState({
          filterKey,
          items: page.items,
          totalCount: page.total_count,
          nextCursor: page.next_cursor,
          loading: false,
          loadingMore: false,
          error: null,
          fallback404: false,
        });
      })
      .catch((err) => {
        if (ac.signal.aborted || isAbortLikeError(err) || credentialOwner() !== owner || activeFilterRef.current !== filterKey) {
          return;
        }
        if (isWorkspaceModuleUnavailableError(err)) {
          setState({
            filterKey,
            items: [],
            totalCount: null,
            nextCursor: undefined,
            loading: false,
            loadingMore: false,
            error: null,
            fallback404: true,
          });
          return;
        }
        setState((prev) => ({
          ...prev,
          filterKey,
          loading: false,
          loadingMore: false,
          error: err,
        }));
      });

    return () => ac.abort();
  }, [enabled, filterKey, status, normalizedDirection, repositoriesKey, normalizedQ, manager, owner, refreshKey, retryTick, pageSize]);

  const loadMore = useCallback(() => {
    const cur = stateRef.current;
    if (!enabled || cur.loading || cur.loadingMore || cur.fallback404 || !cur.nextCursor) return;

    const cursor = cur.nextCursor;
    const expectedFilter = activeFilterRef.current;
    const repoList = repositoriesKey ? repositoriesKey.split("\u0000") : undefined;

    loadMoreAbortRef.current?.abort();
    const ac = new AbortController();
    loadMoreAbortRef.current = ac;

    setState((prev) => ({ ...prev, loadingMore: true, error: null }));

    fetchWorkspaceHistory({
      manager,
      owner,
      status,
      direction: normalizedDirection || undefined,
      repositories: repoList,
      q: normalizedQ || undefined,
      limit: pageSize,
      cursor,
      signal: ac.signal,
    })
      .then((page) => {
        if (ac.signal.aborted || credentialOwner() !== owner || activeFilterRef.current !== expectedFilter) return;
        loadMoreAbortRef.current = null;
        setState((prev) => ({
          ...prev,
          items: mergeWorkspaceHistoryItems(prev.items, page.items),
          totalCount: page.total_count,
          nextCursor: page.next_cursor,
          loadingMore: false,
          error: null,
        }));
      })
      .catch((err) => {
        if (ac.signal.aborted || isAbortLikeError(err) || credentialOwner() !== owner || activeFilterRef.current !== expectedFilter) {
          return;
        }
        loadMoreAbortRef.current = null;
        setState((prev) => ({
          ...prev,
          loadingMore: false,
          error: err,
        }));
      });
  }, [enabled, status, normalizedDirection, repositoriesKey, normalizedQ, manager, owner, pageSize]);

  const retry = useCallback(() => {
    const cur = stateRef.current;
    if (cur.items.length > 0 && cur.nextCursor) {
      loadMore();
      return;
    }
    setRetryTick((n) => n + 1);
  }, [loadMore]);

  return {
    items: state.items,
    totalCount: state.totalCount,
    nextCursor: state.nextCursor,
    loading: state.loading,
    loadingMore: state.loadingMore,
    error: state.error,
    fallback404: state.fallback404,
    loadMore,
    retry,
  };
}
