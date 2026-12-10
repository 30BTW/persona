import {
  isValidTierName,
  MAX_TIERS,
  MAX_TIER_DESCRIPTION,
  parseTier,
  trimOrUndefined,
  unicodeScalarCount
} from './ModelProfiles.ts';
import type { ModelProfileTier, ModelProfileTierCandidate } from './ModelProfiles.ts';

export const SUPERVISE_ROLE = 'supervise';
export const MAX_ROLE_CANDIDATES = 6;

const ROLE_PATH = '/api/v1/model-roles';
const MAX_DISPLAY_NAME = 80;
const MAX_PROMPT = 2000;

export type CollaborationRoleKind = 'worker' | 'system' | 'unknown';

export interface CollaborationRole extends ModelProfileTier {
  readonly id: string;
  readonly displayName: string;
  readonly kind: CollaborationRoleKind;
  readonly builtIn: boolean;
  readonly inherited: boolean;
  readonly prompt: string;
  readonly resolvedProviderId: string;
  readonly resolvedProvider: string;
  readonly resolvedModel: string;
  readonly resolvedEffort: string;
}

export interface CollaborationRoleCatalog {
  readonly revision: number;
  readonly roles: CollaborationRole[];
  readonly defaultRole?: string;
  // An empty string still announces support. Older hubs omit the field.
  readonly effectiveDefaultRole?: string;
}

export interface CollaborationRoleDraft {
  readonly handle: string;
  readonly displayName: string;
  readonly description: string;
  readonly prompt: string;
  readonly inherit: boolean;
  readonly candidates: ModelProfileTierCandidate[];
}

export interface CollaborationRoleInput {
  readonly revision: number;
  readonly previousId: string;
  readonly makeDefault?: boolean;
  readonly displayName: string;
  readonly description: string;
  readonly prompt: string;
  readonly inherit: boolean;
  readonly candidates: ModelProfileTierCandidate[];
}

export type CollaborationRoleTransport = (
  path: string, method: string, body?: Record<string, Object>, manager?: string
) => Promise<Record<string, Object>>;

function record(value: Object | undefined): Record<string, Object> | null {
  return value && typeof value === 'object' && !Array.isArray(value) ? value as Record<string, Object> : null;
}

function field(row: Record<string, Object> | null, key: string): string {
  const value = row?.[key];
  return typeof value === 'string' ? value : '';
}

export function parseCollaborationRoleCatalog(raw: Record<string, Object>): CollaborationRoleCatalog | null {
  const revision = raw['revision'];
  const rows = record(raw['roles']);
  if (typeof revision !== 'number' || !Number.isSafeInteger(revision) || revision < 0 || !rows) return null;
  const roles: CollaborationRole[] = [];
  for (const id of Object.keys(rows).sort()) {
    const row = record(rows[id]);
    if (!row || !isValidTierName(id)) continue;
    const tier = parseTier(row);
    const resolved = record(row['effective_resolved']);
    const builtIn = id === SUPERVISE_ROLE || row['built_in'] === true;
    const rawKind = row['role_kind'];
    // Older hubs identify the reserved role with built_in or its stable handle.
    const kind: CollaborationRoleKind = rawKind === undefined || rawKind === null
      ? (builtIn ? 'system' : 'worker')
      : rawKind === 'worker' ? 'worker' : rawKind === 'system' ? 'system' : 'unknown';
    roles.push({
      id: id,
      launcher: tier.launcher,
      model: tier.model,
      effort: tier.effort,
      speed: tier.speed,
      permission_mode: tier.permission_mode,
      candidate_policy: tier.candidate_policy,
      host: tier.host,
      description: tier.description,
      candidates: tier.candidates,
      aliases: tier.aliases,
      runtime: tier.runtime,
      channel: tier.channel,
      orchestrator: tier.orchestrator,
      displayName: field(row, 'display_name').trim(),
      kind: kind,
      builtIn: builtIn,
      inherited: row['inherited'] === true,
      prompt: field(row, 'prompt'),
      resolvedProviderId: field(resolved, 'provider'),
      resolvedProvider: field(resolved, 'provider_name'),
      resolvedModel: field(resolved, 'model_name') || field(resolved, 'model'),
      resolvedEffort: field(resolved, 'effort')
    });
  }
  const configured = raw['default_role'];
  const effective = raw['effective_default_role'];
  return {
    revision: revision,
    roles: roles.sort((a: CollaborationRole, b: CollaborationRole): number => Number(b.builtIn) - Number(a.builtIn)),
    defaultRole: typeof configured === 'string' && isValidTierName(configured) ? configured : undefined,
    effectiveDefaultRole: typeof effective === 'string' && (effective === '' || isValidTierName(effective))
      ? effective : undefined
  };
}

export function collaborationRoleDispatchSupported(
  labsEnabled: boolean, catalog: CollaborationRoleCatalog | null
): boolean {
  return labsEnabled && catalog?.effectiveDefaultRole !== undefined;
}

export function modelRoleSummary(role: CollaborationRole): string {
  return [role.resolvedProvider || role.launcher || role.runtime, role.resolvedModel || role.model]
    .filter((value: string | undefined): boolean => Boolean(value)).join(' · ');
}

export function canAddCollaborationRole(catalog: CollaborationRoleCatalog): boolean {
  return catalog.roles.filter((role: CollaborationRole): boolean => isDispatchRole(role)).length < MAX_TIERS;
}

export function isDispatchRole(role: CollaborationRole): boolean {
  return role.kind === 'worker' && role.id !== SUPERVISE_ROLE;
}

export function canDeleteCollaborationRole(role: CollaborationRole): boolean {
  return isDispatchRole(role) && !role.builtIn;
}

export function roleHandle(text: string): string {
  return text.trim().replace(/^@/, '');
}

export function collaborationRoleDraft(role?: CollaborationRole): CollaborationRoleDraft {
  const primary: ModelProfileTierCandidate = {
    launcher: role?.launcher || '',
    model: role?.model,
    effort: role?.effort,
    speed: role?.speed,
    permission_mode: role?.permission_mode,
    runtime: role?.runtime,
    channel: role?.channel,
    orchestrator: role?.orchestrator
  };
  return {
    handle: role?.id || '',
    displayName: role?.displayName || '',
    description: role?.description || '',
    prompt: role?.prompt || '',
    inherit: role?.inherited === true,
    candidates: role?.candidates?.length ? role.candidates.slice() : [primary]
  };
}

export function collaborationRoleProblem(
  draft: CollaborationRoleDraft, catalog: CollaborationRoleCatalog, previousId: string
): string {
  const id = roleHandle(draft.handle);
  if (!isValidTierName(id)) return 'collaboration_role_handle_invalid';
  const previous = catalog.roles.find((role: CollaborationRole): boolean => role.id === previousId);
  if (id !== previousId && (id === SUPERVISE_ROLE || (previous && !canDeleteCollaborationRole(previous)) ||
    catalog.roles.some((role: CollaborationRole): boolean => role.id === id || Boolean(role.aliases?.includes(id))))) {
    return 'collaboration_role_handle_taken';
  }
  if (!previousId && !canAddCollaborationRole(catalog)) return 'collaboration_role_limit';
  const displayName = draft.displayName.trim();
  if (unicodeScalarCount(displayName) > MAX_DISPLAY_NAME || /[\r\n\t\x00]/.test(displayName)) {
    return 'collaboration_role_display_name_invalid';
  }
  const description = draft.description.trim();
  if (unicodeScalarCount(description) > MAX_TIER_DESCRIPTION || /[\r\n\x00]/.test(description)) {
    return 'collaboration_role_description_invalid';
  }
  const prompt = draft.prompt.trim();
  if (unicodeScalarCount(prompt) > MAX_PROMPT || prompt.includes('\x00')) return 'collaboration_role_prompt_invalid';
  if (draft.inherit && id === SUPERVISE_ROLE) return '';
  if (!draft.candidates.length || draft.candidates.some((candidate: ModelProfileTierCandidate): boolean =>
    !candidate.launcher && !candidate.runtime && !candidate.channel)) return 'collaboration_role_choose_runtime';
  if (draft.candidates.length > MAX_ROLE_CANDIDATES) return 'collaboration_role_candidate_limit';
  return '';
}

function candidateBody(candidate: ModelProfileTierCandidate): Record<string, Object> {
  const body: Record<string, Object> = { launcher: candidate.launcher };
  const fields: string[] = ['model', 'effort', 'speed', 'permission_mode', 'runtime', 'channel'];
  const values: (string | undefined)[] = [
    trimOrUndefined(candidate.model), candidate.effort,
    candidate.speed === 'standard' ? undefined : candidate.speed,
    candidate.permission_mode, candidate.runtime, candidate.channel
  ];
  values.forEach((value: string | undefined, index: number): void => {
    if (value) body[fields[index]] = value;
  });
  if (candidate.orchestrator) body['orchestrator'] = candidate.orchestrator;
  return body;
}

function requireCatalog(raw: Record<string, Object>): CollaborationRoleCatalog {
  const catalog = parseCollaborationRoleCatalog(raw);
  if (!catalog) throw new Error('collaboration_role_invalid_response');
  return catalog;
}

export async function readCollaborationRoles(
  transport: CollaborationRoleTransport, manager: string
): Promise<CollaborationRoleCatalog> {
  return requireCatalog(await transport(ROLE_PATH, 'GET', undefined, manager));
}

export async function saveCollaborationRole(
  transport: CollaborationRoleTransport, manager: string, id: string, input: CollaborationRoleInput
): Promise<CollaborationRoleCatalog> {
  const inherited = id === SUPERVISE_ROLE && input.inherit;
  const primary = input.candidates[0];
  if (!inherited && !primary) throw new Error('collaboration_role_choose_runtime');
  const body: Record<string, Object> = inherited ? { launcher: '', inherit: true } : candidateBody(primary);
  body['revision'] = input.revision;
  if (id !== SUPERVISE_ROLE && input.makeDefault !== undefined) body['default'] = input.makeDefault;
  body['display_name'] = input.displayName.trim();
  body['description'] = input.description.trim();
  body['prompt'] = input.prompt.trim();
  if (input.previousId && input.previousId !== id) body['previous_id'] = input.previousId;
  if (!inherited && input.candidates.length > 1) {
    body['candidate_policy'] = 'ordered';
    body['candidates'] = input.candidates.map((candidate: ModelProfileTierCandidate): Record<string, Object> =>
      candidateBody(candidate));
  }
  return requireCatalog(await transport(ROLE_PATH + '/' + encodeURIComponent(id), 'PUT', body, manager));
}

export async function deleteCollaborationRole(
  transport: CollaborationRoleTransport, manager: string, id: string, revision: number
): Promise<CollaborationRoleCatalog> {
  if (id === SUPERVISE_ROLE) throw new Error('collaboration_role_builtin');
  const path = ROLE_PATH + '/' + encodeURIComponent(id) + '?revision=' + String(revision);
  return requireCatalog(await transport(path, 'DELETE', undefined, manager));
}
