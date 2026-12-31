import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import {
  launchableTaskAgents,
  resolveConversationSubtaskRoute,
  todoReviewStateIsUserCheck
} from '../entry/src/main/ets/core/ConversationSubtaskRoute.ts';
import {
  directionTaskAgents,
  directionTaskLeadAgent,
  parseDirectionTreeResponse
} from '../entry/src/main/ets/core/Directions.ts';
import { harness, member } from './support/assistant-tray-board.mjs';

const readEts = (rel) => readFileSync(new URL(`../entry/src/main/ets/${rel}.ets`, import.meta.url), 'utf8');
const cardsSrc = readEts('components/AssistantCards');
const approvalSrc = readEts('components/AssistantApprovalCard');
const directionBranchSrc = readEts('components/DirectionBranch');
const wireSrc = readEts('models/Wire');

const Wire = new Function(`return ${stripTypeScriptTypes(wireSrc.match(/class Wire \{[^]*?^}/m)[0])}`)();
class ResourceRow {
  constructor(id = '', title = '', kind = '') {
    this.id = id;
    this.title = title;
    this.kind = kind;
    this.state = '';
    this.manager = '';
    this.group = '';
    this.machine = '';
    this.session = '';
    this.path = '';
    this.raw = '{}';
  }
  readData() { return Wire.parse(this.raw); }
  data() { return Wire.parse(this.raw); }
}

const resolveConversationTaskTarget = new Function(
  'Wire',
  'ResourceRow',
  'resolveConversationSubtaskRoute',
  `return ${stripTypeScriptTypes(approvalSrc.match(/export function resolveConversationTaskTarget\([^]*?^}/m)[0].replace(/^export /, ''))}`
)(Wire, ResourceRow, resolveConversationSubtaskRoute);

function makeSession(id, machine, state, extra = {}) {
  const row = new ResourceRow(id, extra.title || id, 'session');
  row.machine = machine;
  row.session = id;
  row.state = state;
  row.manager = extra.manager ?? 'owner';
  row.group = extra.group ?? 'hub-1';
  row.path = extra.path || '/repo';
  row.raw = JSON.stringify({
    state,
    updated_at: extra.updated_at || '2026-12-31T05:00:00Z',
    ...(extra.raw || {})
  });
  return row;
}

test('conversation subtask with active launchable Agent opens the Agent session directly', () => {
  const activeSession = makeSession('sess-1', 'mac-1', 'working', { title: 'Implement routing' });
  const todo = {
    id: 'todo-1',
    title: 'Subtask 1',
    manager: 'owner',
    agents: [
      { machine_id: 'mac-1', session_id: 'sess-1', title: 'Implement routing', linked_at: '2026-12-31T04:50:00Z' }
    ]
  };
  const route = resolveConversationSubtaskRoute({
    todo,
    sessions: [activeSession],
    owner: 'owner',
    group: 'hub-1'
  });
  assert.equal(route.kind, 'session');
  assert.equal(route.session, activeSession);
  assert.equal(route.fallback, undefined);
});

test('multiple active Agents pick the most urgent session (needs_you > waiting > working > newest updated_at)', () => {
  const workingOld = makeSession('sess-work-old', 'mac-1', 'working', { updated_at: '2026-12-31T04:00:00Z' });
  const workingNew = makeSession('sess-work-new', 'mac-1', 'working', { updated_at: '2026-12-31T05:10:00Z' });
  const waiting = makeSession('sess-wait', 'mac-1', 'waiting', { updated_at: '2026-12-31T03:00:00Z' });
  const needsYou = makeSession('sess-needs', 'mac-1', 'needs_you', { updated_at: '2026-12-31T02:00:00Z' });

  const todoWorkingTie = {
    id: 'todo-multi',
    agents: [
      { machine_id: 'mac-1', session_id: 'sess-work-old', linked_at: '2026-12-31T04:00:00Z' },
      { machine_id: 'mac-1', session_id: 'sess-work-new', linked_at: '2026-12-31T05:10:00Z' }
    ]
  };
  assert.equal(
    resolveConversationSubtaskRoute({ todo: todoWorkingTie, sessions: [workingOld, workingNew], owner: 'owner', group: 'hub-1' }).session,
    workingNew,
    'among equal-urgency working sessions, newer updated_at wins'
  );

  const todoWaitVsWork = {
    id: 'todo-multi-2',
    agents: [
      { machine_id: 'mac-1', session_id: 'sess-work-new' },
      { machine_id: 'mac-1', session_id: 'sess-wait' }
    ]
  };
  assert.equal(
    resolveConversationSubtaskRoute({ todo: todoWaitVsWork, sessions: [workingNew, waiting], owner: 'owner', group: 'hub-1' }).session,
    waiting,
    'waiting beats working'
  );

  const todoNeedsVsWait = {
    id: 'todo-multi-3',
    agents: [
      { machine_id: 'mac-1', session_id: 'sess-work-new' },
      { machine_id: 'mac-1', session_id: 'sess-wait' },
      { machine_id: 'mac-1', session_id: 'sess-needs' }
    ]
  };
  assert.equal(
    resolveConversationSubtaskRoute({ todo: todoNeedsVsWait, sessions: [workingNew, waiting, needsYou], owner: 'owner', group: 'hub-1' }).session,
    needsYou,
    'needs_you beats waiting and working'
  );
});

test('active Agent not yet in loaded sessions constructs fallback session metadata', () => {
  const todo = {
    id: 'todo-unlisted',
    manager: 'owner',
    agents: [
      {
        machine_id: 'mac-2',
        session_id: 'sess-fresh',
        title: 'Fresh Agent',
        cwd: '/workspace/app',
        linked_at: '2026-12-31T05:15:00Z'
      }
    ]
  };
  const route = resolveConversationSubtaskRoute({ todo, sessions: [], owner: 'owner', group: 'hub-1' });
  assert.equal(route.kind, 'session');
  assert.equal(route.session, undefined);
  assert.equal(route.fallback?.machineId, 'mac-2');
  assert.equal(route.fallback?.sessionId, 'sess-fresh');
  assert.equal(route.fallback?.title, 'Fresh Agent');
  assert.equal(route.fallback?.cwd, '/workspace/app');

  const todoRow = new ResourceRow('todo-unlisted', 'Unlisted task', 'todo');
  todoRow.manager = 'owner';
  todoRow.group = 'hub-1';
  const target = resolveConversationTaskTarget(
    { sessions: [], profile: { id: 'hub-1', manager: 'owner' } },
    { owner: 'owner', todo: () => todo, directoryTodos: [] },
    todoRow
  );
  assert.equal(target.kind, 'session');
  assert.equal(target.machine, 'mac-2');
  assert.equal(target.session, 'sess-fresh');
  assert.equal(target.title, 'Fresh Agent');
  assert.equal(target.path, '/workspace/app');
  assert.equal(target.manager, 'owner');
  assert.equal(target.group, 'hub-1');
});

test('user_check tasks fall back to task detail page even when an active Agent exists', () => {
  const activeSession = makeSession('sess-check', 'mac-1', 'working');
  const openUserCheck = {
    id: 'todo-check',
    supervision: { state: 'user_check' },
    agents: [{ machine_id: 'mac-1', session_id: 'sess-check' }]
  };
  assert.equal(todoReviewStateIsUserCheck(openUserCheck), true);
  assert.equal(
    resolveConversationSubtaskRoute({ todo: openUserCheck, sessions: [activeSession], owner: 'owner', group: 'hub-1' }).kind,
    'todo'
  );

  const topLevelUserCheck = {
    id: 'todo-check-flat',
    review_state: 'user_check',
    agents: [{ machine_id: 'mac-1', session_id: 'sess-check' }]
  };
  assert.equal(todoReviewStateIsUserCheck(topLevelUserCheck), true);
  assert.equal(
    resolveConversationSubtaskRoute({ todo: topLevelUserCheck, sessions: [activeSession], owner: 'owner', group: 'hub-1' }).kind,
    'todo'
  );

  const closedAccepted = {
    id: 'todo-closed-check',
    done_at: '2026-12-31T05:20:00Z',
    supervision: { state: 'user_check' },
    agents: [{ machine_id: 'mac-1', session_id: 'sess-check' }]
  };
  assert.equal(todoReviewStateIsUserCheck(closedAccepted), false, 'closed user_check task is treated as accepted');
  assert.equal(
    resolveConversationSubtaskRoute({ todo: closedAccepted, sessions: [activeSession], owner: 'owner', group: 'hub-1' }).kind,
    'session'
  );
});

test('failed start, dismissed/released, starting without ids, or plain todo fall back to task detail', () => {
  const activeSession = makeSession('sess-err', 'mac-1', 'working');
  const cases = [
    { id: 'plain', agents: [] },
    { id: 'starting', agents: [{ machine_id: 'mac-1', session_id: '' }] },
    { id: 'failed', agents: [{ machine_id: 'mac-1', session_id: 'sess-err', start_error: 'offline' }] },
    { id: 'released', agents: [{ machine_id: 'mac-1', session_id: 'sess-err', released_at: '2026-12-31T05:00:00Z' }] },
    { id: 'dismissed', agents: [{ machine_id: 'mac-1', session_id: 'sess-err', dismissed_at: '2026-12-31T05:00:00Z' }] }
  ];
  for (const todo of cases) {
    assert.equal(launchableTaskAgents(todo).length, 0, todo.id);
    assert.equal(
      resolveConversationSubtaskRoute({ todo, sessions: [activeSession], owner: 'owner', group: 'hub-1' }).kind,
      'todo',
      `${todo.id} must fall back to todo`
    );
  }
});

test('foreign manager or hub sessions are ignored when matching listed sessions', () => {
  const foreignManager = makeSession('sess-1', 'mac-1', 'needs_you', { manager: 'other', group: 'hub-1' });
  const foreignHub = makeSession('sess-1', 'mac-1', 'needs_you', { manager: 'owner', group: 'hub-2' });
  const ownWorking = makeSession('sess-1', 'mac-1', 'working', { manager: 'owner', group: 'hub-1' });
  const todo = {
    id: 'todo-scope',
    agents: [{ machine_id: 'mac-1', session_id: 'sess-1' }]
  };
  const route = resolveConversationSubtaskRoute({
    todo,
    sessions: [foreignManager, foreignHub, ownWorking],
    owner: 'owner',
    group: 'hub-1'
  });
  assert.equal(route.kind, 'session');
  assert.equal(route.session, ownWorking);
});

test('AssistantCards openBoardRow and activateTray open active Agent via onOpenSession and fall back to onOpenTodo', () => {
  const { host, renderBoard, buttons } = harness();
  const openedSessions = [];
  const openedTodos = [];
  const activeSession = makeSession('sess-active', 'mac-1', 'working', { title: 'Live Agent' });
  host.model = { sessions: [activeSession], profile: { id: 'hub-1', manager: 'owner' } };
  host.feed.owner = 'owner';
  host.onOpenSession = (row) => openedSessions.push(row);
  host.onOpenTodo = (row) => openedTodos.push(row);

  const runningTodoResource = new ResourceRow('t-run', 'Running task', 'todo');
  const runningBoardRow = {
    bucket: 'working',
    id: 't-run',
    kind: 'todo',
    title: 'Running task',
    note: 'working',
    status: 'working',
    data: { id: 't-run', agents: [{ machine_id: 'mac-1', session_id: 'sess-active' }] },
    resource: runningTodoResource,
    key: () => 'todo:t-run'
  };
  const userCheckTodoResource = new ResourceRow('t-check', 'Verify task', 'todo');
  const userCheckBoardRow = {
    bucket: 'needs',
    id: 't-check',
    kind: 'todo',
    title: 'Verify task',
    note: 'verify',
    status: 'needs_you',
    data: {
      id: 't-check',
      supervision: { state: 'user_check' },
      agents: [{ machine_id: 'mac-1', session_id: 'sess-active' }]
    },
    resource: userCheckTodoResource,
    key: () => 'todo:t-check'
  };

  host.boardRows = [runningBoardRow, userCheckBoardRow];
  renderBoard();
  buttons.get('tasks-board.todo.t-run').onClick();
  assert.deepEqual(openedSessions, [activeSession]);
  assert.deepEqual(openedTodos, []);

  host.boardOpen = true;
  buttons.get('tasks-board.todo.t-check').onClick();
  assert.deepEqual(openedTodos, [userCheckTodoResource]);

  // activateTray: progress row without expandable steps opens active Agent directly
  openedSessions.length = 0;
  openedTodos.length = 0;
  host.trayOpen = true;
  host.rowStepsFor = () => undefined;
  const trayRunning = { ...runningBoardRow, bucket: 'progress' };
  const trayPlain = {
    bucket: 'progress',
    id: 't-plain',
    kind: 'todo',
    title: 'Plain task',
    note: '',
    status: 'not_started',
    data: { id: 't-plain', agents: [] },
    resource: new ResourceRow('t-plain', 'Plain task', 'todo'),
    key: () => 'todo:t-plain'
  };
  host.trayRows = [trayRunning, trayPlain];
  host.activateTray(trayRunning);
  assert.deepEqual(openedSessions, [activeSession]);
  assert.deepEqual(openedTodos, []);
  assert.equal(host.trayOpen, false);

  host.trayOpen = true;
  host.activateTray(trayPlain);
  assert.deepEqual(openedTodos, [trayPlain.resource]);
});

test('AssistantCards openSubtaskById, openTodo, openCoveringTodoTarget, and trayOpenTaskButton route through openConversationTask', () => {
  const openSubtaskBody = member(cardsSrc, 'openSubtaskById');
  const openTodoBody = member(cardsSrc, 'openTodo');
  const openCoveringBody = member(cardsSrc, 'openCoveringTodoTarget');
  const renderTrayPanelBody = member(cardsSrc, 'renderTrayPanel');
  const activateTrayBody = member(cardsSrc, 'activateTray');
  const openBoardRowBody = member(cardsSrc, 'openBoardRow');

  assert.match(openSubtaskBody, /this\.openConversationTask\(row\)/);
  assert.match(openTodoBody, /this\.openConversationTask\(row\)/);
  assert.match(openCoveringBody, /this\.openConversationTask\(row\)/);
  assert.match(renderTrayPanelBody, /trayOpenTaskButton:\s*\(entry: TaskTrayRow\):\s*void => this\.trayOpenTaskButton\(resolveTrayEntryTarget\(this\.model, this\.feed, entry\)\)/);
  assert.match(renderTrayPanelBody, /expandedTaskButtons:\s*\(entry: TaskTrayRow\):\s*void => this\.expandedTaskButtons\(resolveTrayEntryTarget\(this\.model, this\.feed, entry\)\)/);
  assert.match(activateTrayBody, /this\.openConversationTask\(actual\.resource,\s*actual\.data\)/);
  assert.match(openBoardRowBody, /this\.openConversationTask\(row,\s*actual\.data\)/);

  // Execute extracted openSubtaskById and openTodo with real resolveConversationTaskTarget
  const methods = [
    member(cardsSrc, 'openConversationTask'),
    member(cardsSrc, 'openSubtaskById'),
    member(cardsSrc, 'openTodo')
  ].join('\n');
  const View = new Function(
    'resolveConversationTaskTarget',
    `return ${stripTypeScriptTypes(`class View {\n${methods}\n}`)}`
  )(resolveConversationTaskTarget);
  const view = new View();
  const activeSession = makeSession('sess-sub', 'mac-1', 'working', { title: 'Subtask worker' });
  const subTodo = {
    id: 'sub-1',
    title: 'Subtask one',
    agents: [{ machine_id: 'mac-1', session_id: 'sess-sub' }]
  };
  const checkTodo = {
    id: 'sub-check',
    title: 'Subtask verify',
    supervision: { state: 'user_check' },
    agents: [{ machine_id: 'mac-1', session_id: 'sess-sub' }]
  };
  const subRow = new ResourceRow('sub-1', 'Subtask one', 'todo');
  const checkRow = new ResourceRow('sub-check', 'Subtask verify', 'todo');
  const sessionsOpened = [];
  const todosOpened = [];
  view.model = { sessions: [activeSession], profile: { id: 'hub-1', manager: 'owner' } };
  view.feed = {
    owner: 'owner',
    todo: (id) => (id === 'sub-1' ? subTodo : id === 'sub-check' ? checkTodo : {}),
    directoryTodos: [],
    openCoveringTodo: (id) => (id === 'sub-1' ? subRow : id === 'sub-check' ? checkRow : undefined),
    openTodo: (id) => (id === 'sub-1' ? subRow : id === 'sub-check' ? checkRow : undefined)
  };
  view.trayOpen = true;
  view.onOpenSession = (row) => sessionsOpened.push(row);
  view.onOpenTodo = (row) => todosOpened.push(row);

  view.openSubtaskById('sub-1');
  assert.deepEqual(sessionsOpened, [activeSession]);
  assert.deepEqual(todosOpened, []);
  assert.equal(view.trayOpen, false);

  view.trayOpen = true;
  view.openTodo('sub-check');
  assert.deepEqual(todosOpened, [checkRow]);
  assert.equal(view.trayOpen, false);
});

test('sidebar direction tree subtask picks most urgent active Agent and falls back to task detail when review or agentless', () => {
  const tree = parseDirectionTreeResponse({
    directions: [{
      id: 'dir-1',
      name: 'Direction',
      tasks: [
        {
          id: 'task-multi',
          title: 'Multi agent task',
          state: 'working',
          agents: [
            { machine_id: 'mac-1', session_id: 'sess-idle', title: 'Idle worker', state: 'idle' },
            { machine_id: 'mac-1', session_id: 'sess-work', title: 'Working worker', state: 'working' },
            { machine_id: 'mac-1', session_id: 'sess-needs', title: 'Blocked worker', state: 'needs_you' }
          ]
        },
        {
          id: 'task-empty',
          title: 'Agentless task',
          state: 'planned',
          agents: []
        }
      ]
    }]
  });
  const [multiTask, emptyTask] = tree.directions[0].tasks;
  assert.equal(directionTaskLeadAgent(directionTaskAgents(multiTask))?.session_id, 'sess-needs');
  assert.equal(directionTaskLeadAgent(directionTaskAgents(emptyTask)), undefined);

  assert.match(directionBranchSrc, /directionTaskLeadAgent\(this\.agentLines\)/);
  assert.match(directionBranchSrc, /private openTask\(backingTask: boolean = false\): void[\s\S]*if \(!backingTask\)[\s\S]*if \(lead && this\.task\.state !== 'review'\)/);
  assert.match(directionBranchSrc, /\.onClick\(\(\) => this\.openTask\(\)\)\s*\.id\('direction\.branch\.task\.' \+ this\.task\.id\)/);
  // Explicit backing-task button keeps opening task detail via openTask(true).
  assert.match(directionBranchSrc, /\.onClick\(\(\) => \{ if \(opensTask\) this\.openTask\(true\); else this\.openSingle\(\); \}\)/);
});
