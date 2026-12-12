// The topic tree Labs switch's storage (lib/labs-kb-topic-tree.ts): topics under their parent topics on the knowledge
// map, subtopics at any depth on a topic page. This browser only (localStorage), off by default, like the sidebar's
// keep-place lab. Kept out of lib/labs.ts, which the first screen loads: only the knowledge views and Settings › Labs
// read it.
export const KB_TOPIC_TREE_KEY = "persona.labs.kb_topic_tree";

const kbTopicTreeListeners = new Set<() => void>();

/** Whether the topic tree is on in this browser; an unreadable store reads as off. */
export function kbTopicTree(): boolean {
  try {
    return localStorage.getItem(KB_TOPIC_TREE_KEY) === "1";
  } catch {
    return false;
  }
}

export function writeKbTopicTree(on: boolean): boolean {
  const raw = on ? "1" : null;
  try {
    if (raw === null) localStorage.removeItem(KB_TOPIC_TREE_KEY);
    else localStorage.setItem(KB_TOPIC_TREE_KEY, raw);
    if (localStorage.getItem(KB_TOPIC_TREE_KEY) !== raw) return false;
  } catch {
    return false;
  }
  kbTopicTreeListeners.forEach((l) => l());
  return true;
}

export function subscribeKbTopicTree(l: () => void): () => void {
  kbTopicTreeListeners.add(l);
  const storage = (e: StorageEvent) => {
    if (e.key === null || e.key === KB_TOPIC_TREE_KEY) l();
  };
  window.addEventListener("storage", storage);
  return () => {
    kbTopicTreeListeners.delete(l);
    window.removeEventListener("storage", storage);
  };
}
