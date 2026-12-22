import {createHash} from 'node:crypto'
import {spawn} from 'node:child_process'
import {constants} from 'node:fs'
import * as fs from 'node:fs/promises'
import os from 'node:os'
import path from 'node:path'
import {fileURLToPath} from 'node:url'

import {currentTarget,userGateway} from './native.mjs'

export const VERSION='0.2.8'
const here=path.dirname(fileURLToPath(import.meta.url))
const profile='codex-relay.config.toml'
const of=(code)=>Object.assign(new Error(code),{code})
const absent=e=>e.code==='ENOENT'
export function endpoint(input){
 let u;try{u=new URL(input)}catch{throw of('invalid_endpoint')}
 if(u.protocol!=='https:'||!u.hostname||u.username||u.password||u.search||u.hash||!['','/','/v1/compress','/v1/compress/'].includes(u.pathname))throw of('invalid_endpoint')
 return u.origin+'/v1/compress'
}
const pairingKey=s=>typeof s==='string'&&/^(?:[A-Za-z0-9_-]{32,128}|cre3\.[A-Za-z0-9_-]{86})$/.test(s)
export function envName(s){if(!/^[A-Za-z_][A-Za-z0-9_]{0,95}$/.test(s))throw of('invalid_model_env');return s}
export function profileText(name){return '# Managed by Codex Relay Edge. Select with: codex --profile codex-relay\nmodel_provider = "codex_relay_edge"\n\n[model_providers.codex_relay_edge]\nname = "Codex Relay Edge"\nbase_url = "http://127.0.0.1:8792/v1/compress"\nwire_api = "responses"\nsupports_websockets = false\nenv_key = "'+envName(name)+'"\n'}
async function checkFile(f){const s=await fs.lstat(f);if(!s.isFile()||s.isSymbolicLink())throw of('file_conflict')}
async function exact(f,data){try{await checkFile(f);return (await fs.readFile(f,'utf8'))===data}catch(e){if(absent(e))return false;throw e}}
export async function installProfile(dir,name){
 const f=path.join(dir,profile),data=profileText(name);await fs.mkdir(dir,{recursive:true})
 if(await exact(f,data))return
 // Publish a fully-written file without replacing an existing user profile.
 const tmp=await fs.mkdtemp(path.join(dir,'.relay-profile-'));const staged=path.join(tmp,'new')
 try{await fs.writeFile(staged,data,{flag:'wx',mode:0o600});try{await fs.link(staged,f)}catch(e){if(e.code==='EEXIST'&&await exact(f,data))return;throw of('profile_conflict')}}
 finally{await fs.unlink(staged).catch(()=>{});await fs.rmdir(tmp).catch(()=>{})}
}
export async function removeProfile(dir,name){const f=path.join(dir,profile);try{await checkFile(f)}catch(e){if(absent(e))return;throw e};if(!await exact(f,profileText(name)))throw of('profile_changed');await fs.unlink(f)}
async function hash(f){await checkFile(f);return createHash('sha256').update(await fs.readFile(f)).digest('hex')}
export function controller(exe,cmd){
 return new Promise((resolve,reject)=>{
 const p=spawn(exe,['control'],{shell:false,windowsHide:true,stdio:['pipe','pipe','ignore']});let n=0,parts=[]
 const timer=setTimeout(()=>{p.kill();reject(of('controller_timeout'))},14000)
 p.once('error',()=>{clearTimeout(timer);reject(of('launch_failed'))});p.stdin.on('error',()=>{});p.stdout.on('data',b=>{n+=b.length;if(n>65536){p.kill();reject(of('invalid_reply'))}else parts.push(b)})
 p.once('close',()=>{clearTimeout(timer);try{const a=JSON.parse(Buffer.concat(parts).toString('utf8'));if(a.ok!==true){throw of(/^[a-z_]{1,50}$/.test(a.code)?a.code:'control_failed')}resolve(a)}catch(e){reject(of(/^[a-z_]{1,50}$/.test(e.code)?e.code:'invalid_reply'))}})
 p.stdin.end(JSON.stringify(cmd)+'\n')
 })
}
export function bridge(orca,io){
 const host=(k,v)=>orca.host.call(k,v);const read=async k=>(await host('storage.get',{key:k})).value
 const write=(k,v)=>host('storage.set',{key:k,value:v})
 async function settings(){
  const c=await read('settings')
  return c?.home&&c.modelEnv?{modelEnv:c.modelEnv,home:c.home}:null
 }
 let queue=Promise.resolve()
 async function run(op,arg={}){
  if(!io.supported())throw of('native_host_required')
  if(op==='status')return result()
  const c=await settings()
  const exe=await io.binary(op==='install')
  if(!exe)throw of('install_required')
  const control=(op,fields={})=>io.control(exe,{op,...fields})
  let before
  if(['start','stop','install','remove'].includes(op)){
   before=(await control('status')).state
   const service=await io.service?.(exe,before)
   if(service||arg.service||before.supervised){
    if(!service||(op!=='start'&&op!=='stop'))throw of('supervised')
    const starting=op==='start'
    if(starting?before.status!=='stopped':!before.supervised||arg.instance!==before.instance)throw of('instance_changed')
    await service().catch(()=>{throw of('service_failed')})
    // systemd can report "active" before the verified control socket is ready.
    for(let i=0;i<30;i++){
     const next=(await control('status')).state
     if(starting?next.supervised&&next.status==='running':next.status==='stopped')return result()
     await new Promise(resolve=>setTimeout(resolve,100))
    }
    throw of('service_failed')
   }
  }
  if(op==='install'||op==='start'){
   const remote=op==='install'?endpoint(arg.remote):''
   if(op==='install'&&before.endpoint&&before.endpoint!==remote)throw of('endpoint_changed')
   const home=io.home(arg.home||c?.home||'')
   const modelEnv=envName(arg.modelEnv||c?.modelEnv||'OPENAI_API_KEY')
   if(c&&(home!==c.home||modelEnv!==c.modelEnv))throw of('remove_before_changing_profile')
   if(arg.key&&!pairingKey(arg.key))throw of('invalid_pair_key')
   const {state}=await control('start',{gateway:true,config:{remote}})
   try{
    if(op==='install'&&state.endpoint!==remote)throw of('endpoint_changed')
    if(op==='install'&&arg.key)await control(arg.pair===true?'pair_connection':'save_connection',{instance:state.instance,config:{remote,key:arg.key}})
    if(!state.supervised){
     await io.install(home,modelEnv)
     await write('settings',{home,modelEnv})
    }
    if(op==='install'&&arg.key)await control('enable',{instance:state.instance})
   }catch(e){
    if(before.status==='stopped'&&!state.supervised)await control('stop',{instance:state.instance}).catch(()=>{})
    throw e
   }
   return result()
  }
  if(op==='authorizeLegacy'){await control('authorize_legacy',{instance:arg.instance});return result()}
  if(op==='enableEncryption'){await control(arg.pair===true?'pair_connection':'enable_encryption',{instance:arg.instance});return result()}
  if(op==='save'){
   if(!pairingKey(arg.key))throw of('invalid_pair_key')
   const remote=endpoint(arg.remote)
   await control(arg.pair===true?'pair_connection':'save_connection',{instance:arg.instance,config:{remote,key:arg.key}})
   return result()
  }
  if(['enable','disable','probe'].includes(op)){
   await control(op,{instance:arg.instance})
   return result()
  }
  if(op==='remove'||op==='stop'){
   if(arg.instance&&arg.instance!==before.instance)throw of('instance_changed')
   await control('stop',{instance:before.instance})
   if(op==='remove'){
    if(c)await io.remove(c.home,c.modelEnv)
    await host('storage.delete',{key:'settings'})
    await io.removeBinary()
   }
   return result()
  }
  if(op==='openCodex'){
   const s=(await io.control(exe,{op:'status'})).state;if(s.status!=='running')throw of('not_running')
   const ctx=await host('workspace.readContext',{}), list=await host('workspace.list',{})
   const row=list.workspaces.find(x=>x.id===ctx?.workspaceId)
   if(!row||!['local',null].includes(row.hostId)||!io.target.validPath(row.path))throw of('local_workspace_required')
   // Fixed command; never put a path, token, or user-supplied string in shell syntax.
   await host('terminal.create',{workspaceId:row.id,title:'Codex · Relay',command:io.target.command});return {...await result(),openedWorkspace:String(row.name||'本機工作區').slice(0,120)}
  }
  throw of('unknown_operation')
 }
 async function result(){
  const exe=await io.binary(false)
  const state=exe?(await io.control(exe,{op:'status'})).state:{status:'not_installed',remote:'untested',events:[]}
  const service=!!(exe&&await io.service?.(exe,state))
  const config=state.supervised||service?null:await settings()
  return {config,state,service,platform:io.target?.name||null,pluginVersion:VERSION}
 }
 // Serialize changes from overlapping requests; status never implicitly starts a relay.
 return (op,input)=>{if(op==='status')return run(op);const task=queue.then(()=>run(op,input??{}));queue=task.catch(()=>{});return task}
}
export default function activate(orca){
 const target=currentTarget(),supported=()=>!!target
 const app=target?path.join(target.folder,target.name,VERSION):null
 let verified=null
 const binary=async install=>{
  const dest=path.join(app,target.file),src=path.join(here,'bin',target.file);const bundle=JSON.parse(await fs.readFile(path.join(here,'bundle.json'),'utf8'));if(bundle.target!==target.name||bundle.version!==VERSION)throw of('wrong_package');const expected=bundle.sha256
  if(!/^[a-f0-9]{64}$/.test(expected))throw of('bad_bundle')
  try{const st=await fs.lstat(dest,{bigint:true});if(!st.isFile()||st.isSymbolicLink())throw of('file_conflict')
   const stamp=[st.dev,st.ino,st.size,st.mtimeNs,st.ctimeNs,expected].join(':')
   if(verified!==stamp){if(await hash(dest)!==expected)throw of('executable_changed');verified=stamp}return dest}catch(e){if(!absent(e))throw e}
  if(!install)return null;if(await hash(src)!==expected)throw of('bad_bundle')
  await fs.mkdir(app,{recursive:true,mode:0o700});for(const dir of [target.folder,path.dirname(app),app]){const st=await fs.lstat(dir);if(!st.isDirectory()||st.isSymbolicLink()||(process.platform==='linux'&&(st.uid!==process.getuid()||(st.mode&0o022)!==0)))throw of('unsafe_install_directory')}
  // Copy to a private temporary file and publish with no replacement; concurrent workers never see partial executables.
  const tmp=await fs.mkdtemp(path.join(app,'.install-'));const stage=path.join(tmp,target.file);try{await fs.copyFile(src,stage,constants.COPYFILE_EXCL);await fs.chmod(stage,0o700);if(await hash(stage)!==expected)throw of('bad_bundle');try{await fs.link(stage,dest)}catch(e){if(e.code!=='EEXIST')throw e}}finally{await fs.unlink(stage).catch(()=>{});await fs.rmdir(tmp).catch(()=>{})}
  if(await hash(dest)!==expected)throw of('executable_changed');return dest
 }
 const call=bridge(orca,{supported,target,binary,control:controller,service:userGateway,install:installProfile,remove:removeProfile,home(s){
   const h=s||process.env.CODEX_HOME||path.join(os.homedir(),'.codex')
   if(!target.validPath(h))throw of('invalid_local_codex_home');return path.normalize(h)
 },async removeBinary(){const exe=await binary(false);if(exe)for(let n=0;;n++){try{await fs.unlink(exe);break}catch(e){if(n===25||!['EBUSY','EPERM'].includes(e.code))throw e;await new Promise(r=>setTimeout(r,100))}}}})
 for(const op of ['status','install','save','enableEncryption','authorizeLegacy','openCodex','start','stop','enable','disable','probe','remove'])orca.panels.handle(op,async(input)=>{try{return {ok:true,...await call(op,input||{})}}catch(e){return {ok:false,code:/^[a-z_]{1,60}$/.test(e.code)?e.code:'operation_failed'}}})
}
