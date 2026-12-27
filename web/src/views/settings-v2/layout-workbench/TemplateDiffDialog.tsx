import { useEffect, useRef, useState } from "react";
import { t } from "../../../i18n";
import { fetchWebTemplates } from "../../../lib/ui-placements-plan";
import type { UIPlacementScope } from "../../../lib/ui-placements-wire";
import { Icon } from "../../../ui/icons";
import { useModalBackground } from "../../../ui/modal-background";
import { useEscapeClose, useModalFocus } from "../../../ui/overlay";
import { templateDiff, type TemplateDiffGroup } from "./template-diff";
import { scopeLabelFor } from "./useWorkbenchNavigation";

/** Mounted into document.body by InterfaceLayoutPage: the settings page keeps a transform, which would centre this on the
 *  whole page, off screen. */
export function TemplateDiffDialog({ scope, onClose }: { scope: UIPlacementScope; onClose: () => void }) {
  const [groups, setGroups] = useState<TemplateDiffGroup[] | "failed" | null>(null);
  const [attempt, setAttempt] = useState(0);
  const dialog = useRef<HTMLDivElement>(null);
  const backdrop = useRef<HTMLDivElement>(null);
  useEscapeClose(true, onClose);
  useModalFocus(dialog);
  useModalBackground(backdrop, dialog);

  useEffect(() => {
    const controller = new AbortController();
    fetchWebTemplates(controller.signal).then(
      ({ standard, compact }) => { if (!controller.signal.aborted) setGroups(templateDiff(standard, compact, scope)); },
      () => { if (!controller.signal.aborted) setGroups("failed"); },
    );
    return () => controller.abort();
  }, [attempt, scope]);

  return (
    <div
      ref={backdrop}
      className="uil-copy-dialog-backdrop"
      data-testid="uil-template-diff-backdrop"
      onClick={(e) => { if (e.target === e.currentTarget) onClose(); }}
    >
      <div
        ref={dialog}
        className="uil-copy-dialog uil-template-diff outline-none"
        role="dialog"
        aria-modal="true"
        tabIndex={-1}
        data-testid="uil-template-diff"
        aria-label={t("settings-ui-layout.template_diff_title")}
      >
        <div className="uil-pop-header">
          <div className="uil-pop-title-group">
            <h3 className="uil-pop-title">{t("settings-ui-layout.template_diff_title")}</h3>
            <span className="uil-pop-scope-pill">{scopeLabelFor(scope)}</span>
          </div>
          <button type="button" className="uil-float-close" aria-label={t("settings-ui-layout.popover_close")} onClick={onClose}>
            <Icon name="x" size={12} stroke={2.1} />
          </button>
        </div>
        {groups === null || groups === "failed" ? (
          <div className="uil-copy-dialog-body" role="status">
            <span>{t(groups ? "settings-ui-layout.template_diff_failed" : "settings-ui-layout.plan_loading")}</span>
            {groups && (
              <button type="button" className="uil-subtle-btn" onClick={() => { setGroups(null); setAttempt((n) => n + 1); }}>
                {t("settings-ui-layout.plan_retry_btn")}
              </button>
            )}
          </div>
        ) : (
          <div className="uil-template-diff-scroll" tabIndex={0}>
            <table>
              <thead>
                <tr>
                  <th scope="col">{t("settings-ui-layout.template_diff_control")}</th>
                  <th scope="col">{t("settings-ui-layout.template_standard")}</th>
                  <th scope="col">{t("settings-ui-layout.template_compact")}</th>
                </tr>
              </thead>
              {groups.map(({ region, rows }) => (
                <tbody key={region.id} data-template-diff-region={region.id}>
                  <tr className="uil-template-diff-region"><th colSpan={3} scope="rowgroup">{t(region.titleKey)}</th></tr>
                  {rows.map((row) => (
                    <tr key={row.key} data-template-diff-row={row.key}>
                      <td>{row.name}</td>
                      <td>{row.standard}</td>
                      <td data-diff="true">{row.compact}</td>
                    </tr>
                  ))}
                </tbody>
              ))}
            </table>
          </div>
        )}
      </div>
    </div>
  );
}
