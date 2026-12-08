import type { JsonObject } from './Domain';

export class ComposerIdentity {
  agent: string = '';
  model: string = '';
  brand: string = '';
  effort: string = '';
  speed: string = '';
}

function word(value: unknown): string {
  return typeof value === 'string' ? value.trim() : '';
}

function hasStringField(session: JsonObject | undefined, key: string): boolean {
  if (!session) return false;
  return Object.prototype.hasOwnProperty.call(session, key) && typeof (session as Record<string, Object>)[key] === 'string';
}

/**
 * Display precedence before the first transcript turn confirms `session.model` (#25815):
 * 1. transcript-reported `model`
 * 2. server-reported `requested_model` (where `""` authoritatively means launcher default)
 * 3. optimistic `displayModel` only when `requested_model` is absent (`undefined`)
 * 4. `undefined` when all are unknown (never substitutes catalog default).
 */
export function sessionDisplayModel(session: JsonObject | undefined, optimisticDisplayModel?: string): string | undefined {
  if (!session) {
    const cleanOptimistic = word(optimisticDisplayModel);
    return cleanOptimistic || undefined;
  }
  const reported = word((session as Record<string, Object>)['model']);
  if (reported) return reported;
  if (hasStringField(session, 'requested_model')) {
    return word((session as Record<string, Object>)['requested_model']);
  }
  const cleanOptimistic = word(optimisticDisplayModel);
  return cleanOptimistic || undefined;
}

/** Returns true when a pre-transcript model selection already matches `model` or `requested_model` (#25815). */
export function shouldSkipPreTranscriptModelPick(session: JsonObject | undefined, pickedModel: string): boolean {
  const picked = (pickedModel || '').trim().toLowerCase();
  if (!session || !picked) return false;
  const active = word((session as Record<string, Object>)['model']) || word((session as Record<string, Object>)['requested_model']);
  if (!active) return false;
  return active.toLowerCase() === picked;
}

export function sessionComposerIdentity(session: JsonObject | undefined, optimisticDisplayModel?: string): ComposerIdentity {
  const result = new ComposerIdentity();
  if (!session) return result;
  const agent = word(session.agent) || 'claude';
  const names: Record<string, string> = {codex:'Codex', claude:'Claude Code', gemini:'Gemini', opencode:'OpenCode', traex:'TRAE'};
  result.agent = word(session.agent_label) || names[agent] || agent;
  const resolvedModel = sessionDisplayModel(session, optimisticDisplayModel);
  result.model = resolvedModel !== undefined ? resolvedModel : '';
  result.brand = agent;
  result.effort = word(session.effort);
  const tier = word(session.service_tier).toLowerCase();
  if (!tier || tier === 'default' || tier === 'standard') return result;
  if (['priority', 'fast', 'ultrafast'].includes(tier)) result.speed = 'fast';
  else {
    const advertised = Array.isArray(session.service_tiers) ? session.service_tiers.find(row =>
      !!row && typeof row === 'object' && !Array.isArray(row) && (row as JsonObject).id === tier) : undefined;
    const label = word((advertised as JsonObject | undefined)?.name);
    result.speed = /^[\x20-\x7E]+$/.test(label) ? label : tier;
  }
  return result;
}
