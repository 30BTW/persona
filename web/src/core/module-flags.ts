// The hub flag names of the module host (core/module-host.ts, "The hub flag rule"), in a file of their own so a module's
// descriptor can name its flag and preserve its literal id without importing the host: src/modules/standalone.ts,
// which main.tsx loads before App, reaches descriptors but must not reach the host (it says why). The host re-exports.
import type { ModuleDescriptor } from "./module-host";

/** The hello feature a hub that publishes module flags announces (the hub flag rule). */
export const MODULES_FEATURE = "modules";
/** The hello feature that says the hub serves module `id`: what its descriptor names as `feature`. */
export const moduleFeature = (id: string) => `module.${id}`;

/**
 * Define a module descriptor while preserving its literal `id` in the type: the returned type is the full
 * `ModuleDescriptor<Id>` (so optional fields stay visible on the manifest's union) and the manifest derives
 * `ModuleId` from the ids without a hand-written second list. The identity function adds no runtime behaviour.
 * It lives here (not in module-host) so a standalone-page descriptor can use it without pulling the host into
 * main.tsx's pre-App entry closure.
 */
export function defineModule<const Id extends string>(descriptor: ModuleDescriptor<Id>): ModuleDescriptor<Id> {
  return descriptor;
}
