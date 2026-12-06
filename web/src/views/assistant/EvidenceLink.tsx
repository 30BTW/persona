import type { TodoDecisionAsk } from "../../lib/todo-board-wire";
import { t } from "../../i18n";
import { BASE, stripBase } from "../../lib/base";
import { safeWebURL } from "../../lib/format";
import { hubLinkTarget } from "../../lib/links";
import { navigate, parse, type Route } from "../../lib/router";
import { cx } from "../../ui/atoms";
import { Icon, type IconName } from "../../ui/icons";

/** A validated, display-ready evidence link for a decision card (#14659). */
interface DecisionEvidenceLink {
  href: string;
  label: string;
  icon: IconName;
  external: boolean;
  route?: Route;
}

/** Validates and formats a decision ask's evidence URL: accepts only http(s) URLs, filters redundant self-links to
 *  the to-do's own /todos/<id> page, formats PR/MR/Issue references concisely, uses in-app navigation for same-origin
 *  Persona routes, and opens external URLs safely in a new tab. */
function evidenceLink(raw: string | undefined, todoId: string): DecisionEvidenceLink | undefined {
  const safe = safeWebURL(raw);
  if (!safe) return undefined;
  const parsed = new URL(safe);
  const target = hubLinkTarget(safe);
  const cleanPath = (target ? target.pathname : parsed.pathname).replace(/\/+$/, "");
  const stripped = stripBase(cleanPath).replace(/\/+$/, "");
  const selfEncoded = `/todos/${encodeURIComponent(todoId)}`;
  const selfRaw = `/todos/${todoId}`;
  if (!parsed.search && !parsed.hash && (cleanPath === selfEncoded || cleanPath === selfRaw || stripped === selfEncoded || stripped === selfRaw)) {
    return undefined;
  }
  const inApp = target ? parse(target.pathname || "/", target.search) : undefined;
  const route = inApp && inApp.name !== "not-found" ? inApp : undefined;
  const external = !route;

  let label: string;
  let icon: IconName = "link";
  const pr = /\/pull\/(\d+)(?:\/|$)/.exec(parsed.pathname);
  const mr = /\/(?:-\/)?merge_requests\/(\d+)(?:\/|$)/.exec(parsed.pathname);
  const issue = /\/(?:-\/)?issues\/(\d+)(?:\/|$)/.exec(parsed.pathname);
  if (pr) {
    label = `PR #${pr[1]}`;
    icon = "pullRequest";
  } else if (mr) {
    label = `MR !${mr[1]}`;
    icon = "pullRequest";
  } else if (issue) {
    label = `Issue #${issue[1]}`;
  } else {
    // never the host (#23243): it is long and says little; the address is the link's tooltip
    label = t("assistant-decisionrow.open_link");
  }
  return { href: target && route ? `${BASE}${target.path}` : parsed.href, label, icon, external, route };
}

export function EvidenceLink({ link, label, todoId, verification = false, chip }: { link?: string; label?: string; todoId: string; verification?: boolean; /** A capsule, as a decision card's meta line draws it (#23243), in the fill that stands out from what it sits on. */ chip?: "field" | "surface" }) {
  const evidence = evidenceLink(link, todoId);
  if (!evidence || (verification && evidence.route?.name === "session")) return null;
  evidence.label = label?.trim() || evidence.label;
  return (
    <div className={cx("flex min-w-0 items-center", chip && "max-w-full")}>
      <a
        data-decision-link={evidence.external ? "external" : "internal"}
        href={evidence.href}
        target={evidence.external ? "_blank" : undefined}
        rel={evidence.external ? "noopener noreferrer" : undefined}
        onClick={evidence.route ? (e) => {
          if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey || e.button !== 0) return;
          e.preventDefault();
          navigate(evidence.route!);
        } : undefined}
        title={evidence.href}
        aria-label={t("assistant-decisionrow.open_link_aria", { label: evidence.label })}
        className={cx(
          chip
            ? cx("touch-hit inline-flex min-w-0 max-w-full items-center gap-1 rounded-full px-2 py-0.5 text-label font-medium text-ink hover:bg-hover", chip === "field" ? "bg-field" : "bg-surface")
            : "touch-hit inline-flex min-w-0 max-w-full items-center gap-1.5 rounded-control text-label font-medium text-accent-ink hover:underline",
          label !== undefined && !chip && "min-h-11",
        )}
      >
        <Icon name={evidence.icon} size={12} className="shrink-0" />
        <span className="truncate">{evidence.label}</span>
        {evidence.external && <Icon name="external" size={11} className="shrink-0" />}
      </a>
    </div>
  );
}

/** Optional structured evidence, compatible with hubs that still send only `link`. */
export function EvidenceLinks({ ask, todoId, verification = false, chip }: {
  ask: Pick<TodoDecisionAsk, "link" | "links">; todoId: string; verification?: boolean; chip?: "field" | "surface";
}) {
  const links = ask.links;
  if (!Array.isArray(links) || links.length === 0) {
    return <EvidenceLink link={ask.link} todoId={todoId} verification={verification} chip={chip} />;
  }
  return <>{links.map((link, index) => (
    <EvidenceLink key={index} link={link.url} label={link.label} todoId={todoId} verification={verification} chip={chip} />
  ))}</>;
}
