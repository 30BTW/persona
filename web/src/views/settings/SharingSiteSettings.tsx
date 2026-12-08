// Settings › Hub › Sharing links (#26515): the address public share links open at. The owner of a single-owner hub sets
// it here (or from the Share dialog) in one step; the hub checks it and applies it at once, with no restart
// (server/internal/hub/sharing_site.go). Set in hub.json, or on a hub with more than one person, it is shown read-only
// with the reason.
import { useEffect, useId, useState } from "react";
import { t } from "../../i18n";
import { api, ApiError } from "../../lib/api";
import type { SharingSite } from "../../sharing/types";
import { Button, toast } from "../../ui/atoms";
import { Group, Row, settingsInputClass } from "./SettingsParts";
import { SettingsChapter } from "./SettingsToc";

const SITE_ERRORS = new Set(["site_invalid", "site_same_as_app", "site_conflict", "site_private_network", "site_config", "site_member_hub", "site_needs_admin"]);
const errorKey = (code: string) => `settings-hubsettings.sharing_${SITE_ERRORS.has(code) ? code : "site_failure"}`;

export function SharingSiteSettings() {
  const [site, setSite] = useState<SharingSite | null | undefined>(undefined);
  const [value, setValue] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const id = useId();
  useEffect(() => {
    let live = true;
    api<SharingSite>("/sharing/site").then((v) => {
      if (!live) return;
      // Only a hub that knows the route answers with its shape; anything else hides the chapter.
      const known = Boolean(v) && typeof v.can_edit === "boolean" && typeof v.origin === "string";
      setSite(known ? v : null);
      if (known) setValue(v.source === "settings" ? v.origin : "");
    }, () => { if (live) setSite(null); });
    return () => { live = false; };
  }, []);
  // An older hub without the route has nothing to show here, and no chapter in the table of contents.
  if (!site) return null;
  const save = async (origin: string) => {
    setBusy(true); setError("");
    try {
      const next = await api<SharingSite>("/sharing/site", { method: "PUT", json: { origin } });
      setSite(next); setValue(next.source === "settings" ? next.origin : "");
      toast(t(origin ? "settings-hubsettings.sharing_saved" : "settings-hubsettings.sharing_cleared"), "ok");
    } catch (e) {
      const code = e instanceof ApiError && typeof e.body.code === "string" ? e.body.code : "";
      setError(t(errorKey(code)));
    } finally { setBusy(false); }
  };
  const readOnly = !site.can_edit;
  const reason = site.reason === "config" ? "settings-hubsettings.sharing_from_config" : site.reason === "private_network" ? "settings-hubsettings.sharing_site_private_network"
    : site.reason === "member_hub" ? "settings-hubsettings.sharing_site_member_hub" : "settings-hubsettings.sharing_site_needs_admin";
  const changed = value.trim() !== (site.source === "settings" ? site.origin : "");
  return (
    <SettingsChapter id="hub-sharing" title={t("settings-toc.hub_sharing")}>
    <Group anchor="hub-sharing-site" footer={t(site.origin ? "settings-hubsettings.sharing_footer_change" : "settings-hubsettings.sharing_footer")}>
      {readOnly ? (
        <Row label={t("settings-hubsettings.sharing_address")} hint={t(reason)} wrapHint wrapValue>
          <span className="font-mono text-meta" data-settings-sharing-site>{site.origin || t("settings-hubsettings.sharing_not_set")}</span>
        </Row>
      ) : (
        <form className="flex flex-col gap-2 px-4 py-3" data-settings-sharing-site onSubmit={(e) => { e.preventDefault(); if (changed) void save(value); }}>
          <label htmlFor={id} className="text-meta text-ink">{t("settings-hubsettings.sharing_address")}</label>
          <p className="text-submeta text-ink-3">{t("settings-hubsettings.sharing_address_hint")}</p>
          <div className="flex flex-wrap gap-2">
            <input id={id} className={`${settingsInputClass} min-w-0 flex-1 basis-56 font-mono`} type="url" inputMode="url" autoComplete="off" spellCheck={false}
              placeholder="https://share.example.com" value={value} onChange={(e) => setValue(e.target.value)} disabled={busy}
              aria-invalid={Boolean(error) || undefined} aria-describedby={error ? `${id}-error` : undefined} />
            <Button type="submit" tone="primary" disabled={!changed || busy} busy={busy}>{t("settings-hubsettings.sharing_save")}</Button>
            {site.source === "settings" && site.origin && <Button onClick={() => void save("")} disabled={busy}>{t("settings-hubsettings.sharing_clear")}</Button>}
          </div>
          {error && <p id={`${id}-error`} role="alert" className="text-meta text-red">{error}</p>}
          {site.http && !error && <p className="text-meta text-orange">{t("settings-hubsettings.sharing_http_note")}</p>}
        </form>
      )}
    </Group>
    </SettingsChapter>
  );
}
