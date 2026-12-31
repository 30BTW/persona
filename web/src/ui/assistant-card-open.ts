// Import this with the interactive renderer so card clicks stay synchronous, including opening a browser tab.
import { t } from "../i18n";
import { openTarget, type OpenTarget } from "../lib/assistant-card-actions";
import { openTask } from "../lib/handoff";
import { openLink } from "../lib/links";
import { openPanel } from "../lib/panel";
import { navigate } from "../lib/router";
import { toast } from "./atoms";

/** Opens what an open action names, inside the app; a target the web does not open says so, never the system.
 *  `manager`: the chat's the card is in (openLink). */
export function openTargetOf(target: string, manager?: string) {
  const to: OpenTarget | undefined = openTarget(target);
  switch (to?.kind) {
    case "web":
      openLink(to.url, undefined, manager);
      return;
    case "session":
      navigate({ name: "session", mid: to.mid, sid: to.sid });
      return;
    case "task":
      openTask(to.id, manager);
      return;
    case "kb":
      navigate({ name: "kb", kind: to.path[0], id: to.path.slice(1).join("/") || undefined });
      return;
    case "file":
      openPanel({ kind: "file", mid: to.mid, path: to.path });
      return;
    case "terminal":
      navigate({ name: "machine", mid: to.mid, subview: "terminal" });
      return;
    case "ext-terminal":
      navigate({ name: "ext-terminal", extension: to.extension, target: to.target });
      return;
    default:
      toast(t("ui-assistantcard.cannot_open"), "error");
  }
}
