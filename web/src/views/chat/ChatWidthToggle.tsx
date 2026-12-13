// The chat header's reading-width toggle (ui/look.ts): one press cycles focus → comfort → wide. Its own chunk, like the
// header's other lazy controls, so the first screen does not carry its words; Settings › Appearance has the same choice.
import { useSyncExternalStore } from "react";
import { catalogSnapshot, subscribeCatalogs, t } from "../../i18n";
import { IconButton } from "../../ui/atoms";
import { CHAT_WIDTHS, CHAT_WIDTH_KEY, chatWidths, saveLook, subscribe, type ChatWidth } from "../../ui/look";

// Kept here rather than in ui/look-chat.ts: Settings owns that module, and a second lazy importer would let Rollup hoist
// it into the first-screen chunk.
const chatWidth = () => chatWidths()[0];

function setChatWidth(width: ChatWidth) {
  saveLook(CHAT_WIDTH_KEY, width === "comfort" ? null : width);
}

function cycleChatWidth() {
  setChatWidth(CHAT_WIDTHS[(CHAT_WIDTHS.indexOf(chatWidth()) + 1) % CHAT_WIDTHS.length]);
}

const useChatWidth = () => useSyncExternalStore(subscribe, chatWidth);

export function ChatWidthToggle() {
  // These words come with the rest of the catalog, after the first screen: draw again when it arrives.
  useSyncExternalStore(subscribeCatalogs, catalogSnapshot, catalogSnapshot);
  const width = useChatWidth();
  return (
    <>
      {/* ui-placement-ok: desktop-only local chat reading-width preference toggle */}
      <IconButton
        icon="columns"
        label={t("ui-look.chat_width_toggle", { width: t(`ui-look.chat_width_${width}`) })}
        onClick={() => cycleChatWidth()}
        active={width !== "comfort"}
        className="hidden lg:flex"
        testId="chat-width-toggle"
      />
    </>
  );
}
