// The first message being written on the New Agent page, kept in this browser until it goes. A forward starts with an empty
// box: a draft left from before is not part of it. That draft stays kept, with what is typed for the forward after it,
// so neither is lost when the page is left, and it is what remains once the forward has gone. That goes for the words a
// hand-off came with too: some of its dialogs let the person type them.
import { useEffect, useRef, useState, useSyncExternalStore } from "react";
import { credentialOwner, getToken, onCredentialChange, subscribeCredentialOwner } from "../../lib/api";
import { BASE } from "../../lib/base";
import { storedCredentials } from "../../lib/compatibility";
import { credentialEpoch } from "../../lib/credential-epoch";
import { safeDraftRemove, safeDraftWrite } from "../../lib/drafts";
import { fingerprint } from "../../lib/feed-cache";
import { presetPrompt, type NewAgentPreset } from "../../lib/new-agent";

const subscribeAuthOwner = (listener: () => void) =>
  typeof window !== "undefined" && typeof window.addEventListener === "function"
    ? subscribeCredentialOwner(listener)
    : onCredentialChange(listener);

const KEY = "draft:new-agent";
/** Non-secret fingerprint of the credential that persisted `KEY`, kept outside `draft:` so draft eviction and unsent-work scans ignore it. */
const OWNER_KEY = "persona.newAgentDraftOwner";

function persistedDraftOwner(): string {
  const token = getToken();
  const epoch = credentialEpoch();
  const hub = (globalThis.location?.origin ?? "") + BASE;
  const deviceId = storedCredentials().tokenId;
  return fingerprint(JSON.stringify([hub, token, deviceId, epoch]));
}

function clearOwnerKey(): void {
  try {
    localStorage.removeItem(OWNER_KEY);
  } catch {
    // Storage may be unavailable; in-memory draft state still resets cleanly.
  }
}

function clearStaleStoredDraft(): void {
  try {
    const savedOwner = localStorage.getItem(OWNER_KEY);
    if (savedOwner === persistedDraftOwner()) return;
    safeDraftRemove(KEY);
    clearOwnerKey();
  } catch {
    // Storage may be unavailable; in-memory draft state still resets cleanly.
  }
}

const kept = (): string => {
  try {
    const savedOwner = localStorage.getItem(OWNER_KEY);
    // Fail closed when ownership is missing or belongs to another credential so an unowned or prior-account
    // draft cannot be disclosed or re-stamped under the active owner.
    if (savedOwner !== persistedDraftOwner()) return "";
    return localStorage.getItem(KEY) ?? "";
  } catch {
    return "";
  }
};

const keep = (text: string) => {
  if (text) {
    const currentOwner = persistedDraftOwner();
    safeDraftWrite(KEY, () => {
      // Clear any foreign owner marker before writing the payload so a quota failure cannot pair a prior
      // owner's marker with the new payload or stamp an older payload with the new owner.
      if (localStorage.getItem(OWNER_KEY) !== currentOwner) {
        localStorage.removeItem(OWNER_KEY);
      }
      localStorage.setItem(KEY, text);
      try {
        localStorage.setItem(OWNER_KEY, currentOwner);
      } catch (err) {
        try {
          localStorage.removeItem(KEY);
        } catch {
          // Storage blocked during rollback.
        }
        throw err;
      }
    });
  } else {
    safeDraftRemove(KEY);
    clearOwnerKey();
  }
};

/** Persists `draft:new-agent` stamped with the active credential owner, or clears both when empty. */
export function storeFirstMessageDraft(text: string): void {
  keep(text);
}

/** `draft` without `words` at its end: the same hand-off opened before and left there. They are in the box again. */
const without = (draft: string, words: string) => {
  const text = draft.trimEnd();
  return words && (text === words || text.endsWith(`\n\n${words}`)) ? text.slice(0, -words.length).trimEnd() : draft;
};

export function useFirstMessageDraft(preset: NewAgentPreset | null | undefined) {
  const owner = useSyncExternalStore(subscribeAuthOwner, credentialOwner, credentialOwner);
  const forwarded = Boolean(preset?.forwards?.length);
  /** The draft set aside while a forward is written; null: the box holds the draft itself. */
  const aside = useRef<string | null>(null);
  const [draftState, setDraftState] = useState<{ owner: string; prompt: string; persist: boolean }>(() => {
    const initial = kept();
    if (!forwarded) return { owner, prompt: initial, persist: true };
    aside.current = initial;
    return { owner, prompt: "", persist: true };
  });
  /** Counts every change (including credential switches), so a start knows whether the words it sent are still live. */
  const revision = useRef(0);
  const activeOwner = useRef(owner);

  const recoverOwnerDraft = (asAside: boolean) => {
    clearStaleStoredDraft();
    const saved = kept();
    aside.current = asAside ? saved : null;
    return saved;
  };

  const prompt = draftState.owner === owner ? draftState.prompt : "";

  useEffect(() => {
    if (activeOwner.current === owner) return;
    const forwarding = aside.current !== null;
    activeOwner.current = owner;
    revision.current++;
    const saved = recoverOwnerDraft(forwarding);
    setDraftState({ owner, prompt: forwarding ? "" : saved, persist: false });
  }, [owner]);

  useEffect(() => {
    if (draftState.owner !== owner || !draftState.persist) return;
    if (credentialOwner() !== owner) return;
    const before = aside.current;
    keep(before?.trim() ? [before.trimEnd(), draftState.prompt].filter((s) => s.trim()).join("\n\n") : draftState.prompt);
  }, [draftState, owner]);

  /** Fills the box for the page's next opening. */
  const open = (next: NewAgentPreset | null | undefined) => {
    if (credentialOwner() !== owner) return;
    if (activeOwner.current !== owner) {
      activeOwner.current = owner;
      recoverOwnerDraft(true);
    }
    if (next?.forwards?.length) {
      revision.current++;
      aside.current = without(kept(), next.prompt?.trim() ?? "");
      setDraftState({ owner, prompt: presetPrompt(next.prompt, ""), persist: true });
    } else if (aside.current !== null) {
      revision.current++;
      aside.current = null;
      setDraftState({ owner, prompt: presetPrompt(next?.prompt, kept()), persist: true });
    } else if (next?.prompt) {
      revision.current++;
      setDraftState((prev) => ({
        owner,
        prompt: presetPrompt(next.prompt, prev.owner === owner ? prev.prompt : ""),
        persist: true,
      }));
    }
  };
  const type = (text: string) => {
    if (credentialOwner() !== owner) return;
    if (activeOwner.current !== owner) {
      activeOwner.current = owner;
      recoverOwnerDraft(true);
    }
    revision.current++;
    setDraftState({ owner, prompt: text, persist: true });
  };
  /** The words of `sent` have gone. Kept at once: the new conversation can take the page away before the effect runs. */
  const clearSent = (sent: number) => {
    if (credentialOwner() !== owner || activeOwner.current !== owner) return;
    if (revision.current !== sent) return;
    keep(aside.current ?? "");
    setDraftState({ owner, prompt: "", persist: true });
  };
  return { prompt, revision, open, type, clearSent };
}
