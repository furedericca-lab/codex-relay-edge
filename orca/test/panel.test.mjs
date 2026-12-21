import test from 'node:test'
import assert from 'node:assert/strict'
import {readFile} from 'node:fs/promises'
import {runInNewContext} from 'node:vm'
import {setImmediate} from 'node:timers/promises'

const panel=await readFile(new URL('../plugin/panel.mjs',import.meta.url),'utf8')
for(const service of [false,true])test(`restart from the panel sends JSON-safe input (service=${service})`,async()=>{
 const elements={}
 const document={
  getElementById:id=>elements[id]??={dataset:{},replaceChildren(){}},
  createElement:()=>({})
 }
 const requests=[]
 const host={async call(_,{name,input}){
  // Check before serialization: JSON.stringify would mask an undefined property.
  if(Object.values(input).includes(undefined))throw Error('input: Invalid input')
  requests.push([name,structuredClone(input)])
  const state=name==='stop'?{status:'stopped'}:{status:'running',instance:'active',mode:'compressed'}
  return {output:{ok:true,service,config:service?null:{},state}}
 }}
 runInNewContext(panel,{document,window:{orca:{host}},setInterval(){},setTimeout,clearTimeout})
 await setImmediate()
 await elements.stop.onclick()
 await elements.stop.onclick()
 assert.equal(elements.start.hidden,false)
 await elements.start.onclick()
 assert.equal(elements.badge.textContent,'運行中',elements.note.textContent)
 assert.deepEqual(requests,[['status',{}],['stop',{service,instance:'active'}],['start',{service}]])
})

test('polling preserves the edited endpoint and last settled savings during a stream',async()=>{
 const elements={},requests=[]
 const document={getElementById:id=>elements[id]??={dataset:{},replaceChildren(){}},createElement:()=>({})}
 let poll
 const state={status:'running',endpoint:'https://old.invalid/v1/compress',instance:'active',streaming:1,waiting:0,savings:72.34}
 const host={async call(_,{name,input}){
  requests.push([name,structuredClone(input)])
  if(name==='save')state.endpoint=input.remote
  return {output:{ok:true,service:true,state}}
 }}
 runInNewContext(panel,{document,window:{orca:{host}},setInterval(fn){poll=fn},setTimeout,clearTimeout})
 await setImmediate()
 assert(!elements.url.readOnly)
 assert.equal(elements.save.textContent,'應用並儲存')
 const remote='https://new.invalid',key='A'.repeat(40)
 elements.url.value=remote;elements.key.value=key
 await poll()
 assert.equal(elements.saving.textContent,'72.3%')
 await elements.setup.onsubmit({preventDefault(){}})
 assert.deepEqual(requests.at(-1),['save',{instance:'active',remote,key}])
 assert.equal(elements.key.value,'')
 state.savings=0;await poll();assert.equal(elements.saving.textContent,'0.0%')
 delete state.savings;await poll();assert.equal(elements.saving.textContent,'—')
})

test('verified protected tier shows one enable action; no credentials or endpoint are submitted',async()=>{
 const elements={},requests=[]
 const document={getElementById:id=>elements[id]??={dataset:{},replaceChildren(){}},createElement:()=>({})}
 const state={status:'running',hasKey:true,instance:'active',endpoint:'https://fixture.invalid/v1/compress',mode:'compressed',pairPolicy:'standard',pairNeedsEnable:true}
 const host={async call(_,{name,input}){requests.push([name,structuredClone(input)]);if(name==='enableEncryption')state.pairNeedsEnable=false;return {output:{ok:true,state}}}}
 runInNewContext(panel,{document,window:{orca:{host}},setInterval(){},setTimeout,clearTimeout});await setImmediate()
 assert.equal(elements.enableEncryption.hidden,false);await elements.enableEncryption.onclick()
 assert.deepEqual(requests.at(-1),['enableEncryption',{instance:'active'}]);assert.equal(elements.enableEncryption.hidden,true)
 assert.equal(elements.url.value,state.endpoint);assert.equal(elements.key.value,'')
})

test('an unverified connection can retry trusted setup without entering fields or reporting false success',async()=>{
 const elements={},requests=[]
 const document={getElementById:id=>elements[id]??={dataset:{},replaceChildren(){}},createElement:()=>({})}
 const state={status:'running',hasKey:true,instance:'active',endpoint:'https://example.invalid/v1/compress',mode:'compressed',pairPolicy:'unverified'}
 const host={async call(_,{name,input}){requests.push([name,structuredClone(input)]);return {output:name==='enableEncryption'?{ok:false,code:'pair_origin_unverified'}:{ok:true,state}}}}
 runInNewContext(panel,{document,window:{orca:{host}},setInterval(){},setTimeout,clearTimeout});await setImmediate()
 assert.equal(elements.enableEncryption.hidden,false);assert.equal(elements.enableEncryption.disabled,false)
 await elements.enableEncryption.onclick();assert.deepEqual(requests.at(-1),['enableEncryption',{instance:'active'}])
 assert.equal(elements.note.dataset.error,true);assert.match(elements.note.textContent,/無法驗證/)
 assert.equal(elements.url.value,state.endpoint);assert.equal(elements.key.value,'');assert.equal(elements.enableEncryption.disabled,false)
})

test('saved relay key pairing never passes the saved credential to the panel',async()=>{
 const elements={},requests=[]
 const document={getElementById:id=>elements[id]??={dataset:{},replaceChildren(){}},createElement:()=>({})}
 const state={status:'running',hasKey:true,instance:'active',endpoint:'https://example.invalid/v1/compress',mode:'compressed',pairPolicy:'legacy-consent',canBootstrap:true}
 const host={async call(_,{name,input}){requests.push([name,structuredClone(input)]);return {output:{ok:true,state}}}}
 runInNewContext(panel,{document,window:{orca:{host}},setInterval(){},setTimeout,clearTimeout});await setImmediate()
 assert.equal(elements.enableEncryption.hidden,false)
 await elements.enableEncryption.onclick()
 assert.deepEqual(requests.at(-1),['enableEncryption',{instance:'active',pair:true}])
})
