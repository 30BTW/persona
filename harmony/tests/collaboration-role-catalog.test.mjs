import { readFileSync } from 'node:fs';
import test from 'node:test';
import assert from 'node:assert/strict';
import {
  canAddCollaborationRole,
  canDeleteCollaborationRole,
  collaborationRoleDraft,
  collaborationRoleProblem,
  deleteCollaborationRole,
  modelRoleSummary,
  parseCollaborationRoleCatalog,
  readCollaborationRoles,
  roleHandle,
  saveCollaborationRole
} from '../entry/src/main/ets/core/CollaborationRoles.ts';

function rawCatalog(customCount = 1) {
  const roles = {
    supervise: {
      display_name: 'Supervision',
      inherited: true,
      launcher: 'shared',
      effective_resolved: { provider_name: 'Shared runner', model_name: 'Daily model' }
    }
  };
  for (let i = 0; i < customCount; i++) {
    roles['review-' + i] = { launcher: 'shared', description: 'Review drafts' };
  }
  return { revision: 42, roles };
}

test('the catalog reserves @supervise separately from 12 custom roles', () => {
  const belowLimit = parseCollaborationRoleCatalog(rawCatalog(11));
  const atLimit = parseCollaborationRoleCatalog(rawCatalog(12));
  assert.equal(atLimit.roles.length, 13);
  assert.equal(atLimit.roles[0].id, 'supervise');
  assert.equal(atLimit.roles[0].inherited, true);
  assert.equal(canDeleteCollaborationRole(atLimit.roles[0]), false);
  assert.equal(canDeleteCollaborationRole(atLimit.roles[1]), true);
  assert.equal(canAddCollaborationRole(belowLimit), true);
  assert.equal(canAddCollaborationRole(atLimit), false);
  const draft = { ...collaborationRoleDraft(), handle: '@new-role', candidates: [{ launcher: 'shared' }] };
  assert.equal(roleHandle(' @new-role '), 'new-role');
  assert.equal(collaborationRoleProblem(draft, belowLimit, ''), '');
  assert.equal(collaborationRoleProblem(draft, atLimit, ''), 'collaboration_role_limit');
  assert.equal(collaborationRoleProblem(draft, atLimit, 'review-0'), '');
  assert.equal(collaborationRoleProblem(draft, belowLimit, 'supervise'), 'collaboration_role_handle_taken');
  assert.equal(collaborationRoleProblem({ ...draft, handle: 'supervise' }, belowLimit, ''), 'collaboration_role_handle_taken');
});

test('catalog decode preserves execution fields, candidate order, and useful fallback copy', () => {
  const raw = rawCatalog();
  raw.roles['review-0'] = {
    launcher: 'shared',
    model: 'portable',
    prompt: 'Check each claim.',
    candidates: [
      { launcher: 'shared', model: 'portable', effort: 'high', runtime: 'local', channel: 'general' },
      { launcher: 'other', model: 'general', speed: 'fast' }
    ]
  };
  const catalog = parseCollaborationRoleCatalog(raw);
  assert.equal(catalog.revision, 42);
  assert.equal(modelRoleSummary(catalog.roles[0]), 'Shared runner · Daily model');
  assert.equal(modelRoleSummary(catalog.roles[1]), 'shared · portable');
  const draft = collaborationRoleDraft(catalog.roles[1]);
  assert.equal(draft.prompt, 'Check each claim.');
  assert.deepEqual(draft.candidates.map(item => item.launcher), ['shared', 'other']);
  assert.equal(draft.candidates[0].runtime, 'local');
  assert.equal(draft.candidates[0].channel, 'general');
  assert.equal(draft.candidates[1].speed, 'fast');
  assert.equal(parseCollaborationRoleCatalog({ roles: raw.roles }), null);
  assert.equal(parseCollaborationRoleCatalog({ revision: 1, roles: [] }), null);
});

test('role API uses the selected assistant and revision for create, rename, inheritance and delete', async () => {
  const requests = [];
  const transport = async (...request) => { requests.push(request); return rawCatalog(); };
  const manager = 'assistant-two';
  const input = {
    revision: 42,
    previousId: '',
    displayName: ' Review ',
    description: ' Review drafts ',
    prompt: ' Check each claim. ',
    inherit: false,
    candidates: [
      { launcher: 'shared', model: ' portable ', effort: 'high', speed: 'standard', permission_mode: 'plan' },
      { launcher: 'backup', runtime: 'local', channel: 'general', speed: 'fast' }
    ]
  };
  const catalog = await readCollaborationRoles(transport, manager);
  assert.equal(catalog.revision, 42);
  await saveCollaborationRole(transport, manager, 'review-new', input);
  await saveCollaborationRole(transport, manager, 'review-next', { ...input, previousId: 'review-new' });
  await saveCollaborationRole(transport, manager, 'supervise', { ...input, previousId: 'supervise', inherit: true });
  await deleteCollaborationRole(transport, manager, 'review-next', 42);
  await assert.rejects(deleteCollaborationRole(transport, manager, 'supervise', 42), /collaboration_role_builtin/);
  assert.deepEqual(requests, [
    ['/api/v1/model-roles', 'GET', undefined, manager],
    ['/api/v1/model-roles/review-new', 'PUT', {
      launcher: 'shared', model: 'portable', effort: 'high', permission_mode: 'plan', revision: 42,
      display_name: 'Review', description: 'Review drafts', prompt: 'Check each claim.',
      candidates: [
        { launcher: 'shared', model: 'portable', effort: 'high', permission_mode: 'plan' },
        { launcher: 'backup', speed: 'fast', runtime: 'local', channel: 'general' }
      ]
    }, manager],
    ['/api/v1/model-roles/review-next', 'PUT', {
      launcher: 'shared', model: 'portable', effort: 'high', permission_mode: 'plan', revision: 42,
      display_name: 'Review', description: 'Review drafts', prompt: 'Check each claim.', previous_id: 'review-new',
      candidates: [
        { launcher: 'shared', model: 'portable', effort: 'high', permission_mode: 'plan' },
        { launcher: 'backup', speed: 'fast', runtime: 'local', channel: 'general' }
      ]
    }, manager],
    ['/api/v1/model-roles/supervise', 'PUT', {
      launcher: '', inherit: true, revision: 42, display_name: 'Review',
      description: 'Review drafts', prompt: 'Check each claim.'
    }, manager],
    ['/api/v1/model-roles/review-next?revision=42', 'DELETE', undefined, manager]
  ]);
});

test('the enabled card stays within the Models destination between daily models and profiles', () => {
  const settings = readFileSync(new URL('../entry/src/main/ets/components/SettingsPage.ets', import.meta.url), 'utf8');
  const catalogPage = settings.slice(settings.indexOf('@Builder modelCatalogPage()'), settings.indexOf('@Builder modelsPage()'));
  const daily = catalogPage.indexOf('collaboration_daily_models');
  const card = catalogPage.indexOf('CollaborationRolesSection({');
  const profiles = catalogPage.indexOf('ModelProfilesSection({');
  assert.ok(daily >= 0 && card > daily && profiles > card);
  assert.match(catalogPage, /if \(this\.model\.collaborationRolesEnabledFor\(''\)\)\s*\{\s*ListItem\(\)\s*\{\s*CollaborationRolesSection/);
  const editor = readFileSync(new URL('../entry/src/main/ets/components/CollaborationRolesSection.ets', import.meta.url), 'utf8');
  assert.match(editor, /if \(this\.role && canDeleteCollaborationRole\(this\.role\)\)/);
  const resources = ['base', 'en_US', 'zh_CN', 'ja_JP'].map(locale => {
    const url = new URL('../entry/src/main/resources/' + locale + '/element/collaboration_roles.json', import.meta.url);
    return JSON.parse(readFileSync(url, 'utf8')).string;
  });
  const keys = resources[0].map(entry => entry.name);
  for (const locale of resources) {
    assert.deepEqual(locale.map(entry => entry.name), keys);
    assert.ok(locale.every(entry => entry.value.trim()));
  }
});
