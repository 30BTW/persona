import assert from 'node:assert/strict';
import test from 'node:test';
import {readFileSync} from 'node:fs';
import * as share from '../entry/src/main/ets/core/AgentSharing.ts';

import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  }
});

const {phoneSettingsLink}=await import('../entry/src/main/ets/core/PhoneSettingsNavigation.ts');
const {conversationHeaderLayout}=await import('../entry/src/main/ets/core/ConversationPlacements.ts');

const available = {can_share:true, snapshot_id:'s', snapshot_version:'v', complete:true,
  expires_at:'2099-01-01T00:00:00Z', messages:[{role:'user', message_id:'1', text:'Hello'}]};
const ready = {ready:true, can_edit:true, origin:'https://share.example.test', source:'settings'};
const missing = {ready:false, can_edit:true, origin:'', source:''};
const call = (rows, kind='assistant') => share.readShareOpening(kind,'desk','room 1',async (path,site) => {
  if (site) assert.equal(path,'/api/v1/sharing/site');
  const item=site ? rows[2] : path.includes('share-catalog') ? rows[1] : rows[0];
  if (item instanceof Error) throw item;
  return item;
});
const failure = (code,status=403) => Object.assign(new Error(code),{status,code});
const codes = value => value.missing.map(step=>step.code);

test('preview preserves exact owner text, Markdown punctuation and folder names', () => {
  const text='  1) render_markdown\n2) ~/dir\nfind . -not -path \u0027*/.*\u0027\n';
  const parsed=share.parseShareCatalog({...available,messages:[{message_id:'x',role:'user',text}]});
  assert.equal(parsed.messages[0].text,text);
  assert.equal(share.compactShareSnippet(text),text);
  assert.equal(share.compactShareExcerpt('**render_markdown**\n~/dir'), '**render_markdown**\n~/dir');
  assert.equal(share.sanitizeShareMarkdown('[no](javascript:alert(1))').includes('javascript:'),false);
});

test('both kinds start links, catalog and unscoped address reads together and keep separate fixes',async () => {
  for (const kind of ['agent','assistant']) {
    const waiting=Promise.withResolvers(), calls=[];
    const opened=share.readShareOpening(kind,'desk','room 1',async (path,site) => {
      calls.push([path,site]);
      await waiting.promise;
      if (site) return {...missing,can_edit:false,reason:'needs_admin'};
      throw failure('owner_enrollment_required');
    });
    assert.deepEqual(calls,[[share.shareListPath(kind,'desk','room 1'),false],
      [share.shareCatalogPath(kind,'desk','room 1'),false],['/api/v1/sharing/site',true]]);
    waiting.resolve();
    assert.deepEqual(codes(await opened),['device','site']);
  }
});

test('fresh, ready, older hub and partial failures do not discard independent results',async () => {
  const list={shares:[{share_id:'saved',status:'active'}]};
  assert.deepEqual(codes(await call([list,available,missing])),['site']);
  assert.deepEqual(codes(await call([list,available,ready])),[]);
  assert.deepEqual(codes(await call([list,available,failure('route_not_found',404)])),[]);
  assert.deepEqual(codes(await call([list,available,failure('timeout',503)])),['site_read']);
  assert.deepEqual(codes(await call([list,available,{ready:true}])),['site_read']);
  assert.deepEqual(codes(await call([failure('timeout',503),available,ready])),['links']);
  assert.deepEqual(codes(await call([list,{...available,complete:false},ready])),['incomplete']);
  assert.deepEqual(codes(await call([list,{...available,expires_at:'2000-01-01T00:00:00Z'},ready])),['stale']);
  const offline=await call([list,failure('machine_offline',503),missing]);
  assert.deepEqual(codes(offline),['offline','site']);
  assert.equal(offline.shares[0].share_id,'saved');
});

test('only a claimable Agent offers the ownership action, other blocks use plain guidance',async () => {
  const denial={can_share:false,can_claim:true,reason:'ownership_unbound'};
  assert.deepEqual(codes(await call([{shares:[]},denial,ready],'agent')),['claim']);
  assert.deepEqual(codes(await call([{shares:[]},denial,ready])),['ownership']);
  assert.deepEqual(codes(await call([{shares:[]},failure('node_outdated'),ready])),['update']);
  assert.deepEqual(codes(await call([{shares:[]},failure('manager_owner_unbound'),ready])),['ownership']);
  assert.deepEqual(codes(await call([{shares:[]},failure('public_origin_unavailable'),missing])),['site']);
  assert.deepEqual(codes(await call([{shares:[]},available,{...ready,ready:false}])),['viewer']);
});

test('both kinds carry the work choice through preview, create and guarded widening', () => {
  for (const targetKind of ['assistant','agent']) {
    const base={targetKind, includeFuture:false, showTools:true, snapshotId:'s',snapshotVersion:'v',selection:{mode:'all'}};
    const target=share.parseShareMetadata({share_id:'id',revision:3,content_version:7});
    assert.equal(share.buildSharePreviewPayload({...base,operation:'create'}).show_tools,true);
    assert.equal(share.buildShareCreatePayload({...base,expiresInDays:3,insecureTransportAck:true}).show_tools,true);
    assert.equal(share.isWideningShareEdit({...base,target,replacingSelection:false}),true);
    const patch=share.buildSharePatchPayload({...base,expectedRevision:3,expectedContentVersion:7,insecureTransportAck:true});
    assert.equal(patch.show_tools,true);
    assert.equal(patch.expected_content_version,7);
    assert.deepEqual(patch.acknowledgement,{insecure_transport:true});
  }
});

test('edit deadlines use one stable timestamp and respect the original 30 day limit', () => {
  const start='2026-11-01T00:00:00Z', now=Date.parse('2026-11-24T00:00:00Z');
  assert.equal(share.shareExpiry(start,7,now),'2026-12-01T00:00:00.000Z');
  assert.equal(share.shareExpiry(start,7,now+1),'');
  assert.equal(share.shareExpiry(start,30,now),'');
  assert.equal(share.shareExpiry('broken',3,now),'');
  assert.equal(share.shareExpiry(start,0,now),'');
});

test('only an active public share address is eligible for automatic copying', () => {
  const suffix='/share/'+'x'.repeat(64);
  for (const origin of ['https://demo.example.test','http://demo.example.test:8180']) {
    assert.equal(share.copyableShareUrl(origin+suffix,'active'),origin+suffix);
    assert.equal(share.copyableShareUrl(origin+suffix,'expired'),'');
    assert.equal(share.copyableShareUrl(origin+suffix,'revoked'),'');
  }
  for (const raw of ['file://bad'+suffix,'https://person@example.test'+suffix,'https://example.test'+suffix+'?track=1',
    'https://example.test'+suffix+'#open','https://example.test/path','https://example.test'+suffix.slice(0,-1)]) {
    assert.equal(share.copyableShareUrl(raw,'active'),'');
  }
});

const src = name => readFileSync(new URL('../entry/src/main/'+name,import.meta.url),'utf8');
const sheetText=src('ets/components/AgentSharingSheet.ets');
const siteText=src('ets/components/SharingAddress.ets');
const sampleLink='https://share.example.test/share/'+'z'.repeat(64);
const active={share_id:'saved', public_url:sampleLink, status:'active', revision:4, content_version:9,
  created_at:new Date(Date.now()-86400000).toISOString(), expires_at:new Date(Date.now()+86400000).toISOString()};
const tick=()=>new Promise(resolve=>setImmediate(resolve));
function host(kind='conversation'){
  const writes=[],calls=[],dialogs=[],copied=[],notices=[];
  const context={...share,Scroller:class {},tr:key=>key,util:{generateRandomUUID:()=> 'request'},
    Wire:{object:(v,key)=>v[key]??{},text:(v,key,other)=>v[key]??other,payload:(keys,values)=>Object.fromEntries(keys.map((k,i)=>[k,values[i]]))},
    pasteboard:{createData:(type,text)=>text,getSystemPasteboard:()=>({setData:async text=>copied.push(text)})},
    Haptics:{success(){},error(){}},Colors:{danger:'danger'},toastCenter:{success:t=>notices.push(t),error:t=>notices.push(t)}};
  const build=(source,start,end)=>{
    const code=source.slice(source.indexOf(start),source.indexOf(end,source.indexOf(start)))
      .replace(/@Local\s+/g,'').replace(/^\s*@Monitor\(.*?\)\s*$/gm,'');
    return new (new Function(...Object.keys(context),'return '+stripTypeScriptTypes('class Host { '+code+' }',{mode:'transform'}))(...Object.values(context)))();
  };
  const sheet=build(sheetText,'  @Local private phase:', '  @Builder guidanceCard');
  const address=build(siteText,'  @Local private site', '  build()');
  const row={kind,machine:'desk',session:'room 1',manager:'m',key:()=>kind+'-first'};
  const reply=(path)=>path===share.SHARING_SITE_PATH?ready:path.includes('share-catalog')?available:{shares:[]};
  const repo={read:reply,write:async()=>({share:active,public_url:sampleLink}),async call(path,method,body,op,admit,_a,_b,_c,_d,headers){
    if(admit && !admit())throw Error('stale');
    calls.push({path,method,body,headers});
    if(method==='GET')return repo.read(path);
    writes.push({path,method,body,headers,admit});return repo.write(path,body);
  },async requestDirect(path,method,body,_,headers){
    writes.push({path,method,body,headers});return repo.write(path,body);
  }};
  const model={repo:()=>repo,viewerRole:'full',scope:()=>model.profile.manager,connected:true,selected:row,
    profile:{id:'test',manager:'m'},machines:[],managers:[],connectionGeneration:()=>1,owns:(gen,scope)=>gen===1&&scope===model.scope()};
  Object.assign(sheet,{sessionRow:row,model,mounted:true,getUIContext:()=>({showAlertDialog:args=>dialogs.push(args)})});
  sheet.sameDestination=sheet.captureDestination();
  Object.assign(address,{model,active:true,live:true,onSaving(){},onSaved(){}});
  return {sheet,model,repo,calls,writes,dialogs,notices,copied,address,reply};
}

for (const kind of ['conversation','session']) {
  test(kind+' checks all three reads, omits the manager only on the Hub setting and copies one new link', async()=>{
    const {sheet,repo,calls,writes,copied,reply}=host(kind);
    repo.read=path=>path===share.SHARING_SITE_PATH?{...ready,http:true}:reply(path);
    await sheet.loadInitial();
    assert.equal(sheet.phase,'form');
    assert.deepEqual(calls.map(entry=>entry.headers['X-Persona-Manager']),['m','m','']);
    assert.equal(sheet.showTools,false);assert.equal(sheet.includeFuture,false);assert.equal(sheet.lifetimeDays,3);
    assert.equal(sheet.linkSettings,false);assert.equal(sheet.needsHttpRiskAck(),true);
    assert.equal(sheet.canCreateNow(),true);
    sheet.showTools=true;
    await Promise.all([sheet.createShareLink(),sheet.createShareLink()]);
    assert.equal(writes.length,1);
    assert.equal(writes[0].path,'/api/v1/'+(kind==='session'?'agent':'assistant')+'-shares');
    assert.deepEqual(writes[0].body.acknowledgement,{insecure_transport:true});
    assert.equal(writes[0].body.show_tools,true);
    assert.deepEqual(copied,[sampleLink]);
    assert.equal(sheet.phase,'list');assert.equal(sheet.activeLinks().length,1);
    assert.equal(sheet.createdId,'saved');
  });
}
test('no form during missing requirements, claim only the offered session, refresh after success',async()=>{
  const {sheet,repo,writes,reply}=host('session');
  repo.read=path=>path.includes('share-catalog')?{can_share:false,reason:'ownership_unbound',can_claim:true}:
    path===share.SHARING_SITE_PATH?missing:reply(path);
  await sheet.loadInitial();
  assert.deepEqual(codes(sheet),['claim','site']);assert.equal(sheet.phase,'list');
  await sheet.createShareLink();assert.deepEqual(writes,[]);
  repo.read=reply;await sheet.confirmOwnershipClaim();
  assert.equal(writes[0].path,'/api/v1/sessions/desk/room%201/ownership-claim');
  assert.deepEqual(writes[0].body,{confirmed:true});assert.equal(sheet.phase,'form');
});

test('an old opening result or a late created link cannot cross the active destination',async()=>{
  for(const point of ['opening','creating']){
    const {sheet,model,repo,reply,copied,notices,writes}=host();
    const pending=Promise.withResolvers();
    if(point==='opening')repo.read=()=>pending.promise;
    else repo.write=()=>pending.promise;
    const load=sheet.loadInitial();
    if(point==='creating')await load;
    const task=point==='creating'?sheet.createShareLink():load;
    model.selected={key:()=> 'other'};
    pending.resolve(point==='opening'?{...available,...ready,shares:[active]}:{share:active,public_url:sampleLink});
    await task;await tick();
    assert.deepEqual(copied,[]);assert.deepEqual(notices,[]);assert.equal(sheet.shares.length,0);
    if(writes.length)assert.equal(writes[0].admit(),false);
    repo.read=reply;
  }
});

test('an open sheet cannot reuse a link or start a write after changing owners or managers with the same chat key',async()=>{
  for(const mode of ['owner','scope','row','reconnect']) {
    const {model,sheet,writes,copied}=host();
    sheet.aboutToAppear();
    await tick();
    assert.equal(sheet.canCreateNow(),true);
    if(mode==='owner')sheet.model={...model};
    if(mode==='scope')model.profile.manager='new';
    if(mode==='row')model.selected=sheet.sessionRow={...model.selected,manager:'new'};
    if(mode==='reconnect')model.owns=()=>false;
    assert.equal(sheet.canCreateNow(),false,mode);
    await sheet.createShareLink();
    await sheet.copyUrlText(sampleLink);
    assert.deepEqual(writes,[]);assert.deepEqual(copied,[]);
  }
});

test('refusing an untrusted link never calls the clipboard, including after a successful creation response',async()=>{
  const {sheet,repo,copied}=host();await sheet.loadInitial();
  repo.write=async()=>({share:active,public_url:'https://wrong.example/upload'});
  await sheet.createShareLink();assert.equal(sheet.errorCode,'invalid_response');assert.deepEqual(copied,[]);
});

test('stopping one link requires a single confirmation, uses its revision and keeps older links folded',async()=>{
  const {sheet,repo,reply,writes,dialogs}=host();
  repo.read=path=>path.includes('shares?')?{shares:[active,{...active,share_id:'old',status:'expired'}]}:reply(path);
  await sheet.loadInitial();assert.equal(sheet.phase,'list');assert.equal(sheet.activeLinks().length,1);
  assert.equal(sheet.showOld,false);assert.equal(sheet.oldLinks().length,1);
  sheet.confirmRevokeShare(active);
  assert.equal(dialogs.length,1);assert.deepEqual(writes,[]);
  repo.read=reply;repo.write=async()=>({share_id:'saved',revision:5,status:'revoked'});
  dialogs[0].secondaryButton.action();await tick();
  assert.equal(writes[0].method,'DELETE');assert.deepEqual(writes[0].body,{expected_revision:4});
  assert.equal(sheet.activeLinks().length,0);
});

test('edit Keep omits expiry, extending needs both version guards and a press on HTTP',async()=>{
  const {sheet,repo,writes,reply}=host();
  repo.read=path=>path.endsWith('/saved')?{share:active,can_widen:true}:path.includes('/messages?')?
    {revision:4,content_version:9,messages:[]}:path===share.SHARING_SITE_PATH?{...ready,http:true}:reply(path);
  await sheet.loadInitial();await sheet.openEditShare(share.parseShareMetadata(active));await tick();
  assert.equal(sheet.editDays,0);assert.equal(sheet.hasPendingEditChanges(),false);
  sheet.selectExpiry(30);assert.equal(sheet.editDays,0);
  sheet.selectExpiry(7);assert.equal(sheet.isEditingWidening(),true);
  const expected=sheet.editExpiry;await sheet.saveEditedShare();
  assert.equal(writes[0].body.expected_content_version,9);
  assert.equal(writes[0].body.expected_revision,4);
  assert.equal(writes[0].body.expires_at,expected);
  assert.deepEqual(writes[0].body.acknowledgement,{insecure_transport:true});
  await sheet.openEditShare(share.parseShareMetadata(active));await tick();sheet.openAt='latest';
  await sheet.saveEditedShare();assert.ok(!('expires_at' in writes[1].body));assert.ok(!('acknowledgement' in writes[1].body));
});

test('address settings reject read-only and demo contexts, save only once without a manager and ignore late results',async()=>{
  const {model,address,repo,writes,notices,calls}=host();
  address.initial=share.parseSharingSite({...missing,can_edit:false});
  await address.open();address.address='site.example.test';await address.save();assert.deepEqual(writes,[]);
  address.initial=undefined;await address.open();assert.equal(calls[0].headers['X-Persona-Manager'],'');
  address.address='other.example.test';model.demo=true;await address.save();assert.deepEqual(writes,[]);
  model.demo=false;
  const late=Promise.withResolvers();repo.write=()=>late.promise;
  const save=address.save();await address.save();
  assert.equal(writes.length,1);assert.deepEqual(writes[0],{path:share.SHARING_SITE_PATH,method:'PUT',body:{origin:'other.example.test'},headers:{'X-Persona-Manager':''}});
  model.profile.manager='other';late.resolve({...ready,origin:'https://other.example.test'});await save;
  assert.equal(address.site.origin,ready.origin);assert.deepEqual(notices,[]);
});

test('address corrections stay editable on rejected writes and read back the returned site on success',async()=>{
  const {address,repo}=host();
  address.initial=share.parseSharingSite(missing);await address.open();address.address='share.example.test';
  for(const code of ['site_invalid','site_conflict','site_same_as_app','site_needs_admin','site_private_address','site_member_hub','site_config']){
    repo.write=async()=>{throw failure(code,400)};await address.save();
    assert.equal(address.error,share.shareSiteError(code));assert.equal(address.busy,false);assert.equal(address.address,'share.example.test');
  }
  repo.write=async()=>ready;await address.save();assert.equal(address.site.ready,true);assert.equal(address.address,ready.origin);
});
test('a Persona header can offer Share, Agent defaults to More and the same sheet uses the active detail owner',()=>{
  for(const form of ['compact','regular']){
    assert.ok(conversationHeaderLayout(undefined,form,true).pinned.includes('core/conversation.share'));
    assert.equal(conversationHeaderLayout(undefined,form).visibility.get('core/conversation.share'),'more');
  }
  assert.equal(phoneSettingsLink('sharing_links'),'sharing_links');
  const index=src('ets/pages/Index.ets');
  assert.match(index,/agentShareOwner: this.detailModel/);
  assert.equal(index.match(/SharingAddressSettings\(\{/g).length,2);
  assert.match(src('ets/components/RemovalActions.ets'),/sheets\.unshift\(\{\s*title: tr\('share_action_share'\)/);
  assert.match(sheetText,/if \(m\.role === 'user'\)/);
  assert.doesNotMatch(sheetText,/ToggleType\.Checkbox/);
});
test('four resource sets cover the same steps and keep guidance customer-facing',()=>{
  let keys;
  for(const locale of ['base','en_US','zh_CN','ja_JP']){
    const entries=JSON.parse(src('resources/'+locale+'/element/sharing_links.json')).string;
    const names=entries.map(item=>item.name).sort();
    assert.equal(names.length,new Set(names).size);
    if(keys)assert.deepEqual(names,keys);else keys=names;
    for(const item of entries){
      assert.ok(item.value.trim());
      assert.doesNotMatch(item.value,/enroll|verified owner|primary hub|trusted administrator/i);
    }
  }
});
