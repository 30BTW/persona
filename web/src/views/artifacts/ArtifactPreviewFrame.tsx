import { isSafePreviewUrl, previewSandbox } from "../../lib/artifacts";
import { t } from "../../i18n";
import { Button, cx } from "../../ui/atoms";
import { Icon } from "../../ui/icons";

export function ArtifactPreviewFrame({
  previewUrl,
  title,
  allowDownloads,
  heightClass = "h-72",
}: {
  previewUrl: string;
  title: string;
  allowDownloads: boolean;
  heightClass?: string;
}) {
  const safe = isSafePreviewUrl(previewUrl);
  if (!safe) {
    return (
      <div
        role="alert"
        className="flex items-start gap-2 rounded-control border border-line bg-inset px-3 py-2.5 text-xs text-ink-2"
      >
        <Icon name="shieldAlert" size={15} className="mt-0.5 shrink-0 text-red" />
        <span className="min-w-0 break-words">
          {previewUrl ? t("artifacts.preview_unsafe_origin") : t("artifacts.preview_unavailable")}
        </span>
      </div>
    );
  }

  return (
    <div className="flex flex-col overflow-hidden rounded-control border border-line bg-inset">
      <div className="flex items-center justify-between gap-2 border-b border-line bg-surface px-2.5 py-1.5 text-label text-ink-2">
        <span className="flex min-w-0 items-center gap-1.5 truncate">
          <Icon name="shield" size={13} className="shrink-0 text-ink-3" />
          <span className="truncate">{t("artifacts.preview_isolated_hint")}</span>
        </span>
        <Button size="sm" tone="quiet" icon="external" href={previewUrl} className="shrink-0">
          {t("artifacts.open_preview")}
        </Button>
      </div>
      <iframe
        data-artifact-preview-frame=""
        src={previewUrl}
        title={t("artifacts.preview_frame_title", { title })}
        sandbox={previewSandbox(allowDownloads)}
        referrerPolicy="no-referrer"
        className={cx("w-full border-0 bg-white", heightClass)}
      />
    </div>
  );
}
