import { useEffect, useId, useRef, useState } from "react";
import { formatDate, formatNumber, t } from "../../i18n";
import { bytes } from "../../lib/format";
import { Button, toast } from "../../ui/atoms";
import { errorText, reconnectExtension } from "../api";
import { useAdminExtensionAssistant } from "../extension-scope";
import type { AdminExtension, ExtensionPreview, StorageOffer } from "../types";

export function useStorageChoices(preview: ExtensionPreview | null) {
  const [answers, setAnswers] = useState<Record<string, string>>({});
  const offered = preview ? [preview, ...(preview.bundle ?? [])].filter((p) => p.reconnect) : [];
  const choices = Object.fromEntries(offered.map((p) => [p.preview_id, answers[p.preview_id]]));
  const missing = offered.some((p) => !choices[p.preview_id]);
  const select = (id: string, choice: string) => setAnswers((old) => ({ ...old, [id]: choice }));
  return { choices, missing, select, required: offered.length > 0 };
}

export function StorageOptions({ offer, selected, onSelect }: {
  offer: StorageOffer;
  selected?: string;
  onSelect: (id: string) => void;
}) {
  const group = useId();
  const option = (id: string, label: string, note?: string) => (
    <label key={id} className="flex cursor-pointer items-start gap-2.5 rounded-control bg-inset px-3 py-2.5 shadow-hairline has-checked:bg-accent-tint">
      <input type="radio" className="mt-0.5 size-3.5 shrink-0 accent-[var(--accent)]" name={group} value={id} checked={id === selected} onChange={() => onSelect(id)} />
      <span className="min-w-0 text-label leading-relaxed text-ink">
        {label}
        {note && <span className="mt-0.5 block text-submeta text-ink-2">{note}</span>}
      </span>
    </label>
  );
  return (
    <fieldset className="grid min-w-0 gap-2">
      <legend className="mb-2 text-tree-row font-medium text-ink">{t("admin-pages-extensions.reconnect_title")}</legend>
      {offer.items.map((item) => option(item.request_id!, t("admin-pages-extensions.reconnect_copy", {
        date: formatDate(item.retired_at, { dateStyle: "medium", timeStyle: "medium" }), size: item.records ? t("admin-pages-extensions.reconnect_size", { rows: formatNumber(item.records), size: bytes(item.bytes) }) : bytes(item.bytes),
      }), item.managed_keys ? t("admin-pages-extensions.reconnect_keys") : undefined))}
      {offer.empty_request_id && option(offer.empty_request_id, t("admin-pages-extensions.reconnect_empty"), t("admin-pages-extensions.reconnect_empty_hint"))}
    </fieldset>
  );
}

export function ReconnectExisting({ extension, offer, onChanged }: {
  extension: AdminExtension;
  offer: StorageOffer;
  onChanged: (updated: AdminExtension) => void;
}) {
  const assistantId = useAdminExtensionAssistant();
  const [selected, select] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const mounted = useRef(true);
  useEffect(() => {
    mounted.current = true;
    return () => { mounted.current = false; };
  }, []);
  if (offer.occupied) return <p className="rounded-control bg-inset px-3 py-2 text-label leading-relaxed text-ink-2">{t("admin-pages-extensions.reconnect_occupied")}</p>;
  const item = offer.items.find((i) => i.request_id === selected);
  const reconnect = async () => {
    if (!item || busy) return;
    setBusy(true);
    setError("");
    try {
      await reconnectExtension(extension.id, item.source, selected, assistantId);
      if (!mounted.current) return;
      onChanged({ ...extension, reconnect: undefined });
      toast(t("admin-pages-extensions.reconnect_done"), "ok");
    } catch (e) {
      setError(errorText(e));
      setBusy(false);
    }
  };
  return (
    <fieldset disabled={busy} className="grid min-w-0 gap-2">
      <StorageOptions offer={offer} selected={selected} onSelect={select} />
      {error && <p role="alert" className="text-label text-red">{error}</p>}
      <div className="flex flex-wrap justify-end gap-2">
        {selected && <Button tone="quiet" onClick={() => { select(""); setError(""); }}>{t("admin-parts.cancel")}</Button>}
        <Button tone="primary" disabled={!item} busy={busy} onClick={() => void reconnect()}>{t("admin-pages-extensions.reconnect_action")}</Button>
      </div>
    </fieldset>
  );
}
