import {createHash} from 'node:crypto'
import {spawn} from 'node:child_process'
import {constants} from 'node:fs'
import * as fs from 'node:fs/promises'
import os from 'node:os'
import path from 'node:path'
import {fileURLToPath} from 'node:url'

import {currentTarget} from './native.mjs'

export const VERSION='0.1.0'
const here=path.dirname(fileURLToPath(import.meta.url))
const profile='codex-relay.config.toml'
const of=(code)=>Object.assign(new Error(code),{code})
const absent=e=>e.code==='ENOENT'
export function endpoint(input){
 let u;try{u=new URL(input)}catch{throw of('invalid_endpoint')}
 if(u.protocol!=='https:'||!u.hostname||u.username||u.password||u.search||u.hash||!['','/','/v1/compress','/v1/compress/'].includes(u.pathname))throw of('invalid_endpoint')
 return u.origin+'/v1/compress'
}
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
 const write=(k,v)=>host('storage.set',{key:k,value:v});const vault=async k=>(await host('secrets.get',{key:k})).value
 const lockedKey=async k=>{if((await host('secrets.protection',{})).status!=='os-keyring')throw of('os_keyring_unavailable');return k}
 const secretKey=rev=>'remote-key-'+rev;let queue=Promise.resolve()
 async function meta(){return (await read('settings'))||null}
 async function save(input){const old=await meta();const remote=endpoint(input.remote||old?.remote||'');const env=envName(input.modelEnv||old?.modelEnv||'OPENAI_API_KEY')
  const home=io.home(input.home||old?.home||'');if(old&&(home!==old.home||env!==old.modelEnv))throw of('remove_before_changing_profile')
  let k=input.key;if(!k&&old){k=await vault(secretKey(old.revision))}if(!/^[A-Za-z0-9_-]{32,128}$/.test(k||''))throw of('invalid_pair_key')
  if(old&&!input.key&&old.remote===remote)return old
  await lockedKey(k);const revision=(old?.revision||0)+1;await host('secrets.set',{key:secretKey(revision),value:k})
  const c={remote,revision,modelEnv:env,home};try{await write('settings',c)}catch(e){await host('secrets.delete',{key:secretKey(revision)}).catch(()=>{});throw e}
  if(old)await host('secrets.delete',{key:secretKey(old.revision)}).catch(()=>{});return c}
 async function secretConfig(c){if(!c)throw of('settings_required');const k=await vault(secretKey(c.revision));if(!k)throw of('missing_pair_key');return {remote:c.remote,key:k,revision:c.revision}}
 async function run(op,arg={}){
  if(!io.supported())throw of('native_host_required')
  if(op==='save'){await save(arg);return result()}
  if(op==='install'){
   const c=await save(arg);const exe=await io.binary(true);await io.install(c.home,c.modelEnv)
   let a=await io.control(exe,{op:'start',config:await secretConfig(c)});if(a.state.revision!==c.revision)a=await io.control(exe,{op:'apply',config:await secretConfig(c)})
   await io.control(exe,{op:'probe'});return result()
  }
  if(op==='status')return result()
  const c=await meta(),exe=await io.binary(false)
  if(op==='remove'){
   if(exe)await io.control(exe,{op:'stop'});if(c)await io.remove(c.home,c.modelEnv)
   if(c)await host('secrets.delete',{key:secretKey(c.revision)});await host('storage.delete',{key:'settings'});await host('storage.delete',{key:'lastStop'});await io.removeBinary();return result()
  }
  if(!exe||!c)throw of('install_required')
  if(op==='openCodex'){
   const s=(await io.control(exe,{op:'status'})).state;if(s.status!=='running')throw of('not_running')
   const ctx=await host('workspace.readContext',{}), list=await host('workspace.list',{})
   const row=list.workspaces.find(x=>x.id===ctx?.workspaceId)
   if(!row||!['local',null].includes(row.hostId)||!io.target.validPath(row.path))throw of('local_workspace_required')
   // Fixed command; never put a path, token, or user-supplied string in shell syntax.
   await host('terminal.create',{workspaceId:row.id,title:'Codex · Relay',command:io.target.command});return {...await result(),openedWorkspace:String(row.name||'本機工作區').slice(0,120)}
  }
  else if(op==='start'){let a=await io.control(exe,{op,config:await secretConfig(c)});if(a.state.revision!==c.revision)await io.control(exe,{op:'apply',config:await secretConfig(c)})}
  else if(op==='apply'){await io.control(exe,{op,config:await secretConfig(c)})}
  else if(op==='stop'){await io.control(exe,{op});await write('lastStop',Date.now())}
  else if(op==='probe')await io.control(exe,{op});else throw of('unknown_operation')
  return result()
 }
 async function result(){const c=await meta(),exe=await io.binary(false);const state=exe?(await io.control(exe,{op:'status'})).state:{status:'not_installed',remote:'untested',events:[]}
  return {config:c?{remote:c.remote,revision:c.revision,modelEnv:c.modelEnv,home:c.home}:null,state,lastStop:await read('lastStop'),platform:io.target?.name||null,pluginVersion:VERSION}}
 // Serialize changes from overlapping requests; status never implicitly starts a relay.
 return (op,input)=>{if(op==='status')return run(op,input);const task=queue.then(()=>run(op,input));queue=task.catch(()=>{});return task}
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
 const call=bridge(orca,{supported,target,binary,control:controller,install:installProfile,remove:removeProfile,home(s){
   const h=s||process.env.CODEX_HOME||path.join(os.homedir(),'.codex')
   if(!target.validPath(h))throw of('invalid_local_codex_home');return path.normalize(h)
 },async removeBinary(){const exe=await binary(false);if(exe)for(let n=0;;n++){try{await fs.unlink(exe);break}catch(e){if(n===25||!['EBUSY','EPERM'].includes(e.code))throw e;await new Promise(r=>setTimeout(r,100))}}}})
 for(const op of ['status','install','save','openCodex','start','stop','apply','probe','remove'])orca.panels.handle(op,async(input)=>{try{return {ok:true,...await call(op,input||{})}}catch(e){return {ok:false,code:/^[a-z_]{1,60}$/.test(e.code)?e.code:'operation_failed'}}})
}
