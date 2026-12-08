import { Suspense, useState } from "react";
import { t } from "../../i18n";
import { lazyPage } from "../../lib/lazy-page";
import { PageBoundary } from "../PageBoundary";
import { Loading } from "../../ui/atoms";
import type { DelegationContext } from "./StandingAuthorizations";

const StandingAuthorizations = lazyPage(() => import("./StandingAuthorizations").then(m => m.StandingAuthorizations));

/** Read/revoke only: scopes are authored in the main conversation. Fetch only when opened. */
export function AgentCommunicationScopes({ manager, ...context }: DelegationContext & { manager: string }) {
  const [open, setOpen] = useState(false);
  return <details onToggle={event => setOpen(event.currentTarget.open)}>
    <summary className="min-h-11 cursor-pointer py-3 text-meta text-ink-2">{t("settings-outbound.agent_communication")}</summary>
    {open && <PageBoundary page="agent-communication"><Suspense fallback={<Loading />}>
      <StandingAuthorizations manager={manager} context={context} />
    </Suspense></PageBoundary>}
  </details>;
}
