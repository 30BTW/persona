import { t } from "../../i18n";
import { SUBBAR_ROW } from "../chat/conversation-subbar";

/** The automatic section notice under the conversation header: the same horizontal padding and hairline as the header. */
export function SectionNotice({ number }: { number: number }) {
  return (
    <div role="status" className={`${SUBBAR_ROW} flex-wrap justify-end gap-x-4`}>
      <span>{t("assistant-assistantchat.fresh_section_notice", { number })}</span>
    </div>
  );
}
