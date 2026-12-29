import { useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import { api, credentialOwner, enc, errorText, onCredentialChange, subscribeCredentialOwner } from "../../lib/api";
import { machineDeployment } from "../../lib/machine-deploy";
import type { Manager } from "../../lib/managers";
import { getState, refresh } from "../../lib/store";
import type { Machine } from "../../lib/types";
import { Button, cx, toast } from "../../ui/atoms";
import { formatList, t } from "../../i18n";

// The card, detail and alert sheet share admission per (credential owner, machine) while a request is out.
const deployRequests = new Set<string>();
const deployListeners = new Set<() => void>();
const emitDeploy = () => deployListeners.forEach((listener) => listener());
const subscribeDeploy = (listener: () => void) => {
  deployListeners.add(listener);
  return () => {
    deployListeners.delete(listener);
  };
};
onCredentialChange(() => {
  if (deployRequests.size > 0) {
    deployRequests.clear();
    emitDeploy();
  }
});

/** The update action both the deployment strip and the node self-check use: the same request, the same capability checks. */
export function useDeploy(machine: Machine) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const scopeKey = `${owner}\0${machine.id}`;
  const pending = useSyncExternalStore(subscribeDeploy, () => deployRequests.has(scopeKey), () => false);
  // why the last request was refused (the alert sheet's stepper says it in place); "" when it went or none was made
  const [errorState, setErrorState] = useState<{ scope: string; text: string }>({ scope: scopeKey, text: "" });
  const error = errorState.scope === scopeKey ? errorState.text : "";
  const deployment = machineDeployment(machine);

  const mountedRef = useRef(true);
  const prevScopeRef = useRef(scopeKey);
  const scopeEpochRef = useRef(0);

  useLayoutEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  useLayoutEffect(() => {
    if (prevScopeRef.current !== scopeKey) {
      prevScopeRef.current = scopeKey;
      scopeEpochRef.current += 1;
    }
  }, [scopeKey]);

  const deploy = async () => {
    const reqOwner = credentialOwner();
    const reqMachineId = machine.id;
    const reqScope = `${reqOwner}\0${reqMachineId}`;
    if (reqOwner !== owner || prevScopeRef.current !== reqScope) return false;
    const current = getState().machines.find((m) => m.id === reqMachineId) ?? machine;
    if (deployRequests.has(reqScope) || !machineDeployment(current).canDeploy) return false;
    const reqEpoch = scopeEpochRef.current;
    deployRequests.add(reqScope);
    emitDeploy();
    setErrorState({ scope: reqScope, text: "" });
    const isLocalCurrent = () =>
      mountedRef.current &&
      prevScopeRef.current === reqScope &&
      scopeEpochRef.current === reqEpoch &&
      credentialOwner() === reqOwner;
    try {
      await api(`/machines/${enc(reqMachineId)}/deploy`, { method: "POST" });
      // Local unmount or switching to another machine on the same hub still reconciles the store via refresh().
      if (credentialOwner() !== reqOwner) return false;
      await refresh().catch(() => {});
      return true;
    } catch (e) {
      if (isLocalCurrent()) {
        const msg = errorText(e);
        setErrorState({ scope: reqScope, text: msg });
        toast(t("machines-machinedeploy.failed", { error: msg }), "error");
      }
      return false;
    } finally {
      if (deployRequests.delete(reqScope)) emitDeploy();
    }
  };
  return { deployment, pending, deploy, error };
}

/** The list and detail keep the same capability checks, stages and confirmation wording. */
/** `onDetails`: the Machines card's "Details", which opens the computer's alert sheet on the deployment. */
export function MachineDeploy({ machine, className, onDetails, hostedManagers }: { machine: Machine; className?: string; onDetails?: () => void; hostedManagers?: readonly Manager[] }) {
  const { deployment, pending, deploy } = useDeploy(machine);
  if (!deployment.visible) return null;
  const coLocatedNames = hostedManagers?.length && (deployment.supported || deployment.busy)
    ? formatList(hostedManagers.map((m) => m.name))
    : "";

  return (
    <div className={cx("mx-4 flex items-center gap-2 rounded-[8px] bg-orange-tint py-1.5 pl-2.5 pr-1.5 text-label text-orange", (deployment.busy || (machine.legacy_runners ?? 0) > 0) && "flex-wrap", className)}>
      <div className={cx("min-w-0 flex-1 break-words", (deployment.busy || (machine.legacy_runners ?? 0) > 0) && "basis-48")} role="status">
        {deployment.message && <p>{deployment.message}</p>}
        {coLocatedNames && (
          <p className="mt-0.5 text-submeta text-ink-2" data-testid="deploy-co-located-note">
            {t("machines-machinedeploy.co_located_note", { names: coLocatedNames })}
          </p>
        )}
        {deployment.error && <p>{deployment.error}</p>}
        {deployment.reason && !deployment.busy && <p>{deployment.reason}</p>}
      </div>
      {(onDetails || deployment.supported || deployment.busy) && (
        <div className="ml-auto flex items-center gap-2">
          {onDetails && (
            <Button tone="quiet" size="sm" onClick={onDetails} testId="deploy-details">
              {t("machines-machinedeploy.details")}
            </Button>
          )}
          {(deployment.supported || deployment.busy) && (
            <Button tone="secondary" icon="retry" busy={deployment.busy || pending} disabled={!deployment.canDeploy || pending} title={deployment.reason || undefined} onClick={() => void deploy()}>
              {pending && !deployment.busy ? t("machines-machinedeploy.requesting") : deployment.label}
            </Button>
          )}
        </div>
      )}
    </div>
  );
}
