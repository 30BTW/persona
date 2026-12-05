// A sent message's leading `> ` block becomes a compact card that opens to the whole passage. A task quote
// includes its title and what the Agent said last. Pending quotes in the input use ComposerQuoteBars.
import { Suspense, useLayoutEffect, useRef, useState } from "react";
import { parseQuote, parseQuotes } from "../../lib/drafts";
import { plainMarkdown } from "../../lib/plain-markdown";
import { cx } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { MarkdownOnDemand } from "../../ui/MarkdownOnDemand";
import { lazyPage } from "../../lib/lazy-page";
import { t } from "../../i18n";

const SentQuoteComments = lazyPage(() => import("./SentQuoteComments").then((m) => m.SentQuoteComments));

/** A sent message's leading quote blocks (splitQuotes): the quote card, and one "N comments" chip where its comments
 *  begin, whose card shows each in full (SentCommentsChip). `mid`/`sid` let a file or code comment open its source again. */
export function QuoteStack({ blocks, mid, sid }: { blocks: readonly string[]; mid?: string; sid?: string }) {
  const quotes = parseQuotes(blocks);
  const commentQuotes = quotes.filter((q) => q.comment);
  const chipAt = quotes.findIndex((q) => q.comment);
  return (
    <>
      {quotes.map((q, i) => (q.comment ? i === chipAt && <Suspense key={i} fallback={null}><SentQuoteComments quotes={commentQuotes} mid={mid} sid={sid} /></Suspense> : <QuoteBlock key={i} text={blocks[i]} />))}
    </>
  );
}

/** A sent message's leading `> ` block, at the top of its bubble: three plain lines, a click opens the whole passage, as Markdown. */
export function QuoteBlock({ text: whole }: { text: string }) {
  const clampRef = useRef<HTMLSpanElement>(null);
  const [long, setLong] = useState(false);
  const [open, setOpen] = useState(false);
  // a task's quote: its title on a line of its own (the todo id is for the assistant), then the words under it
  const { text, task } = parseQuote(whole);
  const summary = plainMarkdown(text) || text;
  useLayoutEffect(() => {
    const el = clampRef.current;
    if (el && !open) setLong(el.scrollHeight > el.clientHeight + 1);
  }, [summary, open]);
  return (
    <div className="flex min-w-0 gap-2 rounded-[8px] bg-ink/[0.05] py-1.5 pr-2.5 pl-2 whitespace-normal" data-quote>
      <span aria-hidden className="w-[3px] shrink-0 self-stretch rounded-full bg-ink/20" />
      <div className="flex min-w-0 flex-1 flex-col items-start gap-0.5">
        {task && (
          <span className="flex max-w-full min-w-0 items-center gap-1 text-[12px] font-medium whitespace-nowrap text-ink-3" data-quote-task>
            <Icon name="check" size={12} className="shrink-0" />
            <span className="min-w-0 truncate">{t("chat-quote.task_title", { title: task.title })}</span>
          </span>
        )}
        {!text ? null : open ? (
          <div className="max-h-[320px] w-full overflow-y-auto text-ink-2 [overflow-wrap:anywhere]" data-scroll-box>
            <MarkdownOnDemand text={text} small compact />
          </div>
        ) : (
          // the words open on a click too; the button under them is the keyboard's way
          <span
            ref={clampRef}
            onClick={long ? () => setOpen(true) : undefined}
            className={cx(task ? "line-clamp-2" : "line-clamp-3", "text-[13px] leading-[1.55] text-ink-2 [overflow-wrap:anywhere]", long && "cursor-pointer")}
          >
            {summary}
          </span>
        )}
        {long && (
          <button
            type="button"
            onClick={() => setOpen((o) => !o)}
            aria-expanded={open}
            className="-ml-1 rounded-[6px] px-1 text-[12px] font-medium whitespace-nowrap text-ink-3 transition-colors hover:bg-hover-2 hover:text-ink-2"
          >
            {open ? t("chat-quote.collapse") : t("chat-quote.expand")}
          </button>
        )}
      </div>
    </div>
  );
}
