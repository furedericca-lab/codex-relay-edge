import path from 'node:path'
import os from 'node:os'

// Desktop platforms must each supply a verified native binary; never execute one
// just because it has an expected filename. macOS, WSL and SSH targets are out of scope.
export function nativeTarget(platform,arch,env,kernel,home){
 if (platform==='win32'&&arch==='x64'&&env.LOCALAPPDATA) return {name:'windows-x64',file:'codex-relay-peer.exe',folder:path.win32.join(env.LOCALAPPDATA,'CodexRelayEdge'),command:'cmd.exe /d /c codex --profile codex-relay',validPath:s=>typeof s==='string'&&/^[a-z]:[\\/]/i.test(s)&&!s.includes('\0')}
 if (platform==='linux'&&['x64','arm64'].includes(arch)&&!/microsoft|wsl/i.test(kernel)&&!env.WSL_DISTRO_NAME&&home?.startsWith('/'))return {name:'linux-'+arch,file:'codex-relay-peer',folder:path.posix.join(home,'.local','share','codex-relay-edge'),command:'codex --profile codex-relay',validPath:s=>typeof s==='string'&&s.startsWith('/')&&!s.startsWith('//')&&!s.includes('\0')}
 return null
}
export const currentTarget=()=>nativeTarget(process.platform,process.arch,process.env,os.release(),os.homedir())
