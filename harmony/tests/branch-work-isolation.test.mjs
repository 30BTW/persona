import test from 'node:test';
import assert from 'node:assert/strict';
import { registerHooks } from 'node:module';
import { liveConversation, wire } from './support/live-conversation-host.mjs';
import { resolveArkTSImport } from './support/arkts-import.mjs';

const { ResourceRow } = wire;
registerHooks({
  resolve(id, context, next) {
    if (/\/(SessionRevision|TranscriptModel|InteractionHistory)\.ets$/.test(context.parentURL || '')) {
      if (id === '../platform/HubTransport' || id === '../platform/LocalStore')
        return {url:'client-boundary:' + id, shortCircuit:true};
      if (id.startsWith('.')) return resolveArkTSImport(id, context.parentURL);
    }
    return next(id, context);
  }
});
const { SessionRevision } = await import('../entry/src/main/ets/models/SessionRevision.ets');
const { TranscriptModel } = await import('../entry/src/main/ets/models/TranscriptModel.ets');

const tick = () => new Promise(resolve=>setImmediate(resolve));
const root = '/api/v1/assistant/conversations/m/s/branches/';
const branchURL = (id,fold=true) => root+encodeURIComponent(id)+'?fold_work='+(fold?'1':'0')+'&lazy_images=1';
const item = (id,seq,role,kind,text,more={}) => ({id,seq,role,kind,text,...more});
const fold = id => item('fold:'+id,2,'assistant','fold','',{fold:{tools:1,thoughts:0,items:2,through_id:id+'-result',through_seq:3}});
const detail = (id,title) => [
  item(id,2,'assistant','tool_use','',{tool_name:'Read',tool_use_id:id+'-use',input:{file_path:title}}),
  item(id+'-result',3,'user','tool_result',title,{tool_use_id:id+'-use'})
];
const rows = (name,id='same',folded=true) => [item('u-shared',1,'user','text',name+' prompt'),
  ...(folded ? [fold(id)] : detail(id,name+' details')), item('a-shared',4,'assistant','text',name+' answer')];
const payload = (branch,folded=true) => ({group_id:'g',branch_id:branch,kind:'edit',source:'hub',read_only:true,
  version_index:1,total:2,items:rows(branch,'same',folded),feed:[]});
async function fixture(t,{active='same',readBranch,delay}={}) {
  const { model, view } = liveConversation(t);
  model.connected = true;
  model.selected = ResourceRow.from({id:'s',session_id:'s',machine_id:'m',manager:'personal',agent:'claude',
    assistant:true,capabilities:{read:true,send:true,edit_in_place:true,rewind:true}},'session');
  model.sessions = [model.selected];
  const calls = [], faults = [], prefs = [];
  const server = {
    async call(path,verb='GET') {
      assert.equal(verb,'GET');
      calls.push(path);
      const [base,search] = path.split('?'), query = new URLSearchParams(search);
      if (path.startsWith(root)) {
        const branch = decodeURIComponent(base.slice(root.length)), folded = query.get('fold_work') !== '0';
        if (!folded && delay) await delay.promise;
        return readBranch ? readBranch(branch,folded) : payload(branch,folded);
      }
      if (query.has('from_seq')) {
        if (delay) await delay.promise;
        return {history:'active',items:detail(active,'active details'),more:false};
      }
      return {history:'active',items:rows('active',active),has_more:false,to_seq:4};
    }
  };
  model.repository=server;
  const transcript=new TranscriptModel(model.selected,server,model.local,model.target(),items=>{
    model.revisionItems=items;
    model.renderedMessages=model.projectTranscriptItems(items,false,false);
  },error=>faults.push(error),undefined,undefined,false,{continuityCoreFactory:null,autoRetry:false});
  model.transcript=transcript;
  const revision=new SessionRevision();
  t.after(async()=>{delay?.resolve();revision.hide();await transcript.close();});
  await transcript.open();
  revision.open(model,model.selected,model.revisionItems,true,'active');
  const work = () => view.lastBranchMessages.find(m=>m.work);
  view.host.revisions=()=>revision;
  view.prefetchReplyCatalogPrices=()=>{};
  model.captureView = key=>({valid:()=>true, read:async()=>'', write:async value=>prefs.push({key,value})});
  await view.syncWork();
  calls.length=0;
  const select=async id=>{
    assert.equal(await revision.selectBranch('g',id),true);
    view.syncTimeline();
  };
  const open=async()=>{
    const message=work();
    assert.ok(message?.historical);
    view.toggleWorkGroup({message,soleProcessGroup:false});
    await tick();
  };
  return {model,revision,transcript,view,calls,faults,prefs,select,open,work};
}

test('B27 opening an archive is folded and its explicit disclosure fetches only this branch',async t=>{
  const {select,open,calls,revision}=await fixture(t,{active:'different'});
  await select('old');
  assert.deepEqual(calls,[branchURL('old')]);
  assert.equal(revision.branchView().visible_items[1]?.kind,'fold');
  await open();
  assert.deepEqual(calls,[branchURL('old'),branchURL('old',false)]);
  assert.equal(revision.branchView().visible_items[2]?.text,'old details');
});

test('B27 a colliding archived fold ID must not rewrite the active transcript',async t=>{
  const {model,revision,calls,select,open}=await fixture(t);
  await select('old');
  const before=structuredClone(model.revisionItems);
  await open();
  assert.deepEqual(model.revisionItems,before);
  assert.equal(calls.some(path=>path.includes('/items?')),false);
  assert.equal(revision.branchView().visible_items[2].text,'old details');
});

test('B27 switching back while a historical disclosure is pending discards the late result',async t=>{
  const gate=Promise.withResolvers();
  const {model,revision,calls,select,open}=await fixture(t,{delay:gate});
  await select('old');
  const before=structuredClone(model.revisionItems);
  await open();
  const started=calls.length;
  revision.returnToCurrentBranch();
  gate.resolve();
  await tick();
  assert.equal(started,2);
  assert.deepEqual(model.revisionItems,before);
  assert.equal(revision.viewingHistory(),false);
  await select('old');
  assert.equal(revision.branchView().visible_items[1].kind,'fold');
});

test('B27 disclosing a historical work group never writes active expansion preferences',async t=>{
  const {select,open,prefs}=await fixture(t);
  await select('old');
  await open();
  assert.deepEqual(prefs,[]);
});

test('B27 process disclosure with colliding turn IDs resolves branch details without active range reads',async t=>{
  const {model,view,revision,calls,select}=await fixture(t);
  await select('old');
  const reply=view.lastBranchMessages.find(row=>row.processIds);
  assert.deepEqual(reply.processIds,model.renderedMessages.find(row=>row.processIds).processIds);
  view.toggleProcess(reply);
  await tick();
  assert.deepEqual(calls,[branchURL('old'),branchURL('old',false)]);
  assert.equal(revision.branchView().visible_items[2].text,'old details');
  assert.equal(model.revisionItems[1].kind,'fold');
});

test('B27 the active-only range loader cannot consume an archived row delivered by a recycled work cell',async t=>{
  const {model,select,work,calls}=await fixture(t);
  await select('old');
  const historic=work();
  await model.expandWork(historic);
  assert.equal(calls.some(path=>path.includes('/items?')),false);
  assert.equal(model.revisionItems[1].kind,'fold');
});

test('B27 switching to a cached archive wins over a previously requested branch that responds late',async t=>{
  const gate=Promise.withResolvers();
  const {revision,select}=await fixture(t,{readBranch:id=>id==='slow'?gate.promise:payload(id)});
  await select('cached');
  const slow=revision.selectBranch('g','slow');
  await select('cached');
  gate.resolve(payload('slow'));
  await slow;
  assert.deepEqual(revision.selectedBranch(),{group_id:'g',branch_id:'cached'});
  assert.equal(revision.branchView().visible_items[0].text,'cached prompt');
});

test('B27 a mismatched branch identity is never displayed or cached under the requested history',async t=>{
  for (const other of [{branch_id:'another'},{group_id:'different'}]) {
    const {revision}=await fixture(t,{readBranch:id=>({...payload(id),...other})});
    assert.equal(await revision.selectBranch('g','old'),false);
    assert.equal(revision.viewingHistory(),false);
  }
});

test('B27 control: no detail on selection, no request on return, current work still expands on demand',async t=>{
  const {model,select,revision,calls,faults}=await fixture(t);
  await select('old');
  await tick();
  revision.returnToCurrentBranch();
  assert.deepEqual(calls,[branchURL('old')]);
  await model.expandWork(model.renderedMessages.find(m=>m.work));
  assert.deepEqual(calls,[branchURL('old'),'/api/v1/sessions/m/s/items?from_seq=2&through_seq=3&lazy_images=1']);
  assert.equal(model.revisionItems[2].text,'active details');
  assert.deepEqual(faults,[]);
});

test('B27 repeated disclosure while fetching coalesces and an invalid detail reply keeps the original fold retryable',async t=>{
  const gate=Promise.withResolvers();
  let attempts=0;
  const {revision,select,open,calls}=await fixture(t,{delay:gate,readBranch:(id,folded)=>{
    if (folded) return payload(id);
    return payload(++attempts===1?'wrong':id,false);
  }});
  await select('old');
  await open();
  await open();
  await open();
  gate.resolve();
  await tick();
  assert.deepEqual(calls,[branchURL('old'),branchURL('old',false)]);
  assert.equal(revision.branchView().visible_items[1].kind,'fold');
  assert.equal(revision.branchError,'branch_unavailable');
  assert.equal(await revision.retrySelectedBranch(),true);
  assert.equal(revision.branchView().visible_items[2].text,'old details');
  assert.deepEqual(calls,[branchURL('old'),branchURL('old',false),branchURL('old',false)]);
});

test('B27 wrong detail content cannot replace the original archive even when its branch ID matches',async t=>{
  const {revision,select,open}=await fixture(t,{readBranch:(id,folded)=>folded?payload(id):{...payload(id,false),items:[]}});
  await select('old');
  await open();
  assert.equal(revision.branchError,'branch_unavailable');
  assert.equal(revision.branchView().visible_items[1].kind,'fold');
});

test('B27 a stale historical row tap cannot operate on a subsequent branch with the same message and fold IDs',async t=>{
  const {view,work,select,calls,prefs}=await fixture(t);
  await select('first');
  const stale=work();
  await select('second');
  view.toggleWorkGroup({message:stale});
  await tick();
  assert.deepEqual(calls,[branchURL('first'),branchURL('second')]);
  assert.deepEqual(prefs,[]);
});


test('B27 node archives can return multiple parts at the same sequence and a segment-prefixed public item ID',async t=>{
  const {revision,select,open}=await fixture(t,{readBranch(id,folded) {
    const body=payload(id,folded);
    body.source='node';
    if (folded) {
      body.items[1].id='segment:seg2:fold:step#0';
      Object.assign(body.items[1].fold,{through_id:'step#1',through_seq:2});
    } else {
      body.items[1].id='segment:seg2:step#0';
      Object.assign(body.items[2],{id:'segment:seg2:step#1',seq:2});
    }
    return body;
  }});
  await select('node:old');
  await open();
  assert.equal(revision.branchView().visible_items[2].text,'node:old details');
  assert.equal(revision.branchError,'');
});

test('B27 an interrupted historical turn uses its visible process header without borrowing main preferences',async t=>{
  const {view,revision,work,select,calls}=await fixture(t);
  await select('old');
  const header={...view.lastBranchMessages.find(row=>row.processIds),itemId:'interrupted',processIds:[work().id]};
  view.lines=[{id:'process:interrupted',processReply:header}];
  view.openProcesses=['main-only'];
  view.toggleProcess(header);
  await tick();
  assert.deepEqual(calls,[branchURL('old'),branchURL('old',false)]);
  assert.equal(revision.branchView().visible_items[2].text,'old details');
  assert.deepEqual(view.openProcesses,['main-only']);
});

test('B27 a fresh active history supersedes the previous lineage while its archived branch is loading',async t=>{
  const gate=Promise.withResolvers();
  const {model,revision}=await fixture(t,{readBranch:()=>gate.promise});
  const pending=revision.selectBranch('g','old');
  revision.updateItems(model.revisionItems,'replacement-history');
  gate.resolve(payload('old'));
  assert.equal(await pending,false);
  assert.equal(revision.viewingHistory(),false);
  assert.equal(revision.branchLoading,false);
});


test('B27 visible prior-engine work can still disclose local steps without ever reading the current range',async t=>{
  const {view,model,calls}=await fixture(t);
  const older=model.projectTranscriptItems(rows('earlier-leg'),false,true).find(message=>message.work);
  older.id='stretch:0:older:'+older.id;
  const line={id:older.id,message:older};
  view.lines=[line];
  view.toggleWorkGroup(line);
  await tick();
  assert.equal(view.expanded.includes(older.id),true);
  assert.deepEqual(calls,[]);
  assert.equal(model.revisionItems[1].kind,'fold');
});

test('B27 duplicate branch selection shares one read and a failed load can be retried',async t=>{
  const gate=Promise.withResolvers();
  let attempts=0;
  const {revision,calls}=await fixture(t,{readBranch:id=>attempts++===0?gate.promise:payload(id)});
  const a=revision.selectBranch('g','old'), b=revision.selectBranch('g','old');
  gate.reject(new Error('offline'));
  assert.deepEqual(await Promise.all([a,b]),[false,false]);
  assert.deepEqual(calls,[branchURL('old')]);
  assert.equal(revision.branchLoading,false);
  assert.equal(await revision.retrySelectedBranch(),true);
  assert.deepEqual(calls,[branchURL('old'),branchURL('old')]);
});

test('B27 the actual process header exposes archived steps only and keeps the main disclosure state intact',async t=>{
  const {model,view,revision,select,calls}=await fixture(t);
  model.messages=model.renderedMessages;
  view.openProcesses=['a-shared'];
  view.syncTimeline();
  assert.equal(view.lines.find(l=>l.message?.work)?.message.work.inspectionSteps[0].kind,'fold');
  await select('old');
  assert.equal(view.lines.some(l=>l.message?.work),false);
  assert.deepEqual(calls,[branchURL('old')]);
  view.toggleProcess(view.lines.find(l=>l.processReply).processReply);
  await tick();
  view.syncTimeline();
  const step=view.lines.find(l=>l.message?.work)?.message.work.inspectionSteps[0];
  assert.equal(step?.kind,'tool');
  assert.equal(step?.result?.text,'old details');
  revision.returnToCurrentBranch();
  view.syncTimeline();
  assert.deepEqual(view.openProcesses,['a-shared']);
  assert.equal(view.lines.find(l=>l.message?.work)?.message.work.inspectionSteps[0].kind,'fold');
  assert.deepEqual(calls,[branchURL('old'),branchURL('old',false)]);
});
