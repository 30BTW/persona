import { useEffect, useMemo, useState } from "react";
import { api, errorText } from "../../lib/api";
import { sameManager, stampedHeaders } from "../../lib/manager-choice";
import { hubHas, useStore } from "../../lib/store";
import type { Todo } from "../../lib/todos";

const NO_ROWS: Todo[] = [];

/** Open a conversation's list through the manager's existing related to-do filter. */
export function useConversationTodos(conversation: string | undefined, manager: string, owner: string, all: Todo[], allLoaded: boolean) {
  const supported = useStore((s) => hubHas(s.features, "todo_related_conversation"));
  const key = JSON.stringify([owner, manager, conversation]);
  const [loaded, setLoaded] = useState<{ key: string; rows?: Todo[]; error: string | null }>();
  const [retryKey, setRetryKey] = useState(0);
  useEffect(() => {
    if (!conversation || !supported) return;
    const controller = new AbortController();
    void api<{ todos: Todo[] }>("/todos", {
      headers: stampedHeaders(manager),
      query: { related_conversation_id: conversation, fields: "list" },
      signal: controller.signal,
    }).then(
      ({ todos }) => {
        if (!controller.signal.aborted) setLoaded({ key, rows: todos ?? [], error: null });
      },
      (error: unknown) => {
        if (!controller.signal.aborted) setLoaded((prev) => ({ key, rows: prev?.key === key ? prev.rows : undefined, error: errorText(error) }));
      },
    );
    return () => controller.abort();
  }, [conversation, manager, supported, all, key, retryKey]);
  const legacy = useMemo(() => !conversation || supported ? NO_ROWS : all.filter((row) => sameManager(row.manager, manager) &&
    (row.origin === conversation || row.conversation_id === conversation || row.supervision?.supervisor === conversation)),
  [conversation, manager, supported, all]);
  const result = loaded?.key === key ? loaded : undefined;
  return {
    rows: supported ? result?.rows ?? NO_ROWS : legacy,
    loaded: supported ? Boolean(result) : allLoaded,
    error: result?.error ?? null,
    retry: () => setRetryKey((n) => n + 1),
  };
}
