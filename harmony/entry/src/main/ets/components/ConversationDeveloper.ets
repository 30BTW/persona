import { pasteboard } from '@kit.BasicServicesKit';
import { extractDriverDescriptor, resolveDriverResumeCommand } from '../core/DriverDescriptor';
import { tr } from '../design/Strings';
import { ClientModel } from '../models/ClientModel';
import { toastCenter } from '../models/ToastCenter';
import { Wire } from '../models/Wire';

const compactRequestsInFlight: Set<string> = new Set<string>();

function compactTargetKey(scope: string, generation: number, machine: string, id: string): string {
  return scope + '|' + String(generation) + '|' + machine + '|' + id;
}

function copyValue(value: string, shouldNotify: () => boolean): void {
  try {
    pasteboard.getSystemPasteboard().setData(pasteboard.createData(pasteboard.MIMETYPE_TEXT_PLAIN, value))
      .then(() => { if (shouldNotify()) toastCenter.success(tr('copied')); })
      .catch(() => { if (shouldNotify()) toastCenter.error(tr('failed')); });
  } catch (_) {
    if (shouldNotify()) toastCenter.error(tr('failed'));
  }
}

function canCompact(owner: ClientModel, targetKey: string = ''): boolean {
  return owner.connected && !owner.demo && owner.viewerRole === 'full' && owner.canSend() &&
    owner.features.includes('assistant_compact') && !owner.hasCompactionInFlight() &&
    (!targetKey || !compactRequestsInFlight.has(targetKey));
}

async function compact(
  owner: ClientModel,
  id: string,
  machine: string,
  targetKey: string,
  current: () => boolean
): Promise<void> {
  if (!id || !current() || !canCompact(owner, targetKey)) return;
  compactRequestsInFlight.add(targetKey);
  const admit = (): boolean => current() && canCompact(owner);
  try {
    await owner.repo().call(
      '/api/v1/assistant/conversations/' + encodeURIComponent(id) + '/compact',
      'POST',
      Wire.payload(['machine_id'], [machine]),
      '',
      admit
    );
    if (current()) toastCenter.info(tr('sharing_compact_requested'));
  } catch (_) {
    if (current()) toastCenter.error(tr('failed'));
  } finally {
    compactRequestsInFlight.delete(targetKey);
  }
}

export function conversationDeveloperMenu(ui: UIContext, owner: ClientModel, valid: () => boolean): void {
  if (!valid() || owner.selected.kind !== 'conversation' || owner.viewerRole !== 'full' || owner.demo) return;
  const row = owner.selected, data = row.readData(), id = row.session || row.id, machine = row.machine;
  const generation = owner.connectionGeneration(), scope = owner.scope();
  const targetKey = compactTargetKey(scope, generation, machine, id);
  const current = (): boolean => valid() && owner.viewerRole === 'full' && !owner.demo &&
    owner.owns(generation, scope) && owner.selected.kind === 'conversation' &&
    (owner.selected.session || owner.selected.id) === id && owner.selected.machine === machine;
  const folder = Wire.text(data, 'cwd') || row.path;
  const info = [row.title, row.machine, folder, id].filter((part: string) => !!part).join('\n');
  const items: SheetInfo[] = [];
  items.push({ title: tr('phone_session_info'), action: () => {
    if (current()) ui.showAlertDialog({ title: tr('phone_session_info'), message: info,
      confirm: { value: tr('done'), action: () => {} } });
  } });
  if (canCompact(owner, targetKey)) {
    items.push({ title: tr('sharing_compact'), action: () => { void compact(owner, id, machine, targetKey, current); } });
  }
  const offer = (label: string, value: string): void => {
    if (value) items.push({ title: tr(label), action: () => { if (current()) copyValue(value, current); } });
  };
  offer('sharing_copy_folder', folder);
  offer('sharing_copy_info', info);
  offer('sharing_copy_id', id);
  const agent = Wire.text(data, 'agent'), source = Wire.text(data, 'source_kind');
  const thread = Wire.text(data, 'source_thread_id') || id;
  if (Wire.bool(Wire.object(data, 'capabilities'), 'terminal')) {
    const resumeCmd = resolveDriverResumeCommand({
      agent,
      sourceKind: source,
      driver: extractDriverDescriptor(data)
    }, thread, folder);
    if (resumeCmd) offer('sharing_copy_resume', resumeCmd);
  }
  ui.showActionSheet({ title: tr('sharing_developer'), message: row.title, sheets: items });
}
