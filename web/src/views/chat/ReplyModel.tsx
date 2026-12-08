// The model that wrote a reply, under it (#26534, docs/web/web.md "Model names", docs/design/DESIGN_SYSTEM.md "Reply
// model label"): its name for people, quiet; "Switched to …" on the first reply after a switch of the model, in place of
// a message the owner never typed; and, when the model that answered is not the one picked (a fallback, a re-route, a
// swap), said plainly in the warning colour: "Answered by X (you picked Y)", never silent. A click or tap opens the
// detail (ReplyModelDetail, loaded then): the name the provider reported, exactly as it came, with a copy button.
import { lazy, Suspense, useCallback, useRef, useState } from "react";
import { t } from "../../i18n";
import { replyModelName, type ReplyModel } from "../../lib/model-change";
import { cx } from "../../ui/atoms";
import { Icon } from "../../ui/icons";

const ReplyModelDetail = lazy(() => import("./ReplyModelDetail"));

/** What the label says: the answering model's name, the switch it followed, or that it was not the model picked. */
export function replyModelText(model: ReplyModel): string {
  const answered = replyModelName(model.answered);
  if (model.off && model.picked) return t("chat-lines.reply_off", { answered, picked: replyModelName(model.picked) });
  if (model.switched) return t("chat-lines.reply_switched", { model: replyModelName(model.switched) });
  return answered;
}

export function ReplyModelLabel({ model }: { model: ReplyModel }) {
  const [open, setOpen] = useState(false);
  const anchor = useRef<HTMLButtonElement>(null);
  const close = useCallback(() => setOpen(false), []);
  const text = replyModelText(model);
  const detail = open && (
    <Suspense fallback={null}>
      <ReplyModelDetail anchor={anchor} model={model} onClose={close} />
    </Suspense>
  );
  if (model.off) {
    // a swap is never quiet: a note in the warning colour that may take two lines on a phone, its details a button
    return (
      <div role="note" data-reply-model="off" className="flex w-fit max-w-full min-w-0 items-start gap-1.5 rounded-control bg-orange-tint px-2.5 py-1.5 text-label leading-[1.45] text-orange">
        <Icon name="warning" size={13} stroke={2} className="mt-px shrink-0" />
        <span className="min-w-0">{text}</span>
        <button
          ref={anchor}
          type="button"
          aria-haspopup="dialog"
          aria-expanded={open}
          onClick={() => setOpen((v) => !v)}
          className="touch-hit ml-1 shrink-0 font-medium whitespace-nowrap underline-offset-2 hover:underline"
        >
          {t("chat-lines.reply_model_details")}
        </button>
        {detail}
      </div>
    );
  }
  return (
    <div data-reply-model={model.switched ? "switched" : ""} className="flex min-w-0">
      <button
        ref={anchor}
        type="button"
        aria-haspopup="dialog"
        aria-expanded={open}
        aria-label={t("chat-lines.reply_model_aria", { model: text })}
        title={model.answered}
        onClick={() => setOpen((v) => !v)}
        className={cx(
          "touch-hit -mx-1 inline-flex max-w-full min-w-0 items-center gap-1 rounded-chip px-1 text-submeta whitespace-nowrap text-ink-3 transition-colors duration-150 hover:bg-hover hover:text-ink-2",
          open && "bg-hover text-ink-2",
        )}
      >
        <Icon name={model.switched ? "arrowLeftRight" : "spark"} size={12} className="shrink-0" />
        <span className="min-w-0 truncate">{text}</span>
      </button>
      {detail}
    </div>
  );
}
