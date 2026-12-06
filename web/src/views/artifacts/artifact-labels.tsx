import { t } from "../../i18n";
import type { ArtifactExpiryDays, ArtifactNetworkLevel, ArtifactWarning } from "../../lib/artifacts";
import { cx } from "../../ui/atoms";
import { Icon } from "../../ui/icons";

export function networkLabel(level: ArtifactNetworkLevel): string {
  switch (level) {
    case "offline":
      return t("artifacts.net_offline");
    case "open":
      return t("artifacts.net_open");
    default:
      return t("artifacts.net_standard");
  }
}

export function networkHint(level: ArtifactNetworkLevel): string {
  switch (level) {
    case "offline":
      return t("artifacts.net_offline_hint");
    case "open":
      return t("artifacts.net_open_hint");
    default:
      return t("artifacts.net_standard_hint");
  }
}

export function expiryChoiceLabel(days: ArtifactExpiryDays): string {
  switch (days) {
    case 1:
      return t("artifacts.expiry_1d");
    case 30:
      return t("artifacts.expiry_30d");
    case 0:
      return t("artifacts.expiry_long_term");
    default:
      return t("artifacts.expiry_7d");
  }
}

export function fallbackReasonLabel(reason: string): string {
  switch (reason) {
    case "conversation_changed":
      return t("artifacts.fallback_conversation_changed");
    case "network_widened":
      return t("artifacts.fallback_network_widened");
    case "downloads_enabled":
      return t("artifacts.fallback_downloads_enabled");
    case "secret_suspected":
      return t("artifacts.fallback_secret_suspected");
    case "auto_update_off":
      return t("artifacts.fallback_auto_update_off");
    default:
      return t("artifacts.fallback_generic");
  }
}

export function versionKindLabel(kind: string): string {
  switch (kind) {
    case "auto_update":
      return t("artifacts.version_by_auto_update");
    case "rollback":
      return t("artifacts.version_by_rollback");
    default:
      return t("artifacts.version_by_owner");
  }
}

export function NetworkBadge({ level }: { level: ArtifactNetworkLevel }) {
  const tone = level === "open"
    ? "bg-orange-tint text-orange"
    : level === "offline"
      ? "bg-field text-ink-2"
      : "bg-green-tint text-green";
  return (
    <span className={cx("inline-flex items-center gap-1 rounded-full px-2 py-0.5 text-submeta font-medium", tone)}>
      {level === "open" && <Icon name="shieldAlert" size={11} />}
      {networkLabel(level)}
    </span>
  );
}

export function DraftWarningsBox({ warnings }: { warnings: readonly ArtifactWarning[] }) {
  if (!warnings.length) return null;
  return (
    <div role="alert" className="rounded-control border border-orange/40 bg-orange-tint/40 px-3 py-2 text-xs text-ink">
      <div className="mb-1 flex items-center gap-1.5 font-semibold text-orange">
        <Icon name="shieldAlert" size={14} className="shrink-0" />
        <span>{t("artifacts.warnings_heading")}</span>
      </div>
      <ul className="flex flex-col gap-1 text-ink-2">
        {warnings.slice(0, 8).map((w, i) => (
          <li key={`${w.kind}:${w.file ?? ""}:${w.line ?? i}`} className="break-words">
            {w.kind === "secret_suspected" ? (
              <>
                <span>{t("artifacts.warning_secret_line", { file: w.file ?? "index.html", line: w.line ?? 0 })}</span>
                {w.snippet && <code className="ml-1.5 rounded bg-surface px-1 py-0.5 font-mono text-submeta text-ink">{w.snippet}</code>}
              </>
            ) : (
              <span>{w.file ? `${w.file}: ` : ""}{w.message ?? w.kind}</span>
            )}
          </li>
        ))}
      </ul>
    </div>
  );
}
