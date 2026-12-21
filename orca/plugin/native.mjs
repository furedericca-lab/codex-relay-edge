import path from 'node:path'
import os from 'node:os'
import {execFile} from 'node:child_process'
import {promisify} from 'node:util'
import {lstat,readlink} from 'node:fs/promises'

// Desktop platforms must each supply a verified native binary; never execute one
// just because it has an expected filename. macOS and SSH targets are out of scope.
export function nativeTarget(platform,arch,env,kernel,home){
 if (platform==='win32'&&arch==='x64'&&env.LOCALAPPDATA) return {name:'windows-x64',file:'codex-relay-peer.exe',folder:path.win32.join(env.LOCALAPPDATA,'CodexRelayEdge'),command:'cmd.exe /d /c codex --profile codex-relay',validPath:s=>typeof s==='string'&&/^[a-z]:[\\/]/i.test(s)&&!s.includes('\0')}
 if (platform==='linux'&&['x64','arm64'].includes(arch)&&home?.startsWith('/'))return {name:'linux-'+arch,file:'codex-relay-peer',folder:path.posix.join(home,'.local','share','codex-relay-edge'),command:'codex --profile codex-relay',validPath:s=>typeof s==='string'&&s.startsWith('/')&&!s.startsWith('//')&&!s.includes('\0')}
 return null
}
export const currentTarget=()=>nativeTarget(process.platform,process.arch,process.env,os.release(),os.homedir())

// Only manage the documented per-user gateway, never an arbitrary unit or PID.
const unit='codex-relay-edge.service'
const exec=promisify(execFile)
async function systemctl(...args){
 const runtime=process.env.XDG_RUNTIME_DIR||'/run/user/'+process.getuid()
 const env={XDG_RUNTIME_DIR:runtime,DBUS_SESSION_BUS_ADDRESS:'unix:path='+runtime+'/bus',LC_ALL:'C'}
 return (await exec('/usr/bin/systemctl',['--user','--no-pager',...args,unit],{env,timeout:4000})).stdout
}
export async function userGateway(exe,state){
 if(process.platform!=='linux'||(!state.supervised&&state.status!=='stopped'))return null
 const file=path.join(os.homedir(),'.config/systemd/user',unit)
 try{
  const st=await lstat(file)
  if(!st.isFile()||st.uid!==process.getuid()||(st.mode&0o022))return null
  const output=await systemctl('show','-p','FragmentPath,UnitFileState,ExecStart,MainPID,NeedDaemonReload,DropInPaths')
  const props=Object.fromEntries(output.trim().split('\n').map(line=>[line.split('=')[0],line.slice(line.indexOf('=')+1)]))
  if(props.FragmentPath!==file||props.UnitFileState!=='enabled'||props.NeedDaemonReload!=='no'||props.DropInPaths)return null
  const command='{ path='+exe+' ; argv[]='+exe+' gateway'
  if(!props.ExecStart?.startsWith(command+' ;'))return null
  if(state.supervised){
   if(await readlink('/proc/'+props.MainPID+'/exe')!==exe)return null
  }else if(props.MainPID!=='0')return null
  return async()=>{await systemctl(state.supervised?'stop':'start')}
 }catch{return null}
}
