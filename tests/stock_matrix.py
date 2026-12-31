# Local, synthetic-only processes. No external models/credentials. Never accepts a host from the environment.
import ssl,http.client,zipfile,base64,hashlib,http.server,threading,os,sys,time,pathlib,tempfile,subprocess,signal,secrets,hashlib,json,socket,contextlib,urllib.request,http.cookiejar,urllib.error,shutil,tarfile,pty,select,errno,re
# Requires an isolated Linux account, stock release binary and upstream example config;
# see scripts/verify-inner.sh. Never point these checks at a running installation.
base=pathlib.Path(os.environ['RELAY_STOCK_RUNTIME']).resolve()
repo=pathlib.Path(__file__).resolve().parents[1]
pg=base/'usr/lib/postgresql/17/bin';pgsql=base/'usr/share/postgresql/17'
sdk=pathlib.Path(os.environ['RS_SRC']).resolve()
def match_sha(file, expected):
 with file.open('rb') as f: digest=hashlib.file_digest(f,'sha256').hexdigest()
 if digest!=expected:raise RuntimeError(f'{file.name}: wrong pinned fixture')
def port():
 with socket.socket() as s:s.bind(('127.0.0.1',0));return s.getsockname()[1]
def wait(p,proc,timeout=16):
 for i in range(timeout*10):
  if proc.poll() is not None: raise RuntimeError(f'start failed {proc.args[0]}')
  try:
   with socket.create_connection(('127.0.0.1',p),timeout=.12):return
  except OSError: time.sleep(.1)
 raise RuntimeError(f'no listener {proc.args[0]}')
def main():
 os.umask(0o077)
 # Extracted from official linux_amd64 archive, SHA-256 16da651e13a28887de851351b7b4166ea073963da00a9097a2d432e39ba70171.
 current=base/'codex-proxy-rs/codex-proxy-rs'
 previous=base/'previous/codex-proxy-rs'
 setup_probe=os.environ.get('RELAY_SETUP_CHECK')=='1'
 if setup_probe:match_sha(previous,'e2020e23ba9e67a03096d38767a2149231dc68212880430fbac4bb4fe193d41d')
 match_sha(current,'26b57bbaf12e413072a3ac482ac11959de243d17429e46fb6aa02e979afd5f6e')
 with tempfile.TemporaryDirectory(prefix='offline-rs-',dir=str(base)) as t,contextlib.ExitStack() as stack:
  d=pathlib.Path(t); admin=secrets.token_urlsafe(30);pgpw=secrets.token_urlsafe(30);rw=secrets.token_urlsafe(30);pp=port();rp=port();hp=18180;ctl=9443; procs=[];logs={}
  penv=dict(PATH=os.environ['PATH'],LD_LIBRARY_PATH=str(base/'usr/lib/x86_64-linux-gnu'),HOME=t,PGCLIENTENCODING='UTF8',TZ='UTC',LC_ALL='C',HTTP_PROXY='http://127.0.0.1:9',HTTPS_PROXY='http://127.0.0.1:9',NO_PROXY='127.0.0.1,localhost',ALL_PROXY='http://127.0.0.1:9')
  def redacted(s):
   for tok in [admin,pgpw,rw]:s=s.replace(tok,'[test secret omitted]')
   return s
  pgpwfile=d/'pgpw';pgpwfile.write_text(pgpw)
  def stop(proc):
   if proc.poll() is None:
    proc.terminate()
    try:proc.wait(timeout=8)
    except subprocess.TimeoutExpired:proc.kill();proc.wait()
  def launch(n,cmd):
   l=stack.enter_context(open(d/(n+'.log'),'wb'));p=subprocess.Popen([str(x) for x in cmd],stdin=subprocess.DEVNULL,stdout=l,stderr=l,cwd=t,env=penv)
   stack.callback(stop,p);logs[n]=pathlib.Path(l.name);procs.append(p);return p
  def badlog(err):
   # Native logs may include credentials: never print them, even on failure.
   raise err
  try:
   ib=subprocess.run([str(pg/'initdb'),'-D',str(d/'pg'),'-L',str(pgsql),'-U','labuser','--pwfile',str(pgpwfile),'--auth=scram-sha-256','--no-locale','--encoding=UTF8'],cwd=t,env=penv,stdout=subprocess.PIPE,stderr=subprocess.STDOUT)
   if ib.returncode:raise Exception('initdb '+redacted(ib.stdout.decode()[-700:]))
   pst=launch('pg',[pg/'postgres','-D',d/'pg','-p',pp,'-h','127.0.0.1','-c',"unix_socket_directories=",'-c','shared_buffers=32MB','-c','max_connections=40']);wait(pp,pst)
   redcfg=d/'redis.conf';redcfg.write_text(f'bind 127.0.0.1\nport {rp}\nrequirepass {rw}\nsave ""\nappendonly no\ndir {d}\nprotected-mode yes\n')
   red=launch('redis',[base/'usr/bin/redis-server',redcfg]);wait(rp,red)
   print('PostgreSQL17 and Redis8 isolated authenticated TCP ready',flush=True)
   f=(sdk/'deploy/config.example.yaml').read_text().replace('port: 8080',f'port: {hp}').replace('postgres://codex_proxy@127.0.0.1:5432/codex_proxy',f'postgres://labuser@127.0.0.1:{pp}/postgres').replace('redis://127.0.0.1:6379/',f'redis://127.0.0.1:{rp}/').replace("password: &postgres_password ''",f"password: &postgres_password '{pgpw}'").replace("password: &redis_password ''",f"password: &redis_password '{rw}'").replace("default_password: ''",f"default_password: '{admin}'").replace('level: \'info\'',"level: 'warn'")
   if "host: '127.0.0.1'" not in f or "request_dump: false" not in f:raise RuntimeError('expected loopback-only stock example with request dump disabled')
   (d/'deploy').mkdir();(d/'deploy/config.yaml').write_text(f);(d/'frontend').mkdir()
   official_web=os.environ.get('RELAY_STOCK_WEB')
   if setup_probe and official_web:(d/'frontend/dist').symlink_to(pathlib.Path(official_web).resolve(),target_is_directory=True)
   else:(d/'frontend/dist').mkdir()
   rs=launch('rs',[previous if setup_probe else current,'serve']);wait(hp,rs,36)
   sess=urllib.request.build_opener(urllib.request.ProxyHandler({}),urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))
   origin=f'http://127.0.0.1:{hp}'
   def call(path,obj=None,raw=False):
    dat=obj if raw else (json.dumps(obj).encode() if obj is not None else None)
    headers={'Origin':origin,'Referer':origin+'/'}
    if dat is not None:headers['Content-Type']='application/octet-stream' if raw else 'application/json'
    rq=urllib.request.Request(origin+path,data=dat,headers=headers)
    try:
     with sess.open(rq,timeout=9) as x:return x.status,json.loads(x.read() or b'{}')
    except urllib.error.HTTPError as x: raise RuntimeError(f'{path.split("?")[0]} HTTP {x.code}')
   def login():
    call('/api/auth/login',{'mode':'admin','username':'admin@cpr.local','password':admin})
   def upgrade_host():
    # Purpose: retain the database and private state across the stock host upgrade.
    # Rationale: a fresh v3.70.0 host cannot install the historical RPC 7 archive.
    stop(rs)
    wait(hp,launch('rs-current',[current,'serve']),36)
    login()
    retained=gate_ui.row()
    assert not retained['running'] and retained['loadError']
    print('Retained instance on RS 3.70.0: '+retained['loadError'],flush=True)
   login()
   p=pathlib.Path(os.environ['RELAY_TEST_PACKAGE']).resolve();b=p.read_bytes();sha=hashlib.sha256(b).hexdigest()
   candidate, candidate_sha = b,sha
   published=os.environ.get('RELAY_TEST_PUBLISHED_022') if setup_probe else None
   shared_from=os.environ.get('RELAY_TEST_SHARED_FROM') if setup_probe else None
   if setup_probe:
    legacy=pathlib.Path(published or shared_from or os.environ['RELAY_TEST_OLD_PACKAGE']);b=legacy.read_bytes();sha=hashlib.sha256(b).hexdigest()
    if shared_from:match_sha(legacy,'5a21825e30ca7b19807f585e819cf83952c62c0f0a00d5451d7eafc888d1ae82')
    if published:match_sha(legacy,'c287e84d0e5e152728fd1e91c45fa8d214778f057d032ae558c5e6a9daf371e7')
   s,j=call('/api/admin/plugins/artifacts/upload?sha256='+sha,b,True);print('stock upload',s,'keys',list(j),flush=True)
   s,j=call('/api/admin/plugins/instances');info=j['data'];print('instances data',type(info),list(info)[:1] if isinstance(info,dict) else 'count '+str(len(info)),flush=True)
   rows=info if isinstance(info,list) else info.get('items',[]);row=next(x for x in rows if x['artifactSha256']==sha)
   print('stock row fields',list(row),'configurationRequired',row['configurationRequired'],'binding count',len(row['bindings']),flush=True)
   cfg=row['configuration'];pair=secrets.token_urlsafe(40)
   opts={'id':row['id'],'instance':{'name':row['name'],'artifactSha256':sha,'enabled':True,'configuration':cfg,'bindings':row['bindings'],'secrets':{'relay-key':pair}}}
   print('cfg fields',list(cfg),flush=True)
   s,j=call('/api/admin/plugins/instances/update',opts); print('instance start OFF',s,flush=True)
   for i in range(25):
    row=next(x for x in call('/api/admin/plugins/instances')[1]['data'] if x['artifactSha256']==sha)
    if row.get('running'):break
    time.sleep(.1)
   print('stock OFF running='+str(row.get('running'))+' compatibility='+str(row.get('compatibilityWarning'))+' loadError='+str(row.get('loadError')),flush=True)
   if not row['running'] or row['compatibilityWarning'] or row['loadError']: raise RuntimeError('instance failed compatibility or startup')
   from stock_setup import SetupProbe
   gate_ui=SetupProbe(call,sess,origin,row['id'],candidate_sha,d)
   if setup_probe and not published:
    gate_ui.upgrade_from_off(candidate,sha,upgrade_host)
    sha=candidate_sha; opts['instance']['artifactSha256']=sha
    row=gate_ui.row();cfg=row['configuration'];opts['instance']['configuration']=cfg
   # The API-key upstream only accepts a generated test credential and listens on loopback.
   apikey=secrets.token_urlsafe(38)
   events=[('response.created',{'type':'response.created','response':{'id':'resp_synthetic','object':'response','model':'gpt-5','status':'in_progress','output':[]}}),('response.output_text.delta',{'type':'response.output_text.delta','item_id':'msg_synthetic','output_index':0,'content_index':0,'delta':'fixture stock response'}),('response.completed',{'type':'response.completed','response':{'id':'resp_synthetic','object':'response','model':'gpt-5','status':'completed','output':[],'usage':{'input_tokens':1,'output_tokens':1,'total_tokens':2}}})]
   sample=b''.join(b'event: '+n.encode()+b'\ndata: '+json.dumps(v,separators=(',',':')).encode()+b'\n\n' for n,v in events)+b'data: [DONE]\n\n'
   class Model(http.server.BaseHTTPRequestHandler):
    def log_message(self,*args):pass
    def send(self,n,ct,data,truncate=False):
     self.send_response(n);self.send_header('Content-Type',ct);self.send_header('Content-Length',str(len(data)));self.end_headers()
     self.wfile.write(data.partition(b'event: response.completed')[0] if truncate else data)
    def do_GET(self):
     self.send(200,'application/json',b'{"object":"list","data":[{"id":"gpt-5","object":"model","owned_by":"lab"}]}') if self.path.endswith('/models') else self.send(404,'application/json',b'{}')
    def do_POST(self):
     body=self.rfile.read(int(self.headers.get('Content-Length','0')))
     if self.headers.get('Authorization') != 'Bearer '+apikey or self.path!='/v1/responses':self.send(403,'application/json',b'{}');return
     # Purpose: let the stock host see an EOF after text but before a terminal event.
     # Rationale: the relay must preserve the host's failure, never manufacture success.
     self.send(200,'text/event-stream',sample,truncate=b'Synthetic cut' in body)
   model=http.server.ThreadingHTTPServer(('127.0.0.1',0),Model);threading.Thread(target=model.serve_forever,daemon=True).start();stack.callback(model.server_close);stack.callback(model.shutdown)
   s,j=call('/api/admin/accounts/import',{'provider':'openai','data':{'authentication_kind':'api_key','name':'loopback-only test','base_url':'http://127.0.0.1:'+str(model.server_port)+'/v1','api_key':apikey,'protocol':'responses','transport':'http'}});print('stock imported local synthetic upstream',s,flush=True)
   s,j=call('/api/admin/client-keys/create',{'name':'ephemeral lab','groupIds':[],'maxConcurrency':4,'requestsPerMinute':500});modelkey='Bearer '+j['data']['plaintextKey'];print('stock ephemeral model key',s,flush=True)
   gate=str(pathlib.Path(os.environ['RELAY_STOCK_TEST_BIN']).resolve())
   def peer_matrix(k,mode):
    rr=subprocess.run([gate,'-test.run','^TestIsolatedOfficialRS$','-test.v'],input=json.dumps({'Pair':k,'Model':modelkey,'Mode':mode}).encode(),stdout=subprocess.PIPE,stderr=subprocess.STDOUT,env=dict(penv,ORCA_SYNTHETIC_RS_GATE='1'),cwd=str(repo/'orca/peer'),timeout=55)
    msg=redacted(rr.stdout.decode()).replace(pair,'[test bearer]').replace(modelkey,'[test auth]').replace(k,'[test enrollment]')
    print('ACTUAL RS '+mode, msg,flush=True)
    if rr.returncode or '--- PASS: TestIsolatedOfficialRS' not in msg:raise Exception('stock new peer E2E failed '+mode)
   peer_matrix(pair,'off')
   peer_matrix(pair,'cut')
   assert gate_ui.raw(authenticated=False)[0] in (401,403)
   def cert(host,ip=False):
    cert=d/(host+'.crt');k=d/(host+'.pem')
    subprocess.run(['openssl','req','-x509','-newkey','rsa:2048','-sha256','-nodes','-keyout',str(k),'-out',str(cert),'-subj','/CN='+host,'-days','1','-addext','subjectAltName='+('IP:' if ip else 'DNS:')+host,'-addext','basicConstraints=critical,CA:FALSE'],stdout=subprocess.DEVNULL,stderr=subprocess.DEVNULL,check=True)
    os.chmod(k,0o600);return cert,k
   ending=cert('127.0.0.1',True);host='relay-pair.synth.example.invalid';directcert=cert(host);tlsctx=ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER);tlsctx.load_cert_chain(*[str(x) for x in ending])
   shared_capture=[]; all_paths=[]; replies=[]; simulated={'bogus':False,'replay':None,'previous':None}
   class Data(http.server.BaseHTTPRequestHandler):
    def log_message(self,*args):pass
    def go(self):
     b=self.rfile.read(int(self.headers.get('Content-Length','0')))
     if shared_from:all_paths.append(self.path)
     if shared_from and '/.inner/' in self.path:
      shared_capture.append((self.path,dict(self.headers),b))
     if (simulated['bogus'] or simulated['replay'] is not None) and self.path=='/v1/compress/.inner/pairing':
      material=simulated['replay'] or b'{"version":1,"mode":"off","material":"synthetic-untrusted-reply"}'
      self.send_response(200);self.send_header('Content-Type','application/octet-stream');self.send_header('Cache-Control','no-store');self.send_header('Content-Length',str(len(material)));self.end_headers();self.wfile.write(material);return
     c=http.client.HTTPConnection('127.0.0.1',hp,timeout=12);hs={k:v for k,v in self.headers.items() if k.lower() not in ('host','connection','accept-encoding','content-length')}
     c.request(self.command,self.path,b or None,hs);r=c.getresponse();data=r.read();self.send_response(r.status)
     if shared_from and '/.inner/' in self.path:
      replies.append(data)
      if self.path.endswith('/.inner/pairing') and r.status==200:simulated['previous']=data
     for k,v in r.getheaders():
      if k.lower() not in ('content-length','transfer-encoding','date','server','connection'):self.send_header(k,v)
     self.send_header('Content-Length',str(len(data)));self.end_headers()
     if self.command!='HEAD':self.wfile.write(data)
     c.close()
    do_POST=go;do_GET=go;do_HEAD=go
   cdn=http.server.ThreadingHTTPServer(('127.0.0.1',0),Data);cdn.socket=tlsctx.wrap_socket(cdn.socket,server_side=True);threading.Thread(target=cdn.serve_forever,daemon=True).start();stack.callback(cdn.server_close);stack.callback(cdn.shutdown)
   old=pathlib.Path(os.environ['RELAY_ORCA_OLD_ZIP']).resolve()
   match_sha(old,'0933a499a1fd017dd666ec353c803d0cc38b430796dc0effd32f5e51de35d379')
   with zipfile.ZipFile(old) as z:
    name=next(n for n in z.namelist() if n.endswith('/bin/codex-relay-peer'));exe=d/'old-peer';exe.write_bytes(z.read(name));exe.chmod(0o700)
   peerenv=dict(penv,CODEX_HOME=t,SSL_CERT_FILE=str(ending[0]),NO_PROXY='*')
   op=subprocess.Popen([str(exe),'run','--remote','https://127.0.0.1:'+str(cdn.server_port),'--key-stdin'],stdin=subprocess.PIPE,stdout=subprocess.DEVNULL,stderr=subprocess.PIPE,env=peerenv,cwd=t)
   stack.callback(stop,op);op.stdin.write((pair+'\n').encode());op.stdin.close()
   msgs=[]
   for _ in range(30):
    m=op.stderr.readline();msgs.append(m.decode(errors='replace').replace(pair,'<test>'))
    if b'Ready on http://' in m:break
    if not m: raise RuntimeError('actual old peer failed initial probe')
   else:raise RuntimeError('actual old peer did not start')
   raw=json.dumps({'model':'gpt-5','input':'isolated stock RS compatibility test','stream':True}).encode()
   def send(u):
    conn=http.client.HTTPConnection('127.0.0.1',u,timeout=12);path='/v1/responses' if u==hp else '/v1/compress/responses';conn.request('POST',path,raw,{'Authorization':modelkey,'Content-Type':'application/json'});res=conn.getresponse();buf=res.read();conn.close();return res.status,buf
   direct,expected=send(hp)
   if direct!=200 or b'response.output_text.delta' not in expected or b'response.completed' not in expected:raise RuntimeError('unusable synthetic model')
   def oldcheck(allow,mode):
    a,body=send(8792);alive=op.poll() is None
    print('STOCK unmodified 0.2.0 peer / pid %s / %s = HTTP %d, allowed=%s, exact=%s'%(op.pid,mode,a,allow,body==expected),flush=True)
    if not alive or (allow and (a!=200 or body!=expected)) or (not allow and (a<400 or b'response.completed' in body)):raise RuntimeError('stock old client check '+mode)
   oldcheck(True,'off')
   if shared_from:
    r=gate_ui.row();root=d/'shared-state';root.mkdir(mode=0o700)
    def settings_native(config,sec=None):
     before=gate_ui.row()
     return call('/api/admin/plugins/instances/update',{'id':r['id'],'instance':{'name':before['name'],'artifactSha256':before['artifactSha256'],'enabled':True,'configuration':config,'bindings':before['bindings'],'secrets':sec or {},'expectedRevision':before['revision']}})
    config={**r['configuration'],'inner-state-dir':str(root)}
    before=gate_ui.row()
    if official_web:gate_ui.refuse_native_without_trust()
    else:
     try:settings_native({**config,'inner-policy':'標準'})
     except RuntimeError as e:assert 'HTTP ' in str(e)
     else:raise AssertionError('unprovisioned native Standard was saved')
    after=gate_ui.row()
    assert before['revision']==after['revision'] and after['running'] and after['configuration']==before['configuration'],'blocked save changed the live Off generation'
    oldcheck(True,'off after blocked native activation')
    settings_native(config)
    remote='https://127.0.0.1:'+str(cdn.server_port)+'/v1/compress'
    def samephase(phase,key):
     args={'Remote':remote,'Key':key,'Model':modelkey,'Expected':base64.b64encode(expected).decode(),'Dir':str(d/'new-peer'),'Phase':phase,'Legacy':pair}
     cenv=dict(peerenv,ORCA_SYNTHETIC_SAME_AUTHORITY='1',RELAY_TEST_KEYRING_DISPOSABLE=os.environ['RELAY_TEST_KEYRING_DISPOSABLE'],DBUS_SESSION_BUS_ADDRESS=os.environ.get('DBUS_SESSION_BUS_ADDRESS',''),RELAY_TEST_SHARED_VAULT_STUB=os.environ.get('RELAY_TEST_SHARED_VAULT_STUB',''))
     osrc=subprocess.run([gate,'-test.run','^TestStockSameAuthority$','-test.v'],input=json.dumps(args).encode(),stdout=subprocess.PIPE,stderr=subprocess.STDOUT,env=cenv,cwd=repo/'orca/peer',timeout=35)
     output=redacted(osrc.stdout.decode()).replace(key,'[omitted]').replace(pair,'[omitted]').replace(modelkey,'[omitted]')
     print('SAME AUTHORITY '+phase+' '+output,flush=True)
     if osrc.returncode or '--- PASS: TestStockSameAuthority' not in output:raise AssertionError('same-authority peer '+phase+' failed')
    samephase('unprovisioned','cre3.'+secrets.token_urlsafe(64))
    exe=d/'relay-edge-qa'
    with tarfile.open(p) as tf:exe.write_bytes(tf.extractfile('bin/relay-edge').read())
    exe.chmod(0o700)
    master,slave=pty.openpty();masterfile=stack.enter_context(os.fdopen(master,'rb',buffering=0))
    row=gate_ui.row()
    _,stock_status=call(f"/api/admin/plugins/extensions/{r['id']}/{row['artifactSha256']}/{row['revision']}/api/transport")
    provision=stock_status['local_provision']
    assert provision['uid']==os.geteuid() and provision['args']==['--provision-pairing-key',r['id'],str(root)]
    actual=pathlib.Path(provision['exe'])
    assert actual.is_file() and actual.is_relative_to(d) and hashlib.sha256(actual.read_bytes()).digest()==hashlib.sha256(exe.read_bytes()).digest()
    proc=subprocess.Popen([actual,*provision['args']],stdout=slave,stderr=subprocess.PIPE,stdin=subprocess.DEVNULL,env=penv)
    os.close(slave);buf=bytearray()
    for _ in range(20):
     if not select.select([masterfile],[],[],0.3)[0]:continue
     try:
      chunk=masterfile.read(1024)
      if not chunk:break
      buf.extend(chunk)
     except OSError as x:
      if x.errno!=errno.EIO:raise
      break
    assert proc.wait(timeout=5)==0,'local owner provisioning command failed'
    key=buf.decode().strip()
    if not re.fullmatch(r'cre3\.[A-Za-z0-9_-]{86}',key):raise AssertionError('invalid shared provisioning result')
    # Existing but unusable legacy origin config must not block the new method.
    config={**config,'inner-public-endpoint':'https://synth.example.invalid/v1/compress','pair-origin-listen':'127.0.0.1:9443','pair-origin-cert':str(d/'does-not-exist.crt'),'pair-origin-key':str(d/'does-not-exist.pem'),'pair-origin-trusted-bearer':True}
    old_high='cre2.'+secrets.token_urlsafe(64)
    settings_native({**config,'inner-policy':'標準'},{'inner-key':old_high})
    oldcheck(False,'shared-only Standard')
    samephase('first',key)
    samephase('standard',key) # fresh OS process, no second confirmation
    capture_start=len(all_paths)
    simulated['bogus']=True
    samephase('invalid-edge',key)
    simulated['bogus']=False
    assert simulated['previous'] is not None
    simulated['replay']=simulated['previous']
    samephase('invalid-edge',key)
    simulated['replay']=None
    assert all(url.endswith('/.inner/pairing') for url in all_paths[capture_start:]) and all_paths[capture_start:],'invalid or stale bootstrap was followed by model activity'
    settings_native({**config,'inner-policy':'前向保密'})
    oldcheck(False,'shared-only Forward Secrecy')
    samephase('forward-secret',key) # persisted approval across tiers
    fw=list(root.glob('shared-forward-*.high-key'))
    assert len(fw)==1 and fw[0].read_text().strip()!=old_high,'shared mode reused the legacy Forward credential'
    settings_native({**config,'inner-policy':'前向保密'})
    samephase('forward-secret',key)
    settings_native({**config,'inner-policy':'關閉'})
    oldcheck(True,'Off after protected modes')
    samephase('off',key)
    for url,hs,body in shared_capture:
     assert 'Authorization' not in hs and 'X-Relay-Key' not in hs
     packet=body+json.dumps(hs).encode()
     assert all(x.encode() not in packet for x in [key,old_high,modelkey,pair]),'TLS terminator observed a protected credential'
    for body in replies:
     assert all(x.encode() not in body for x in [key,old_high,modelkey,pair]),'TLS terminator observed a protected response credential'
    assert {'/v1/compress/.inner/'+t for t in ['pairing','hello','first','data']}.issuperset({url for url,_,_ in shared_capture})
    assert {url for url,_,_ in shared_capture}.issuperset({'/v1/compress/.inner/pairing','/v1/compress/.inner/hello','/v1/compress/.inner/first'})
    print('Same-authority stock RS migration, blocked native activation, genuine TLS terminator, wrong/forged/unprovisioned cases and two tiers plus Off: PASS. Exactly one public HTTPS address and no independent pairing listener.',flush=True)
    return
   stateDir=d/'inner';stateDir.mkdir(mode=0o700);high='cre2.'+base64.urlsafe_b64encode(os.urandom(64)).rstrip(b'=').decode()
   def policy(name):
    opts['instance']['configuration']={**cfg,'inner-policy':name,'inner-state-dir':str(stateDir),'inner-public-endpoint':'https://synth.example.invalid/v1/compress','pair-origin-listen':'127.0.0.1:'+str(ctl),'pair-origin-cert':str(directcert[0]),'pair-origin-key':str(directcert[1]),'pair-origin-trusted-bearer':True}
    opts['instance']['secrets']={'relay-key':pair,'inner-key':high}
    s,j=call('/api/admin/plugins/instances/update',opts)
    ro=next(x for x in call('/api/admin/plugins/instances')[1]['data'] if x['artifactSha256']==sha)
    print('stock saved',name, 'running='+str(ro.get('running'))+' host=' +str(ro.get('compatibilityWarning'))+' loadError='+str(ro.get('loadError')),flush=True)
    if not ro['running'] or ro['compatibilityWarning'] or ro['loadError']:raise RuntimeError('stock instance not ready '+name)
   def enroll(method):
    ctx=ssl.create_default_context(cafile=str(directcert[0]));ctx.minimum_version=ssl.TLSVersion.TLSv1_3
    with socket.create_connection(('127.0.0.1',ctl),timeout=4) as tcp,ctx.wrap_socket(tcp,server_hostname=host) as ss:
     post=method=='POST';req=method+' /.well-known/codex-relay-edge/v1/'+('enroll' if post else 'policy')+' HTTP/1.1\r\nHost: '+host+':9443\r\nConnection: close\r\n'+('Authorization: Bearer '+pair+'\r\n' if post else '')+'\r\n';ss.sendall(req.encode());res=http.client.HTTPResponse(ss);res.begin();j=json.load(res)
     if res.status!=200 or j['endpoint']!='https://synth.example.invalid/v1/compress' or (not post and 'material' in j):raise RuntimeError('stock pairing failed')
     return j
   if published:
    policy('前向保密')
    gate_ui.verify_published_high_upgrade(candidate,sha,enroll,peer_matrix,high,upgrade_host)
    return
   if setup_probe:
    gate_ui.check_fresh_profile(cfg,opts,host,directcert,enroll,oldcheck,peer_matrix)
    # The legacy operator-configured fixture below is intentionally a different owner/state
    # directory; stop the previous listener first. Live flips within each fixture keep it up.
    call('/api/admin/plugins/instances/disable',{'id':row['id']})
   # The old peer stays up. New-source gateway tests run in-process and never bind its 8792.
   for label,mode in [('標準','standard'),('前向保密','forward-secret'),('關閉','off')]:
    policy(label);oldcheck(mode=='off',mode)
    info=enroll('GET')
    if info['mode']!=mode:raise RuntimeError('wrong fresh policy after live update')
    print('independent control TLS 127.0.0.1:9443 / confirmed '+mode, flush=True)
    if mode!='off':
     v=enroll('POST')
     if info['mode']!=mode or v['mode']!=mode:raise RuntimeError('wrong RS control policy')
     # The stock RS test uses the actual peer implementation via the same packaged source. No admin values are printed.
     peer_matrix((pair+'~'+v['material']) if mode=='standard' else v['material'],mode)
   gate_ui.verify_cycle(enroll,oldcheck,peer_matrix,high)
   print('stock 3.70.0 / old real binary one unchanged PID / new peer all three policies: PASS',flush=True)
  except Exception as err:badlog(err)
if __name__=='__main__':main()
