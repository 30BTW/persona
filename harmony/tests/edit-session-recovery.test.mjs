import test from 'node:test';
import assert from 'node:assert/strict';
import {registerHooks} from 'node:module';
import './support/client-model-host.mjs';
import {resolveArkTSImport} from './support/arkts-import.mjs';
import {stopClientTimers} from './support/test-resources.mjs';

registerHooks({
  resolve(id,context,next) {
    if (id==='r08:transport' || context.parentURL?.endsWith('/SessionRevision.ets') && id==='../platform/HubTransport')
      return {url:'client-boundary:../platform/HubTransport',shortCircuit:true};
    if (context.parentURL?.endsWith('/SessionRevision.ets') && id.startsWith('.')) return resolveArkTSImport(id,context.parentURL);
    return next(id,context);
  }
});

const {ClientModel}=await import('../entry/src/main/ets/models/ClientModel.ets');
const {ResourceRow,HubProfile}=await import('../entry/src/main/ets/models/Wire.ets');
const {SessionRevision}=await import('../entry/src/main/ets/models/SessionRevision.ets');
const {HttpFailure}=await import('r08:transport');
const tick=()=>new Promise(resolve=>setImmediate(resolve));
const prompt=(text='original',extra={})=>({id:'u#0',seq:1,role:'user',kind:'text',text,...extra});
const row=(session='s')=>ResourceRow.from({
  id:session,session_id:session,machine_id:'m',manager:'work',status:'idle',agent:'claude',assistant:true,
  capabilities:{read:true,send:true,rewind:true,edit_in_place:true}
},'session');

async function fixture(t,{items=[prompt()],history='h1',handle,readStore}={}) {
  const client=new ClientModel(), requests=[];
  client.profile=new HubProfile('test');
  client.profile.manager='work';
  client.selected=row();
  client.sessions=[client.selected];
  client.connected=true;
  client.canSend=()=>true;
  client.draft='separate composer';
  client.sourceContext='separate quote';
  client.draftRevision='composer-revision';
  client.repository={async call(path,method='GET',body={},op='',admit) {
    if (admit && !admit()) throw new HttpFailure(0,'request_updated');
    const request={path,method,body:structuredClone(body),op};
    requests.push(request);
    const response=await handle?.(request);
    if (response!==undefined) return response;
    if (path.endsWith('/rewind')) return {history:'h2',restore:'conversation',branch_group_id:'edited'};
    return {};
  }};
  const local=client.local;
  if (readStore) local.data=new Map(readStore);
  const windows=[];
  const open=async (incoming=items,source=history)=>{
    const next=new SessionRevision();
    windows.push(next);
    next.open(client,client.selected,incoming,true,source);
    await tick();
    return next;
  };
  t.after(()=>{for(const win of windows)win.hide();stopClientTimers(client);});
  const edit=await open();
  const disconnect=()=>{
    client.connected=false;
    edit.hide();
    client.generation++;
    client.connected=true;
  };
  const journal=()=>[...local.data.entries()].find(([key])=>key.includes('inline-edit:'))?.[1];
  return {client,local,requests,edit,open,disconnect,journal};
}

test('R08 an ordinary edit survives immediate background and a fresh controller without changing the composer',async t=>{
  const {client,requests,edit,open,disconnect}=await fixture(t);
  assert.equal(edit.beginEdit('u#0'),true);
  edit.updateEditText('edited before submit');
  disconnect();
  const restored=await open();
  assert.equal(restored.editState,'editing');
  assert.equal(restored.editText,'edited before submit');
  assert.equal(restored.editOriginalText,'original');
  assert.equal(restored.canSubmitEdit(),true);
  assert.equal(client.draft,'separate composer');
  assert.equal(client.sourceContext,'separate quote');
  assert.equal(client.draftRevision,'composer-revision');
  assert.deepEqual(requests,[]);
});

test('R08 a fresh process can read the latest quoted edit using only durable data and submit once',async t=>{
  const prefix='<persona-context kind="quote">origin</persona-context>\n\n';
  const items=[prompt(prefix+'original')];
  const {local,edit,disconnect,requests}=await fixture(t,{items});
  assert.equal(edit.beginEdit('u#0','original'),true);
  edit.updateEditText('intermediate');
  edit.updateEditText('latest');
  disconnect();
  await tick();
  const reboot=await fixture(t,{items,readStore:local.data});
  assert.equal(reboot.edit.editText,'latest');
  assert.equal(reboot.edit.editOriginalText,'original');
  assert.deepEqual(requests.concat(reboot.requests),[]);
  assert.equal(await reboot.edit.submitEdit(),true);
  assert.deepEqual(reboot.requests.map(r=>r.method),['POST','POST']);
  assert.equal(reboot.requests[0].body.prompt,prefix+'original');
  assert.equal(reboot.requests[1].body.text,prefix+'latest');
  assert.equal(reboot.journal(),undefined);
  assert.equal((await reboot.open()).editState,'idle');
});

test('R08 editing again after a rejected rewind restores C, never the older rejected B intent',async t=>{
  const {edit,requests,open,disconnect}=await fixture(t,{handle(request){
    if (request.path.endsWith('/rewind')) throw new HttpFailure(409,'rewind_failed');
  }});
  assert.equal(edit.beginEdit('u#0'),true);
  edit.updateEditText('B');
  assert.equal(await edit.submitEdit(),false);
  assert.equal(edit.editState,'editing');
  edit.updateEditText('C');
  disconnect();
  const restored=await open();
  assert.equal(restored.editText,'C');
  assert.equal(restored.editState,'editing');
  assert.equal(requests.length,1);
  assert.ok(requests.every(r=>r.path.endsWith('/rewind')));
});

test('R08 whitespace and deletion are real editor states and cannot resurrect the last nonempty version',async t=>{
  for(const value of ['','   ','\n\t']) {
    const {edit,requests,open,disconnect}=await fixture(t);
    edit.beginEdit('u#0');
    edit.updateEditText('discard this text');
    edit.updateEditText(value);
    disconnect();
    const restored=await open();
    assert.equal(restored.editState,'editing');
    assert.equal(restored.editText,value);
    assert.equal(restored.canSubmitEdit(),false);
    restored.cancelEdit();
    assert.equal((await open()).editState,'idle');
    assert.deepEqual(requests,[]);
  }
});

test('R08 the same target cannot silently bind a restored edit to changed source text or history',async t=>{
  for(const [items,history] of [[[prompt('reused id')],'h1'],[[prompt()],'rewritten']]) {
    const {edit,open,disconnect,requests}=await fixture(t);
    edit.beginEdit('u#0');
    edit.updateEditText('unconfirmed');
    disconnect();
    const restored=await open(items,history);
    assert.equal(restored.editText,'unconfirmed');
    assert.equal(restored.editBranchChanged,true);
    assert.equal(restored.canSubmitEdit(),false);
    assert.equal(await restored.submitEdit(),false);
    assert.deepEqual(requests,[]);
  }
});

test('R08 late transcript hydration reattaches a local edit to the exact original after reconnect',async t=>{
  const {edit,open,disconnect,requests}=await fixture(t);
  edit.beginEdit('u#0');
  edit.updateEditText('kept');
  disconnect();
  const restored=await open([],'');
  assert.notEqual(restored.editState,'send_failed');
  assert.equal(restored.canSubmitEdit(),false);
  restored.updateItems([prompt()],'h1');
  assert.equal(restored.editText,'kept');
  assert.equal(restored.editState,'editing');
  assert.equal(restored.canSubmitEdit(),true);
  assert.deepEqual(requests,[]);
});

test('R08 an edit never crosses managers or sessions, and only explicit cancellation discards it',async t=>{
  const {client,edit,open,disconnect,requests}=await fixture(t);
  edit.beginEdit('u#0');
  edit.updateEditText('belongs to work/s');
  disconnect();
  client.selected=row('other');client.sessions=[client.selected];
  assert.equal((await open()).editState,'idle');
  client.selected=row();client.sessions=[client.selected];
  client.profile.manager='personal';
  assert.equal((await open()).editState,'idle');
  client.profile.manager='work';
  const restored=await open();
  assert.equal(restored.editText,'belongs to work/s');
  restored.cancelEdit();
  assert.equal((await open()).editState,'idle');
  assert.deepEqual(requests,[]);
});

test('R08 typing faster than storage and closing during an in-flight checkpoint restores the final revision',async t=>{
  const {edit,local,open,disconnect,requests}=await fixture(t);
  const update=local.updateRecords.bind(local),gate=Promise.withResolvers();
  let writes=0;
  local.updateRecords=async(key,...args)=>{
    if (key.includes('inline-edit:') && ++writes===1) await gate.promise;
    return update(key,...args);
  };
  edit.beginEdit('u#0');
  edit.updateEditText('first');
  await tick();
  for(let i=1;i<=100;i++)edit.updateEditText('new '+i);
  disconnect();
  const opening=open();
  gate.resolve();
  const restored=await opening;
  assert.equal(restored.editText,'new 100');
  assert.ok(writes>0 && writes<=3,'coalesce queued snapshots');
  assert.deepEqual(requests,[]);
});

test('R08 an immediate cancel orders deletion after queued edits and before a new edit',async t=>{
  const {edit,disconnect,open,requests}=await fixture(t);
  edit.beginEdit('u#0');
  edit.updateEditText('discarded');
  edit.cancelEdit();
  assert.equal(edit.beginEdit('u#0'),true);
  edit.updateEditText('next edit');
  disconnect();
  assert.equal((await open()).editText,'next edit');
  assert.deepEqual(requests,[]);
});


test('R08 storage errors retain uncommitted edits for a same-owner retry without granting a rewind',async t=>{
  const {local,edit,requests,disconnect,open}=await fixture(t);
  const update=local.updateRecords.bind(local);
  local.updateRecords=async ()=>{throw new Error('storage_unavailable');};
  edit.beginEdit('u#0');
  edit.updateEditText('recover after quota');
  await tick();
  assert.equal(edit.editError,'cache_unavailable');
  disconnect();
  local.updateRecords=update;
  const restored=await open();
  assert.equal(restored.editText,'recover after quota');
  assert.equal(restored.editState,'editing');
  assert.deepEqual(requests,[]);
  const cold=await fixture(t,{readStore:local.data});
  assert.equal(cold.edit.editText,'recover after quota');
});

test('R08 clipping a quote again does not erase its prefix or overwrite a recovered body during hydration',async t=>{
  const envelope=text=>'<persona-context kind="quote">'+text+'</persona-context>\n\n';
  const full=envelope('x'.repeat(25000))+'original';
  const items=[prompt(envelope('partial')+'original',{full_size:Buffer.byteLength(full)})];
  const {edit,open,requests,disconnect}=await fixture(t,{items,handle:({path})=>path.endsWith('/full')?prompt(full):undefined});
  assert.equal(edit.beginEdit('u#0','original'),true);
  await tick();
  edit.updateEditText('new');
  disconnect();
  const restored=await open();
  assert.equal(restored.editText,'new');
  assert.equal(restored.editOriginalText==='original',true);
  assert.equal(restored.canSubmitEdit(),true);
  assert.ok(requests.every(request=>request.method==='GET'));
  assert.equal(await restored.submitEdit(),true);
  assert.equal(requests.at(-1).body.text===envelope('x'.repeat(25000))+'new',true);
});

test('R08 a stale editor cannot rewind after another editor wrote a newer A to B to A revision',async t=>{
  const {edit,open,requests}=await fixture(t);
  edit.beginEdit('u#0');
  edit.updateEditText('A');
  await tick();
  const concurrent=await open();
  assert.equal(concurrent.editText,'A');
  concurrent.updateEditText('B');
  await tick();
  concurrent.updateEditText('A');
  await tick();
  assert.equal(await edit.submitEdit(),false);
  assert.deepEqual(requests,[]);
  assert.equal((await open()).editText,'A');
});

test('R08 a newly appended turn while hidden requires review even when the original prompt and history key match',async t=>{
  const {edit,disconnect,open,requests}=await fixture(t);
  edit.beginEdit('u#0');
  edit.updateEditText('draft');
  disconnect();
  const restored=await open([prompt(),prompt('newer',{id:'new#0',seq:2})]);
  assert.equal(restored.editText,'draft');
  assert.equal(restored.canSubmitEdit(),false);
  assert.equal(restored.editBranchChanged,true);
  assert.equal(await restored.submitEdit(),false);
  assert.deepEqual(requests,[]);
  assert.equal(restored.acknowledgeEditBranchChange(),true);
  assert.equal(restored.canSubmitEdit(),true);
});

test('R08 an unadmitted submit followed by hide cannot strand an unknown operation in the next editor',async t=>{
  const {local,edit,open,requests,disconnect}=await fixture(t);
  const update=local.updateRecords.bind(local),gate=Promise.withResolvers();
  local.updateRecords=async(key,...args)=>{
    if (key.includes('inline-edit:')) await gate.promise;
    return update(key,...args);
  };
  edit.beginEdit('u#0');
  edit.updateEditText('before rewind');
  const submitting=edit.submitEdit();
  disconnect();
  const next=open();
  gate.resolve();
  const restored=await next;
  assert.equal(await submitting,false);
  assert.equal(restored.editText,'before rewind');
  assert.equal(restored.editState,'editing');
  assert.deepEqual(requests,[]);
});

test('R08 a staged replacement with an unknown message receipt remains manual and is never turned back into an edit',async t=>{
  const {edit,open,requests,disconnect}=await fixture(t,{handle(request){
    if (request.path.endsWith('/messages')) throw new HttpFailure(202,'result_unknown',true);
  }});
  edit.beginEdit('u#0');
  edit.updateEditText('confirmed text');
  assert.equal(await edit.submitEdit(),false);
  disconnect();
  const restored=await open([],'h2');
  assert.equal(restored.editState,'send_failed');
  assert.equal(restored.editText,'confirmed text');
  restored.updateEditText('late callback');
  assert.equal(restored.editText,'confirmed text');
  assert.equal(await restored.submitEdit(),false);
  assert.equal(requests.filter(r=>r.path.endsWith('/messages')).length,1);
  assert.equal(requests.filter(r=>r.path.endsWith('/rewind')).length,1);
});


test('R08 losing the editor after a successful local admission write restores the unsaved successor, not its durable predecessor',async t=>{
  const {edit,local,open,requests,disconnect}=await fixture(t);
  const write=local.updateRecords.bind(local),entered=Promise.withResolvers(),gate=Promise.withResolvers();
  edit.beginEdit('u#0');
  edit.updateEditText('older checkpoint');
  await tick();
  local.updateRecords=async(key,...args)=>{
    if (key.includes('inline-edit:')) throw new Error('storage_unavailable');
    return write(key,...args);
  };
  edit.updateEditText('latest successor');
  await tick();
  local.updateRecords=async(key,...args)=>{
    await write(key,...args);
    if(key.includes('inline-edit:') && JSON.parse(local.data.get(key)).phase==='rewinding') {
      entered.resolve();
      await gate.promise;
    }
  };
  const submitting=edit.submitEdit();
  await Promise.race([entered.promise,submitting]);
  disconnect();
  const opening=open();
  gate.resolve();
  const restored=await opening;
  assert.equal(await submitting,false);
  assert.equal(restored.editText,'latest successor');
  assert.equal(restored.editState,'editing');
  assert.deepEqual(requests,[]);
});

test('R08 a failed local edit stays visible on repeated storage failure but is retired with its pairing epoch',async t=>{
  const {edit,local,open,requests,disconnect}=await fixture(t);
  let epoch=0;
  local.revision=()=>epoch;
  local.accepts=(_key,token)=>epoch===token;
  local.updateRecords=async()=>{throw new Error('storage_unavailable');};
  edit.beginEdit('u#0');
  edit.updateEditText('uncommitted');
  await tick();
  disconnect();
  const restored=await open();
  assert.equal(restored.editText,'uncommitted');
  assert.equal(restored.editError,'cache_unavailable');
  assert.equal(await restored.submitEdit(),false);
  restored.hide();
  epoch++;
  const newPairing=await open();
  assert.equal(newPairing.editState,'idle');
  assert.equal(newPairing.editText,'');
  assert.deepEqual(requests,[]);
});
