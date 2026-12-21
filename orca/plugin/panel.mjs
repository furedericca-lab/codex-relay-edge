const $=s=>document.getElementById(s),txt=(s,v)=>{$(s).textContent=v}
const labels={control_ipc_unavailable:'本機環境不允許使用受保護的控制通道；未啟動或接管程序。',not_installed:'尚未安裝',stopped:'已停止',running:'運行中',port_in_use:'連接埠被其他程序使用',untested:'未測試',reachable:'配對成功',offline:'無法連線',pair_auth_failed:'配對金鑰遭拒',incompatible:'未辨識到相容的 RS 插件',started:'收到請求',first_text:'首段文字',completed:'完成',cancelled:'已取消',error:'失敗',retry:'快取未命中，重傳',stopping:'已停止',loopback_port_in_use:'8792 已被占用，未接管其他程序',profile_conflict:'同名 Codex 設定檔已存在；未覆寫',profile_changed:'選用設定檔已有人工修改，已保留',independent_start_not_verified:'系統未確認獨立啟動；未把程序標為可用',independent_launch_denied:'系統環境禁止獨立啟動',invalid_pair_key:'金鑰須為 32–128 個英數字、底線或連字號',invalid_endpoint:'請填 HTTPS 對端網域或 /v1/compress 網址',storage_failed:'無法寫入本機連線設定或模式，請檢查目錄權限',endpoint_changed:'請先確認已設定的 RS 網址',control_busy:'正在變更設定，請稍後重試',supervised:'請使用系統服務管理本機程序',instance_changed:'程序狀態已變更，請重新確認。',service_failed:'未能確認程序狀態，請檢查使用者服務。',local_workspace_required:'請先在 Orca 選擇原生本機工作區；不會向遠端工作區傳送命令',native_host_required:'僅支援 Windows x64、Linux x64/arm64 本機桌面（含 WSL）',wrong_package:'請安裝與本機系統及架構相符的壓縮包',not_running:'中繼未啟動。請先啟動，再開啟 Codex。',model_stream_error:'模型回報串流失敗',unverified_peer:'無法核對程序身分，未傳送金鑰或停止其他程序',missing_pair_key:'請重新輸入配對金鑰',remove_before_changing_profile:'目錄與模型環境變數已固定；如需變更，先移除本機設定',install_required:'請先安裝並連線'}
const L=k=>labels[k]||k||'—'
let last=null,busy=false,polling=false,confirmation=null
async function invoke(name,input={}){
 const r=(await window.orca.host.call('plugin.request',{name,input,timeoutMs:22000})).output
 if(!r.ok)throw Error(L(r.code))
 return r
}
function note(message,error=false){
 txt('note',message)
 $('note').dataset.error=error
}
function controls(){
 const s=last?.state,running=s?.status==='running'
 for(const id of ['toggle','probe','openCodex','stop'])$(id).disabled=busy||!running
 $('toggle').disabled ||= !s?.hasKey&&s?.mode!=='compressed'
 $('save').disabled=busy||!s||s.status==='port_in_use'||!!last?.service&&!running
 $('start').disabled=$('remove').disabled=busy
}
function draw(x){
 const s=x.state, cfg=x.config, running=s.status==='running',on=s.mode==='compressed'
 last=x
 txt('platform',x.platform?'本機 · '+x.platform:'本機中繼')
 txt('badge',L(s.status))
 $('badge').dataset.state=s.status
 txt('local',running?'127.0.0.1:8792 · '+s.instance.slice(0,8):L(s.status))
 txt('version',s.version||'—')
 txt('toggle',on?'壓縮關閉':'壓縮開啟')
 txt('mode',!running?'本機入口未啟動':on?'已開啟 · 壓縮傳輸':'已關閉 · 普通 HTTPS')
 txt('remote',!running?'—':s.hasKey?L(s.remote):'未設定')
 const remote=s.endpoint
 if($('url').dataset.bound!==(remote||'')){
  $('url').dataset.bound=remote||''
  $('url').value=remote||''
  $('key').value=''
 }
 $('key').placeholder=s.hasKey?'已儲存 · 輸入新金鑰以更換':'輸入配對金鑰'
 txt('location',x.platform==='windows-x64'?'%USERPROFILE%\\.orca\\codex-relay-edge\\config.json':'~/.orca/codex-relay-edge/config.json')
 $('profile').hidden=!!cfg||running||x.service
 $('start').hidden=running||!(x.service||cfg)
 $('stop').hidden=!running||!(x.service||cfg)
 $('setup').hidden=!!(x.service||cfg)&&!running
 $('resume').hidden=!$('setup').hidden
 $('manual').hidden=!!s.supervised||!cfg
 txt('save',running?'應用並儲存':'儲存並啟動')
 txt('total',s.total??'—')
 txt('flight',running?s.waiting+s.streaming:'—')
 txt('saving',Number.isFinite(s.savings)?s.savings.toFixed(1)+'%':'—')
 txt('counts',running?'壓縮 '+(s.total-s.direct)+' · 普通 '+s.direct+' · 快取重傳 '+s.retry:'尚無運行資料')
 const events=[...(s.events||[])].reverse()
 $('events').replaceChildren(...(events.length?events:[{event:'尚無活動'}]).map(e=>{
  const li=document.createElement('li')
  li.textContent=(e.at?new Date(e.at).toLocaleTimeString()+' · ':'')+L(e.event)+(e.id?' #'+e.id:'')+(e.ms?' · '+e.ms+' ms':'')+(e.code?' · '+L(e.code):'')
  return li
 }))
 controls()
}
async function poll(){
 if(busy||polling)return
 polling=true
 try{const r=await invoke('status');if(!busy)draw(r)}
 catch(e){if(!busy){last=null;txt('badge','無法讀取');$('badge').dataset.state='error';note(e.message,true);controls()}}
 finally{polling=false}
}
async function run(op,input={}){
 if(busy||!last)return
 const instance=last.state.instance
 const confirmed=confirmation?.op===op&&confirmation.instance===instance
 clearTimeout(confirmation?.timer)
 confirmation=null
 if((op==='stop'||op==='remove')&&!confirmed){
  note(op==='stop'?'再按一次停止程序，所有連線將中斷。':'再按一次停止並移除設定，保留金鑰。',true)
  confirmation={op,instance,timer:setTimeout(()=>{confirmation=null;note('')},7000)}
  return
 }
 busy=true;controls();note('處理中…')
 try{
  // Orca validates the input before serialization. Stopped peers have no instance.
  const r=await invoke(op,instance===undefined?input:{...input,instance})
  if(op==='save')delete $("url").dataset.bound
  draw(r)
  note(op==='save'||op==='install'?'連線設定已應用並儲存。':op==='probe'?L(r.state.remote):op==='enable'||op==='disable'?'已切換，下一個請求生效。':'已完成')
 }catch(e){note(e.message,true)}
 finally{busy=false;controls()}
}
$('toggle').onclick=()=>run(last.state.mode==='compressed'?'disable':'enable')
$('setup').onsubmit=e=>{
 e.preventDefault()
 const key=$('key').value
 $('key').value=''
 if(last?.state.status==='running')return run('save',{key,remote:$('url').value.trim()})
 const options=last?.config?{}:{modelEnv:$('env').value.trim(),home:$('home').value.trim()}
 return run('install',{key,remote:$('url').value.trim(),...options})
}
for(const op of ['start','stop'])$(op).onclick=()=>run(op,{service:last.service})
for(const op of ['probe','openCodex','remove'])$(op).onclick=()=>run(op)
poll();setInterval(poll,3000)
