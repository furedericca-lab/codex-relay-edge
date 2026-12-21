const $=s=>document.getElementById(s),txt=(s,v)=>{$(s).textContent=v}
const labels={control_ipc_unavailable:'本機環境不允許使用受保護的控制通道；未啟動或接管程序。',not_installed:'尚未安裝',stopped:'已停止',running:'運行中',port_in_use:'連接埠被其他程序使用',untested:'未測試',reachable:'配對成功',offline:'無法連線',pair_auth_failed:'配對金鑰遭拒',incompatible:'未辨識到相容的 RS 插件',started:'收到請求',first_text:'首段文字',completed:'完成',cancelled:'已取消',error:'失敗',retry:'快取未命中，重傳',stopping:'已停止',loopback_port_in_use:'8792 已被占用，未接管其他程序',profile_conflict:'同名 Codex 設定檔已存在；未覆寫',profile_changed:'選用設定檔已有人工修改，已保留',independent_start_not_verified:'系統未確認獨立啟動；未把程序標為可用',independent_launch_denied:'系統環境禁止獨立啟動',invalid_pair_key:'金鑰須為 32–128 個英數字、底線或連字號',invalid_endpoint:'請填 HTTPS 對端網域或 /v1/compress 網址',os_keyring_unavailable:'系統加密儲存不可用；未改用明文',local_workspace_required:'請先在 Orca 選擇原生本機工作區；不會向遠端工作區傳送命令',native_host_required:'僅支援 Windows x64、Linux x64/arm64 本機桌面（不含 WSL/macOS）',wrong_package:'請安裝與本機系統及架構相符的壓縮包',not_running:'中繼未啟動。請先啟動，再開啟 Codex。',model_stream_error:'模型回報串流失敗',unverified_peer:'無法核對程序身分，未傳送金鑰或停止其他程序',missing_pair_key:'請重新輸入配對金鑰',remove_before_changing_profile:'目錄與模型環境變數已固定；如需變更，先移除本機設定',install_required:'請先安裝並連線'}
const L=k=>labels[k]||k||'—'
let last=null,busy=false,polling=false,initial=false,failed=false,confirmUntil=0
const invoke=async(name,input={})=>{const r=(await window.orca.host.call('plugin.request',{name,input,timeoutMs:22000})).output;if(!r.ok)throw Error(L(r.code));return r}
function controls(){const running=last?.state?.status==='running',installed=!!last?.config;for(const id of ['openCodex','start','stop','probe','install','save','apply','remove'])$(id).disabled=busy||failed||((id==='stop'||id==='probe'||id==='apply'||id==='openCodex')&&!running)||(id==='start'&&(!installed||running))||(id==='remove'&&!installed);$('env').readOnly=installed;$('home').readOnly=installed}
function draw(x){last=x;failed=false;const s=x.state,r=s.status==='running',cfg=x.config
 txt('platform',x.platform?'本機 · '+x.platform:'本機中繼');if(!initial&&cfg){$('url').value=cfg.remote;$('env').value=cfg.modelEnv;$('home').value=cfg.home;initial=true}
 txt('badge',L(s.status));$('badge').dataset.ok=r;txt('local',r?'127.0.0.1:8792 · '+s.instance.slice(0,8):L(s.status));txt('remote',L(s.remote));txt('version',s.version||'—')
 txt('revision',cfg?'已存 '+cfg.revision+' ／ 運行 '+(r?s.revision:'—')+(r&&cfg.revision!==s.revision?' · 待套用':''):'—')
 txt('flight',r?s.waiting+s.streaming:'—');txt('waiting',r?s.waiting:'—');txt('streaming',r?s.streaming:'—')
 txt('counts',r?'本次啟動：'+s.total+' 個請求，'+s.retry+' 次快取重傳。':'尚無運行資料')
 const ev=[...(s.events||[])];if(x.lastStop)ev.push({at:x.lastStop,event:'stopping'});ev.sort((a,b)=>b.at-a.at)
 $('events').replaceChildren(...(ev.length?ev.slice(0,48):[{event:'尚無活動'}]).map(e=>{const n=document.createElement('li');n.textContent=(e.at?new Date(e.at).toLocaleTimeString()+' · ':'')+L(e.event)+(e.id?' #'+e.id:'')+(e.ms?' · '+e.ms+' ms':'')+(e.code?' · '+L(e.code):'');return n}))
 if(s.lastError)txt('note','最近錯誤：'+L(s.lastError))
 controls()}
async function poll(){if(busy||polling)return;polling=true;try{const r=await invoke('status');if(!busy)draw(r)}catch(e){if(!busy){failed=true;txt('badge','無法讀取');txt('note',e.message);controls()}}finally{polling=false}}
async function run(op){if(busy)return;if(op==='remove'&&Date.now()>confirmUntil){confirmUntil=Date.now()+7000;txt('note','再按一次將停止程序、移除專用設定與配對金鑰。');return}
 busy=true;controls();txt('note','處理中…')
 try{const data=op==='install'||op==='save'?{remote:$('url').value.trim(),key:$('key').value,modelEnv:$('env').value.trim(),home:$('home').value.trim()}:{};$('key').value=''
 const r=await invoke(op,data);txt('note',r.openedWorkspace?'已在本機工作區「'+r.openedWorkspace+'」的背景終端開啟 Codex。':op==='save'?'已儲存；運行中的程序需套用配置。':'已完成');draw(r);if(op==='remove'){initial=false;$('url').value='';$('home').value='';$('env').value='OPENAI_API_KEY'}}
 catch(e){txt('note',e.message)}finally{busy=false;controls()}}
$('setup').onsubmit=e=>{e.preventDefault();run('install')};for(const op of ['openCodex','start','stop','probe','save','apply','remove'])$(op).onclick=()=>run(op)
poll();setInterval(poll,3000)
