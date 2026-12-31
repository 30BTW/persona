import { useEffect, useState } from "react";
import { t } from "../../i18n";
import { navigate } from "../../lib/router";
import { Button, IconButton } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { useInboxSourceIssues } from "./source-health";

export interface InboxSourceIssue {
  href: string;
  name: string;
}

export function InboxSourceBanner({ onVisible }: { onVisible?: (visible: boolean) => void } = {}) {
  const issues = useInboxSourceIssues();
  const [dismissed, setDismissed] = useState<Set<string>>(() => new Set());
  useEffect(() => {
    setDismissed((previous) => {
      const active = new Set(issues.map(({ href }) => href).filter((href) => previous.has(href)));
      return previous.size === active.size ? previous : active;
    });
  }, [issues]);
  const issue = issues.find(({ href }) => !dismissed.has(href));
  const visible = Boolean(issue);
  useEffect(() => {
    onVisible?.(visible);
    return () => onVisible?.(false);
  }, [visible, onVisible]);
  if (!issue) return null;
  const message = t("inbox-inbox.source_problem", { name: issue.name || t("subscriptions.title_sources") });
  return (
    <div className="shrink-0 px-3 pt-2 sm:px-4" data-inbox-source-banner>
      <div className="flex items-center gap-2 rounded-card bg-orange-tint px-2.5 py-2">
        <Icon name="alertCircle" className="size-3.5 shrink-0 text-orange" />
        <p role="status" title={message} className="min-w-0 flex-1 truncate text-label font-medium text-ink">{message}</p>
        <Button tone="secondary" size="sm" className="touch-hit" onClick={() => navigate(issue.href)}>
          {t("inbox-inbox.reconnect_source")}
        </Button>
        <IconButton icon="x" label={t("inbox-inbox.dismiss_source_problem")} onClick={() => setDismissed(new Set(issues.map(({ href }) => href)))} />
      </div>
    </div>
  );
}
