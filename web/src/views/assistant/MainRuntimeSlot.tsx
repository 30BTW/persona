import { lazy, Suspense } from "react";
import { useStore } from "../../lib/store";

// Keep the execution query and tooltip out of the shared startup bundle.
const Badge = lazy(() => import("./MainRuntimeBadge").then((m) => ({ default: m.MainRuntimeBadge })));
const RotationNotice = lazy(() => import("./MainRotationNotice").then((m) => ({ default: m.MainRotationNotice })));

export function MainRuntimeSlot(props: { sid?: string; starting?: boolean }) {
  return <Suspense fallback={null}><Badge {...props} /></Suspense>;
}

export function MainRotationSlot(props: { sid?: string; manager?: string }) {
  const rotated = useStore((s) => Boolean(s.assistant?.main_rotated_from));
  return rotated ? <Suspense fallback={null}><RotationNotice {...props} /></Suspense> : null;
}
