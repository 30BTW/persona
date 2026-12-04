import { useCallback, useEffect, useRef, useState } from "react";
import { t } from "../../../i18n";
import { errorText } from "../../../lib/api";
import { deletedLine, deleteIMessageData, imessageStatus, setIMessageAI, type IMessageStatus } from "../../../lib/connectors";
import type { ScopedAssistantClient } from "../../../lib/scoped-assistant-api";

/** Shared by the Messages detail and extensions with a Messages connector. */
export function useIMessageSettings(client: ScopedAssistantClient, enabled: boolean, onChanged: () => void) {
  const [st, setSt] = useState<IMessageStatus | null>(null);
  const [busy, setBusy] = useState<"" | "ai" | "delete">("");
  const [confirm, setConfirm] = useState(false);
  const [deleted, setDeleted] = useState("");
  const [error, setError] = useState("");
  const reads = useRef(0);
  const load = useCallback((fresh = false) => {
    if (!enabled) return;
    const read = ++reads.current;
    void imessageStatus(client, fresh).then(
      (next) => { if (read === reads.current) setSt(next); },
      () => { if (read === reads.current) setSt(null); },
    );
  }, [client, enabled]);
  useEffect(() => {
    load();
    return () => { reads.current++; };
  }, [load]);

  const ai = enabled ? st?.ai : undefined;
  const canDelete = ai === false && !busy;

  const setAI = async (on: boolean) => {
    if (ai === undefined || busy) return;
    reads.current++;
    setBusy("ai");
    try {
      setSt(await setIMessageAI(on, client));
      setDeleted("");
      setError("");
      onChanged();
    } catch (e) {
      setError(t("settings-hubconnector.imessage_ai_failed", { error: errorText(e) }));
    } finally {
      setBusy("");
    }
  };
  const remove = async () => {
    if (!canDelete) return;
    setBusy("delete");
    try {
      setDeleted(deletedLine(await deleteIMessageData(client)));
      setError("");
      setConfirm(false);
      onChanged();
    } catch (e) {
      setError(t("settings-hubconnector.imessage_delete_failed", { error: errorText(e) }));
      setConfirm(false);
    } finally {
      setBusy("");
    }
  };

  return { ai, busy, deleted, error, confirm, canDelete, load,
    onAI: (on: boolean) => void setAI(on),
    onDelete: () => { if (canDelete) setConfirm(true); },
    onCancel: () => { if (busy !== "delete") setConfirm(false); },
    onConfirm: () => void remove(),
  };
}
