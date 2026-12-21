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
