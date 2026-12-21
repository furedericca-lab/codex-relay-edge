// Actual packaged native peer and worker entry; only the Orca host calls are a test double.
import {strict as assert} from 'node:assert'
import {spawn,fork,execFileSync} from 'node:child_process'
import fs from 'node:fs/promises'
import {once} from 'node:events'
import http from 'node:http'
import https from 'node:https'
import os from 'node:os'
import path from 'node:path'
import {fileURLToPath} from 'node:url'
import {createHash,randomBytes} from 'node:crypto'
import zlib from 'node:zlib'
import {nativeTarget} from '../plugin/native.mjs'
import {VERSION} from '../plugin/worker.mjs'
const packageRoot=process.argv[2]
if(!packageRoot||process.platform!=='linux')throw Error('Pass an extracted Linux package in an isolated network namespace.')
if((await fs.readFile('/proc/net/dev','utf8')).split('\n').some(l=>l.includes(':')&&!l.trim().startsWith('lo:')))throw Error('requires a test namespace with only loopback')
const ctlDir=await fs.mkdtemp(path.join(os.tmpdir(),'relay-accept-')), run=path.join(ctlDir,'run'),home=path.join(ctlDir,'home');await fs.mkdir(run,{mode:0o700});await fs.mkdir(home,{mode:0o700})
const ca=path.join(ctlDir,'test-ca.pem'),caKey=path.join(ctlDir,'tls.pem');execFileSync('openssl',['req','-x509','-newkey','rsa:2048','-nodes','-keyout',caKey,'-out',ca,'-subj','/CN=127.0.0.1','-addext','subjectAltName=IP:127.0.0.1','-days','1'],{stdio:'ignore'})
const env={PATH:process.env.PATH,HOME:home,XDG_RUNTIME_DIR:run,SSL_CERT_FILE:ca,LANG:'C'},key=randomBytes(32).toString('hex'),model='Bearer '+randomBytes(12).toString('hex')
const target=nativeTarget('linux',process.arch,env,os.release(),home);const bin=path.join(target.folder,target.name,VERSION,target.file)
const digest=b=>createHash('sha256').update(b).digest('hex')
const info=JSON.parse(await fs.readFile(path.join(packageRoot,'bundle.json'),'utf8'))
assert.equal(info.target,target.name);assert.equal(digest(await fs.readFile(path.join(packageRoot,'bin',target.file))),info.sha256)
const prefix='event: response.output_text.delta\ndata: {"type":"response.output_text.delta","delta":"fixture"}\n\n', suffix='event: response.completed\ndata: {"type":"response.completed"}\n\ndata: [DONE]\n\n'
let policy='complete',gate,notify;const event=()=>{let go;const promise=new Promise(r=>go=r);return {go,promise}}
const tls={key:await fs.readFile(caKey),cert:await fs.readFile(ca)}
const rs=https.createServer(tls,async(q,s)=>{
 if(q.url==='/v1/responses'){
  assert.equal(q.headers.authorization,model)
  assert(!Object.keys(q.headers).some(k=>k.startsWith('x-relay-')))
  for await(const b of q){}
  s.writeHead(200,{'content-type':'text/event-stream'});s.end(prefix+suffix);return
 }
 if(q.headers['x-relay-key']!==key){s.writeHead(401).end();return}
 if(q.method==='HEAD'){s.writeHead(204,{'x-relay-codec':'zstd-r1','x-relay-hit':'0'}).end();return}
 if(q.headers.authorization!==model||q.url!='/v1/compress/responses'){s.writeHead(403).end();return}
 for await(const b of q){}
 if(policy==='wait'){notify.go();await gate.promise}
 s.writeHead(200,{'x-relay-codec':'zstd-r1','x-relay-content-type':'text/event-stream','content-type':'application/zstd'});s.flushHeaders()
 const opts={params:{[zlib.constants.ZSTD_c_checksumFlag]:1}}
 if(policy==='cut'){const raw=zlib.zstdCompressSync(Buffer.from(prefix+suffix),opts);s.end(raw.subarray(0,-3));return}
 const z=zlib.createZstdCompress(opts);z.pipe(s);z.write(prefix);z.flush(zlib.constants.ZSTD_e_flush,()=>{})
 if(policy==='hold'){notify.go();await gate.promise}
 // Node 24 can append an empty second frame with end(suffix). Finish after the write drains.
 z.write(suffix,()=>z.end())
})
await new Promise((r,j)=>rs.listen(0,'127.0.0.1',r).once('error',j))
const remote='https://127.0.0.1:'+rs.address().port
const endpoint='http://127.0.0.1:8792/v1/compress/responses',req=()=>fetch(endpoint,{method:'POST',headers:{authorization:model},body:'{"model":"fixture","stream":true}',signal:AbortSignal.timeout(8000)})
const otherKey=randomBytes(32).toString('hex')
let otherRequests=0
const other=https.createServer(tls,(q,s)=>{
 if(q.headers['x-relay-key']!==otherKey){s.writeHead(401).end();return}
 if(q.method==='HEAD'){assert(!q.headers.authorization);s.writeHead(204,{'x-relay-codec':'zstd-r1','x-relay-hit':'0'}).end();return}
 otherRequests++
 rs.emit('request',Object.assign(q,{headers:{...q.headers,'x-relay-key':key}}),s)
})
await new Promise(r=>other.listen(0,'127.0.0.1',r))
const next='https://127.0.0.1:'+other.address().port
const storage=new Map();let blockedTerminal=false,children=new Set(),profiles,active
async function worker(){
 const child=fork(fileURLToPath(new URL('./worker-driver.mjs',import.meta.url)),[path.join(packageRoot,'worker.mjs')],{stdio:['ignore','ignore','ignore','ipc'],env});children.add(child)
 let seq=0;const pend=new Map(),ready=event()
 child.on('message',m=>{if(m.ready)ready.go();else if(m.host){let value, db=storage;const p=m.p||{}
  if(m.host==='workspace.readContext')value={workspaceId:'local-fixture'};else if(m.host==='workspace.list')value={workspaces:[{id:'local-fixture',name:'fixture',hostId:'local',path:home}]};else if(m.host==='terminal.create'){assert(!blockedTerminal);assert.equal(p.command,'codex --profile codex-relay');value={terminalId:'fixture-terminal'}}else if(m.host.endsWith('.get'))value={value:db.get(p.key)??null};else if(m.host.endsWith('.set')){db.set(p.key,p.value);value={ok:true}}else if(m.host.endsWith('.delete')){db.delete(p.key);value={ok:true}}else throw Error('unknown host method')
  child.send({hostReply:true,id:m.id,result:value})}
  else if(m.reply){pend.get(m.reply)?.(m.value);pend.delete(m.reply)}})
 await ready.promise
 return {async call(op,arg){const r=await new Promise(res=>{const req=++seq;pend.set(req,res);child.send({op,arg,req})});return r},async kill(){if(child.exitCode===null&&child.signalCode===null){const ex=once(child,'exit');child.kill('SIGKILL');await ex};children.delete(child)}}
}
async function manual(cmd){const c=spawn(bin,['control'],{stdio:['pipe','pipe','ignore'],env});c.stdin.end(JSON.stringify(cmd));const parts=[];for await(const b of c.stdout)parts.push(b);return JSON.parse(Buffer.concat(parts))}
const wait=ms=>new Promise(r=>setTimeout(r,ms))
const tset=async(w,fn)=>{for(let i=0;i<80;i++){const a=await w.call('status');if(a.ok&&fn(a.state))return a.state;await wait(40)}throw Error('state transition timed out')}
const metrics=[];async function sample(w,name){const lat=[],before=(await manual({op:'status'})).state;for(let n=0;n<15;n++){const t=performance.now(),res=await req(),r=res.body.getReader();let b='',first=false;for(;;){const {done,value}=await r.read();if(done)break;b+=Buffer.from(value).toString();if(!first&&b.includes('fixture')){first=true;lat.push(performance.now()-t)}}assert.equal(b,prefix+suffix)}const x=(await manual({op:'status'})).state;assert.equal(x.total-before.total,15);lat.sort((a,b)=>a-b);metrics.push({name,up:x.up-before.up,down:x.down-before.down,firstP50ms:+lat[7].toFixed(2),firstP95ms:+lat[14].toFixed(2)})}
try{
 let w=await worker();active=w;const original='model = "preserve-fixture"\n';await fs.mkdir(path.join(home,'.codex'));await fs.writeFile(path.join(home,'.codex/config.toml'),original)
 const add=await w.call('install',{remote,key});assert(add.ok,add.code);assert.equal(add.state.status,'running');assert.equal(add.state.remote,'reachable');const instance=add.state.instance
 const ctrl=(await fs.lstat(path.join(run,'codex-relay-edge','peer.sock')));assert.equal(ctrl.mode&0o777,0o600);assert.equal(digest(await fs.readFile(bin)),info.sha256)
 const second=await worker();const dups=await Promise.all([w.call('start'),second.call('start')]);assert(dups.every(a=>a.state.instance===instance))
 await second.kill()
 gate=event();notify=event();policy='wait';const pending=req();await notify.promise;await tset(w,s=>s.waiting===1&&s.streaming===0);const holdGate=event(),releasePrev=gate;gate=holdGate;policy='hold';notify=event();releasePrev.go();await notify.promise;await tset(w,s=>s.streaming===1&&s.waiting===0)
 await w.kill();w=await worker();active=w;assert.equal((await w.call('status')).state.instance,instance);assert.equal((await w.call('install',{remote})).state.instance,instance)
 const off=await w.call('disable')
 assert.equal(off.state.mode,'direct')
 assert.equal(off.state.instance,instance)
 assert.equal(await(await req()).text(),prefix+suffix)
 assert.equal((await w.call('status')).state.direct,1)
 holdGate.go();assert.equal(await(await pending).text(),prefix+suffix);await tset(w,s=>s.waiting+s.streaming===0)
 await w.kill();policy='complete';assert.equal(await(await req()).text(),prefix+suffix);w=await worker();active=w;assert.equal((await w.call('status')).state.instance,instance)
 const file=path.join(home,'.orca','codex-relay-edge','config.json')
 assert.equal((await fs.stat(file)).mode&0o777,0o600)
 assert.equal((await w.call('save',{remote,key:'z'.repeat(40)})).code,'pair_auth_failed')
 const checkPair=async(url,secret)=>{
  const pair=JSON.parse(await fs.readFile(file,'utf8'))
  assert.deepEqual(Object.keys(pair).sort(),['endpoint','key'])
  assert(pair.endpoint===url+'/v1/compress'&&pair.key===secret)
 }
 await checkPair(remote,key)
 assert.equal((await w.call('save',{remote,key})).state.mode,'direct')
 assert.equal((await w.call('enable')).state.mode,'compressed')
 assert.equal((await w.call('probe')).state.remote,'reachable');assert.equal((await w.call('openCodex')).openedWorkspace,'fixture')
 policy='cut';const data=[];try{const response=await req();const r=response.body.getReader();for(;;){const o=await r.read();if(o.done)break;data.push(o.value)}}catch{}assert(!Buffer.concat(data).toString().includes('response.completed'));assert.equal((await w.call('status')).state.lastError,'stream_interrupted');policy='complete'
 await sample(w,'managed');assert((await w.call('stop')).ok);await w.kill();w=await worker();active=w;assert.equal((await w.call('status')).state.status,'stopped');blockedTerminal=true;assert.equal((await w.call('openCodex')).code,'not_running');await assert.rejects(req())
 const started=await w.call('start');assert.equal(started.state.mode,'compressed');assert(started.ok,started.code);assert.notEqual(started.state.instance,instance);await sample(w,'restarted');assert.equal(metrics[0].up,metrics[1].up);assert.equal(metrics[0].down,metrics[1].down)
 const settled=(await w.call('status')).state.savings
 assert(Number.isFinite(settled))
 gate=event();notify=event();policy='hold';const stream=req();await notify.promise
 assert.equal((await w.call('status')).state.savings,settled)
 assert.equal((await w.call('save',{remote:next,key})).code,'pair_auth_failed')
 assert.equal((await w.call('status')).state.endpoint,remote+'/v1/compress')
 assert.equal((await w.call('save',{remote:next,key:otherKey})).state.endpoint,next+'/v1/compress')
 await checkPair(next,otherKey)
 assert.deepEqual((await fs.readdir(path.dirname(file))).sort(),['config.json','mode'])
 gate.go();assert.equal(await(await stream).text(),prefix+suffix);policy='complete'
 assert.equal(await(await req()).text(),prefix+suffix)
 assert((await w.call('stop')).ok)
 assert.equal((await w.call('start')).state.endpoint,next+'/v1/compress')
 assert.equal(await(await req()).text(),prefix+suffix);assert.equal(otherRequests,2)
 const filtered=JSON.stringify([...(storage.entries()),(await w.call('status'))]);assert(!filtered.includes(otherKey)&&!filtered.includes(key)&&!filtered.includes(model)&&!filtered.includes(prefix));assert((await w.call('remove')).ok);assert.equal(await fs.readFile(path.join(home,'.codex/config.toml'),'utf8'),original);assert.deepEqual(await fs.readdir(path.join(home,'.codex')),['config.toml'])
 console.log(JSON.stringify({target:target.name,peer:info.sha256,scope:'real packaged binary; simulated Orca APIs; worker SIGKILL; loopback TLS; 15 samples per mode, warm-up/order not controlled; application body bytes',metrics},null,2))
}finally{if(gate)gate.go();try{await fs.access(bin);await manual({op:'stop'})}catch{}for(const c of children)c.kill('SIGKILL');other.closeAllConnections();other.close();rs.closeAllConnections();rs.close();await fs.rm(ctlDir,{recursive:true,force:true})}
