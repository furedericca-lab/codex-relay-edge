// Starts only as a child of package-lifecycle.mjs; never serves remote control.
import {pathToFileURL} from 'node:url'
const activate=(await import(pathToFileURL(process.argv[2]).href)).default
const pending=new Map(),handlers=new Map();let n=0
activate({panels:{handle:(k,f)=>handlers.set(k,f)},host:{call:(k,p)=>new Promise((resolve,reject)=>{const id=++n;pending.set(id,{resolve,reject});process.send({host:k,p,id})})}})
process.on('message',async m=>{if(m.hostReply){pending.get(m.id).resolve(m.result);pending.delete(m.id)}else if(m.op){try{process.send({reply:m.req,value:await handlers.get(m.op)(m.arg||{})})}catch{process.send({reply:m.req,value:{ok:false,code:'worker_error'}})}}})
process.send({ready:true})
