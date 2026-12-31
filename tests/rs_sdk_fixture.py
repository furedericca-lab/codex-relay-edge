#!/usr/bin/env python3
"""Local, credential-free RPC host fixture. Runs the supplied RS *plugin*, not the RS server."""
import base64,hashlib,json,os,pathlib,struct,subprocess,sys,tarfile,tempfile,time
decode=base64.b64decode
encode=lambda b:base64.b64encode(b).decode()
def j(v):return json.dumps(v,separators=(",",":")).encode()
def get(f,n):
 out=bytearray()
 while len(out)<n:
  v=f.read(n-len(out))
  if not v:raise EOFError("plugin stopped")
  out.extend(v)
 return bytes(out)
def headers(v):return [{"name":k.lower(),"value":list(s.encode()) if legacy else encode(s.encode())} for k,vals in v.items() for s in vals]
def env(hs):
 q={}
 for h in hs:q.setdefault(h['name'].lower(),[]).append((bytes(h['value']) if legacy else decode(h['value'])).decode())
 return q
def load(package,mode):
 global proc,buf,seq,legacy
 # Purpose: exercise the historical archive only in the explicit legacy regression.
 # Rationale: released RPC 7 binaries cannot speak the candidate's RPC 9 framing.
 legacy=mode=='legacy'
 config=json.loads(sys.stdin.readline()); assert config['relay-key'].startswith('synthetic-')
 if not legacy:config['inner-policy']={'off':'關閉','standard':'標準','forward-secret':'前向保密'}[mode];config['inner-state-dir']=config.pop('fixtureState',tmp.name);config['inner-public-endpoint']=config.get('inner-public-endpoint','https://synthetic.invalid/v1/compress')
 with tarfile.open(package) as f:
  m=json.load(f.extractfile('plugin.json'));raw=f.extractfile('bin/relay-edge').read();assert hashlib.sha256(raw).hexdigest()==m['package']['files']['bin/relay-edge']
 protocol=m['package']['protocolVersion']
 assert protocol==(7 if legacy else 9)
 file=pathlib.Path(tmp.name)/'plugin';file.write_bytes(raw);file.chmod(0o700)
 proc=subprocess.Popen([str(file)],stdin=subprocess.PIPE,stdout=subprocess.PIPE,stderr=subprocess.DEVNULL,env={'PATH':os.defpath},cwd=tmp.name)
 buf={};seq=0
 hello=dict(protocol_version=protocol,artifact_sha256=hashlib.sha256(pathlib.Path(package).read_bytes()).hexdigest(),plugin_id=m['publisher']+'.'+m['name'],instance_id='fixture',generation=1,incarnation='synthetic-only',contributes=m['contributes'])
 if legacy:send({'type':'hello','handshake':hello},config)
 else:send({'type':'hello'},dict(hello,configuration=config))
 ready=recv()[0]
 assert ready['type']=='ready' and ready['protocol_version']==protocol
 print('ready',flush=True)
def send(m,data=None,body=b''):
 if os.getenv('RELAY_FIXTURE_TRACE'):print('send',m['type'],m.get('id'),m.get('method'),file=sys.stderr,flush=True)
 data=b'' if data is None else j(data)
 if data:m['data_bytes']=len(data)
 if not legacy and m['type']=='call':
  context=j(m.pop('context'));m['context_bytes']=len(context);data=context+data
 meta=j(m);f=proc.stdin;f.write(struct.pack('>IQ',len(meta),len(data)+len(body))+meta+data+body);f.flush()
def recv():
 f=proc.stdout;a,b=struct.unpack('>IQ',get(f,12));assert a<=65536 and b<=18*1024*1024;m=json.loads(get(f,a));v=get(f,b);dl=m.get('data_bytes',0);return m,json.loads(v[:dl]) if dl else None,v[dl:]
def run(q):
 global seq
 if q.get('stage')=='fixture_pid':return {'pid':proc.pid}
 seq+=1;i=2*seq-1;stage=q.get('stage','http')
 ctx=dict(call_id=i,instance_id='fixture',generation=1,incarnation='synthetic-only',stage=stage,timeout_ms=30000,resource_stream=False,resource_scope_id='fixture',request_id=str(i))
 if stage=='http':
  request=dict(settings=None,method=q['method'],uri=q['path'],version='HTTP/1.1',headers=headers(q['headers']),timeout_ms=30000)
  b=decode(q['body']);request['body']={'kind':'handle','handle':'in'} if b else {'kind':'empty'};buf['in']=b
  params=dict(settings_sources=None,request_id=str(i),call_id=str(i),parent_call_id=None,request=request)
  method='middleware.handle'
 else:
  params=dict(method=q.get('method') or 'GET',path=q.get('path') or 'transport',query='',content_type='application/json' if q.get('method')=='POST' else None,headers=[]);method='management.handle'
 send(dict(type='call',id=i,method=method,context=ctx),params,decode(q.get('body') or '') if stage!='http' else b'')
 if stage=='http':send({'type':'credit','id':i,'bytes':65536,'frames':16})
 result=None;chunks=[];fragment=bytearray();sequence=0;modelcalls=0;observed={}
 fixture=decode(q.get('response','')) if q.get('response') else b'data: synthetic text\n\ndata: [DONE]\n\n'
 while True:
  m,params,p=recv();t=m['type']
  if os.getenv('RELAY_FIXTURE_TRACE'):print('recv',t,m.get('id'),m.get('method'),file=sys.stderr,flush=True)
  if t in ('callback_consumed','suspend'):continue
  if t=='resume':send({'type':'resumed','id':i,'epoch':m['epoch']});continue
  if t=='error' or (t=='end' and (m.get('error') or params)):
   fault=m['error'] if legacy else params
   raise RuntimeError('plugin fault: '+fault.get('code','?'))
  if t=='callback':
   meth=m['method'];reply={};reply_body=b''
   if meth=='host.http.body_read':
    k=params['handle'];n=params['maximum_bytes'];v=buf.get(k,b'');reply_body=v[:min(n,q.get('chunk') or n)] if k=='out' else v[:n];buf[k]=v[len(reply_body):]
    if k=='out' and reply_body and q.get('pauseMs'):time.sleep(q['pauseMs']/1000)
    reply={'eof':not reply_body,'trailers':None}
   elif meth=='host.middleware.next':
    modelcalls+=1;observed=env(params['headers'])
    assert params['uri'].startswith('/v1/') and not params['uri'].startswith('/v1/compress')
    buf['out']=fixture
    reply=dict(status=200,version='HTTP/1.1',headers=headers({'Content-Type':['text/event-stream']}),body={'kind':'handle','handle':'out'},response=None,session=False)
   elif meth=='host.http.body_close':pass
   else:raise RuntimeError('unexpected host callback '+meth)
   send({'type':'result','id':m['id']},reply,reply_body);continue
  if t=='result':
   result=params;chunks.append(p)
   if q.get('early'):
    print(json.dumps({'head':True,'status':result['status'],'headers':env(result['headers'])}),flush=True)
    if p:print(json.dumps({'frame':encode(p)}),flush=True)
   # Stream may not be empty, so grant bounded credit as the real host does.
   if stage!='http':return {'status':params['status'],'headers':{},'body':encode(p),'modelCalls':0,'authOK':False}
   continue
  if t=='stream':
   send({'type':'credit','id':i,'bytes':len(p),'frames':1})
   if not legacy:
    assert m['sequence']==sequence
    sequence+=1;fragment.extend(p)
    if m['more']:continue
    p=bytes(fragment);fragment.clear()
   assert p and p[0]==0;chunks.append(p[1:])
   if q.get('early'):print(json.dumps({'frame':encode(p[1:])}),flush=True)
   continue
  if t=='end':
   assert not fragment
   return {'status':result['status'],'headers':env(result['headers']),'body':encode(b''.join(chunks)),'modelCalls':modelcalls,'authOK':bool(observed.get('authorization')==['Bearer synthetic-MODEL-secret'])}
  raise RuntimeError('unexpected '+t)
if __name__=='__main__':
 tmp=tempfile.TemporaryDirectory(prefix='relay-fixture-');load(*sys.argv[1:])
 try:
  for line in sys.stdin:
   print(json.dumps(run(json.loads(line)),separators=(',',':')),flush=True)
 finally:proc.kill();proc.wait();tmp.cleanup()
