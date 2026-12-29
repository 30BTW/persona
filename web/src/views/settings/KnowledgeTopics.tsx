// Settings › Knowledge › Knowledge points (docs/assistant/knowledge.md "Knowledge points"): background curation
// always organizes durable knowledge into topics; this card links to the knowledge map that shows them.
import { t } from "../../i18n";
import { navigate } from "../../lib/router";
import { Icon } from "../../ui/icons";
import { Group } from "./SettingsParts";

/** Shown above the selection in Settings › Knowledge, inside its manager picker (KnowledgeSelection). */
export function KnowledgeTopicsSwitch(_props: { manager?: string }) {
  return (
    <Group title={t("settings-knowledge.topics_title")} anchor="knowledge-topics" footer={t("settings-knowledgetopics.footer")}>
      <button type="button" onClick={() => navigate({ name: "kb", kind: "map" })} className="flex w-full items-center justify-between px-4 py-3 text-left text-[13px] text-ink hover:bg-hover">
        <span>{t("settings-knowledgetopics.open_map")}</span>
        <Icon name="chevronRight" size={12} className="text-ink-3" />
      </button>
    </Group>
  );
}
