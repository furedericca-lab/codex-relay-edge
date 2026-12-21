import test from 'node:test'
import assert from 'node:assert/strict'
import os from 'node:os'
import path from 'node:path'
import * as fs from 'node:fs/promises'
import {bridge,installProfile,removeProfile,profileText,endpoint} from '../plugin/worker.mjs'
const key='T'.repeat(40)
function lab(){
 const db=new Map(),calls=[];let binary=false,active,stopped=0
 const orca={host:{async call(method,{key:k,value}={}){
  calls.push(method)
  assert(method.startsWith('storage.'))
  if(method==='storage.get')return {value:db.get(k)??null}
  if(method==='storage.set')db.set(k,value)
  if(method==='storage.delete')db.delete(k)
 }}}
 const io={supported:()=>true,home:s=>s||'local-home',binary:async install=>(binary||=!!install)?'binary':undefined,install:async()=>{},remove:async()=>{},removeBinary:async()=>{binary=false},
  control:async(_,{op,config,gateway})=>{
   if(op==='start'&&!active){assert(gateway);active={status:'running',endpoint:config.remote,instance:'a',mode:'direct'}}
   if(op==='save_connection'){if(config.key!==key)throw Error('pair_auth_failed');active.hasKey=true}
   if(op==='enable'||op==='disable')active.mode=op==='enable'?'compressed':'direct'
   if(op==='stop'){active=null;stopped++}
   return {ok:true,state:active||{status:'stopped'}}
  }}
 return {db,calls,io,orca,newWorker:()=>bridge(orca,io),get stopped(){return stopped}}
}
test('one switch, no secrets in Orca, failed rotation preserves settings',async()=>{
 const l=lab(),a=l.newWorker(),remote='https://example.invalid'
 const x=await a('install',{remote,key})
 assert.equal(x.state.mode,'compressed')
 assert(!JSON.stringify([x,[...l.db]]).includes(key))
 const b=l.newWorker()
 assert.equal((await b('disable')).state.mode,'direct')
 await assert.rejects(b('save',{remote,key:'z'.repeat(32)}),/pair_auth_failed/)
 assert.equal((await b('enable')).state.mode,'compressed')
 await assert.rejects(b('install',{remote:'https://other.invalid'}),/endpoint_changed/)
 await b('stop');assert.equal((await b('start')).state.status,'running')
 assert.equal((await b('remove')).state.status,'not_installed')
 assert.equal(l.db.size,0)
})
test('incomplete profile metadata does not leak undefined settings into panel replies',async()=>{
 const l=lab()
 l.db.set('settings',{revision:1})
 const result=await l.newWorker()('status')
 assert.equal(result.config,null)
 assert.deepEqual(JSON.parse(JSON.stringify(result)),result)
})
test('invalid key, initial rejection and unsupported hosts fail closed',async()=>{
 const l=lab(),a=l.newWorker(),remote='https://example.invalid'
 await assert.rejects(a('install',{remote,key:'bad'}),/invalid_pair_key/)
 await assert.rejects(a('install',{remote,key:'z'.repeat(40)}),/pair_auth_failed/)
 assert.equal(l.stopped,1)
 assert.equal(l.db.size,0)
 l.io.supported=()=>false;await assert.rejects(a('status'),/native_host_required/)
})
test('invalid peer URLs rejected, no double prefix or credentials',()=>{for(const i of ['http://t','https://a:b@host/x','https://t/v1','https://t/?b=1','https://t/?x','https://t/#test'])assert.throws(()=>endpoint(i));for(const i of ['https://t','https://t/','https://t/v1/compress/'])assert.equal(endpoint(i),'https://t/v1/compress')})
test('preserve default config and a preexisting or edited opt-in profile',async()=>{const d=await fs.mkdtemp(path.join(os.tmpdir(),'orca-profile-'));try{const def=path.join(d,'config.toml'),f=path.join(d,'codex-relay.config.toml');await fs.writeFile(def,'# keep all existing settings\r\n');await fs.writeFile(f,'not ours');await assert.rejects(installProfile(d,'MODEL_KEY'),/profile_conflict/);assert.equal(await fs.readFile(f,'utf8'),'not ours');await fs.unlink(f);await Promise.all([installProfile(d,'MODEL_KEY'),installProfile(d,'MODEL_KEY')]);assert.equal(await fs.readFile(f,'utf8'),profileText('MODEL_KEY'));await fs.appendFile(f,'# user edit\n');await assert.rejects(removeProfile(d,'MODEL_KEY'),/profile_changed/);await fs.writeFile(f,profileText('MODEL_KEY'));await removeProfile(d,'MODEL_KEY');assert.equal(await fs.readFile(def,'utf8'),'# keep all existing settings\r\n');assert.deepEqual(await fs.readdir(d),['config.toml'])}finally{await fs.rm(d,{recursive:true,force:true})}})

import {nativeTarget} from '../plugin/native.mjs'
test('WSL uses Linux; no SSH or macOS launch',async()=>{const win=nativeTarget('win32','x64',{LOCALAPPDATA:'C:\\Local'},'',''),linux=nativeTarget('linux','x64',{},'6.1','/home/test')
 assert.equal(nativeTarget('darwin','arm64',{},'','/tmp'),null);assert.equal(nativeTarget('linux','x64',{WSL_DISTRO_NAME:'Ubuntu'},'5.15-Microsoft','/tmp').name,'linux-x64');assert(!win.validPath('\\\\ssh\\host'));assert(linux.validPath('/home/test/w'))
 for(const obj of [win,linux]){const l=lab();l.io.target=obj;assert.equal((await l.newWorker()('install',{remote:'https://test.invalid',key})).platform,obj.name);let row={id:'w',hostId:'remote',path:obj==win?'C:\\x':'/home/test/w',name:'test'};let launched;const host=l.orca.host.call.bind(l.orca.host);l.orca.host.call=async(k,p)=>{if(k==='workspace.readContext')return {workspaceId:'w'};if(k==='workspace.list')return {workspaces:[row]};if(k==='terminal.create'){launched=p;return {terminalId:'t'}}return host(k,p)};await assert.rejects(l.newWorker()('openCodex'),/local_workspace_required/);assert(!launched);row.hostId='local';assert.equal((await l.newWorker()('openCodex')).openedWorkspace,'test');assert.equal(launched.command,obj.command);await l.newWorker()('stop');await assert.rejects(l.newWorker()('openCodex'),/not_running/)}
})

test('supervised process controls survive reload and never launch a second peer',async()=>{
 const l=lab(),worker=l.newWorker(),actions=[]
 await worker('install',{remote:'https://example.invalid',key})
 let state={status:'running',supervised:true,instance:'a',mode:'compressed'}
 l.io.control=async(_,{op})=>{assert.equal(op,'status');return {state}}
 l.io.service=async()=>async()=>{
  const stop=state.supervised
  actions.push(stop?'stop':'start')
  state=stop?{status:'stopped'}:{status:'running',supervised:true,instance:'b',mode:'compressed'}
 }
 await assert.rejects(worker('stop',{service:true,instance:'old'}),/instance_changed/)
 await assert.rejects(worker('remove'),/supervised/)
 const stopped=await worker('stop',{service:true,instance:'a'})
 assert.equal(stopped.state.status,'stopped')
 assert.equal(stopped.service,true)
 assert.equal(stopped.config,null)
 const next=l.newWorker()
 await assert.rejects(next('install',{key}),/supervised/)
 const restarted=await next('start',{service:true})
 assert.equal(restarted.state.instance,'b')
 assert.equal(restarted.state.mode,'compressed')
 l.io.service=async()=>null
 await assert.rejects(next('stop',{service:true,instance:'b'}),/supervised/)
 assert.deepEqual(actions,['stop','start'])
})
