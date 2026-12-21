"""Extra opt-in release qualification. Requires the existing isolated stock_matrix harness."""
import json, os, re, time, urllib.error, urllib.request
from pathlib import Path

class SetupProbe:
 def __init__(self,call,sess,origin,instance,sha,d):
  self.call,self.sess,self.origin,self.instance,self.sha,self.d=call,sess,origin,instance,sha,d
 def row(self):
  return next(r for r in self.call('/api/admin/plugins/instances')[1]['data'] if r['id']==self.instance)
 def api(self):
  r=self.row()
  return f"/api/admin/plugins/extensions/{self.instance}/{r['artifactSha256']}/{r['revision']}/api/settings"
 def raw(self,body=None,authenticated=True):
  # The synthetic admin session never leaves this loopback fixture.
  url=self.origin+self.api();data=None if body is None else json.dumps(body).encode()
  req=urllib.request.Request(url,data=data,headers={**({'Content-Type':'application/json'} if data is not None else {}),'Origin':self.origin,'Referer':self.origin+'/'})
  try:
   with (self.sess if authenticated else urllib.request.build_opener(urllib.request.ProxyHandler({}))).open(req,timeout=18) as r:return r.status,json.load(r)
  except urllib.error.HTTPError as e: return e.code,json.loads(e.read() or b'{}')
 def update(self,mode):
  code,info=self.raw();assert code==200,(code,str(info)[:200])
  status,result=self.raw({'mode':mode,'revision':info['revision']})
  assert status==200,(mode,status,str(result)[:140])
  for _ in range(50):
   sc,res=self.raw()
   if sc==200 and res['mode']==mode:return
   time.sleep(.1)
  raise AssertionError('requested tier never verified active')
 def upgrade_from_off(self,candidate,oldsha):
  row=self.row();assert row['running'] and row['secretFields']==['relay-key'] and row['artifactSha256']==oldsha
  if os.environ.get('RELAY_STOCK_WEB'):
   self.browser_install(candidate)
  else:
   self.call('/api/admin/plugins/artifacts/upload?sha256='+self.sha,candidate,True)
   self.call('/api/admin/plugins/instances/switch-version',{'id':self.instance,'target':{'artifactSha256':self.sha,'expectedRevision':row['revision']}})
  r=self.row();assert r['artifactSha256']==self.sha and r['running'] and r['configuration']==row['configuration'] and r['secretFields']==['relay-key']
  code,j=self.raw();assert code==200 and j['mode']=='off' and not j['originReady'],(code,str(j)[:160])
  assert self.raw(authenticated=False)[0] in (401,403)
  assert self.raw({'mode':'standard','revision':j['revision']})[0]==409
  assert self.raw({'mode':'off','revision':j['revision'],'instanceId':'other'})[0]==400
  assert self.raw({'mode':'not-a-tier','revision':j['revision']})[0]==400
  assert self.row()['revision']==j['revision']
  if os.environ.get('RELAY_STOCK_WEB'): self.check_browser()
  print('SETUP: official old Off -> candidate; one unchanged secret, ready without new fields; unauthorized/wrong schema/stale/missing trust fail without change',flush=True)
 def browser_install(self,package):
  from playwright.sync_api import sync_playwright
  from urllib.request import HTTPCookieProcessor
  with sync_playwright() as pw:
   b=pw.chromium.launch(executable_path=os.environ.get('CHROMIUM','/usr/bin/chromium'),headless=True,args=['--no-sandbox'])
   ctx=b.new_context(locale='en-US');jar=next(c.cookiejar for c in self.sess.handlers if isinstance(c,HTTPCookieProcessor))
   ctx.add_cookies([{'name':c.name,'value':c.value,'url':self.origin,'httpOnly':True,'sameSite':'Lax'} for c in jar])
   p=ctx.new_page();p.goto(self.origin+'/plugins',wait_until='networkidle',timeout=20000)
   p.get_by_role('button',name=re.compile('^(?:Install plugin|安装插件|安裝插件)$')).click()
   dlg=p.get_by_role('dialog').last
   dlg.locator('input[type=file]').set_input_files({'name':'codex-relay-edge.tar.gz','mimeType':'application/gzip','buffer':package})
   dlg.get_by_role('button',name=re.compile('^(?:Next|下一步)$')).click()
   new=dlg.get_by_role('button',name=re.compile('^(?:Install new version|安装新版本|安裝新版本)$'));new.wait_for(timeout=15000)
   out=os.environ.get('RELAY_UI_EVIDENCE')
   if out:dlg.screenshot(path=str(Path(out)/'rs-stock-upload-verified.png'))
   new.click()
   p.get_by_role('button',name=re.compile('^(?:Confirm switch|确认切换|確認切換)$')).click(timeout=15000)
   for _ in range(60):
    r=self.row()
    if r['artifactSha256']==self.sha and r['running']:break
    time.sleep(.15)
   else:raise AssertionError('stock UI did not activate the uploaded package')
   print('SETUP: uploaded actual candidate archive in unmodified stock SPA; verified and confirmed version switch without typing any configuration input',flush=True)
   b.close()
 def check_browser(self):
  from playwright.sync_api import sync_playwright
  from http.cookiejar import CookieJar
  from urllib.request import HTTPCookieProcessor
  target=next(v['target'] for v in self.call('/api/admin/plugins/extensions')[1]['data'] if v['target']['instanceId']==self.instance)
  # A normal authenticated admin session, actual stock SPA & host iframe, actual packaged UI.
  with sync_playwright() as pw:
   b=pw.chromium.launch(executable_path=os.environ.get('CHROMIUM','/usr/bin/chromium'),headless=True,args=['--no-sandbox'])
   ctx=b.new_context(locale='zh-TW');jar=next(c.cookiejar for c in self.sess.handlers if isinstance(c,HTTPCookieProcessor))
   ctx.add_cookies([{'name':c.name,'value':c.value,'url':self.origin,'httpOnly':True,'sameSite':'Lax'} for c in jar])
   p=ctx.new_page();from urllib.parse import quote
   url=self.origin+'/plugins/'+quote(self.instance,safe='')+'/inner-transport'
   p.goto(url,wait_until='networkidle',timeout=20000)
   frame=p.frame_locator('iframe').first
   group=frame.locator('fieldset');group.wait_for(timeout=10000)
   group.locator('input:checked').wait_for(timeout=8000)
   assert group.locator('input[type=radio]').count()==3
   assert group.locator('input:checked').input_value()=='off'
   assert frame.get_by_text('未填寫').count()==0 and not frame.locator('details').get_attribute('open')
   assert frame.locator('input:not([type=radio])').count()==0
   group.locator('input[value=standard]').click()
   assert group.locator('input:checked').input_value()=='off'
   from playwright.sync_api import expect
   expect(frame.locator('#notice')).to_contain_text('配對',timeout=5000)
   assert group.locator('label').all_inner_texts()==['關閉','標準','前向保密']
   out=os.environ.get('RELAY_UI_EVIDENCE')
   if out:
    ep=Path(out);ep.mkdir(parents=True,exist_ok=True)
    p.locator('iframe').first.screenshot(path=str(ep/'rs-protection-missing-origin.png'))
   frame.locator('#setupAction').click();assert frame.locator('details').get_attribute('open') is not None
   assert frame.locator('input:not([type=radio])').count()==0
   # Open the real stock generic Settings dialog as well. It owns the secret field template.
   p.goto(self.origin+'/plugins',wait_until='networkidle')
   p.get_by_role('button',name='Manage Codex Relay Edge').or_(p.get_by_role('button',name='管理 Codex Relay Edge')).first.click(timeout=5000)
   dialog=p.get_by_role('dialog').first
   buttons=dialog.get_by_role('button')
   for button in buttons.all():
    label=(button.get_attribute('aria-label') or '').lower()
    if label in ('settings','plugin settings','配置','設置','設定','设置','插件设置','插件設定','外掛設定','外掛設置'):
     button.click();break
   legacy=p.locator('[data-secret-field="inner-key"]')
   legacy.wait_for(timeout=5000);assert legacy.locator('input').input_value()==''
   assert legacy.locator('input').get_attribute('aria-label')=='inner-key'
   help_button=legacy.get_by_role('button',name=re.compile(r'inner-key',re.I)).first
   help_button.click(timeout=5000)
   p.get_by_role('tooltip').get_by_text('留空即可',exact=False).wait_for(timeout=5000)
   help_button.press('Escape')
   assert p.locator('[data-secret-field="relay-key"]').count()==1
   assert p.locator('[data-schema-control]').count()==0 and p.locator('[data-schema-json-control]').count()==0
   if out:p.get_by_role('dialog').last.screenshot(path=str(ep/'rs-stock-generic-upgrade-credentials.png'))
   print('SETUP: generic stock settings shows 0 new required inputs; stock renders optional legacy and existing relay secrets; no policy/advanced fields for an old Off upgrade',flush=True)
   print('SETUP: stock Chromium page: 3 radios, Off selected, no placeholder, 0 free-text crypto inputs, hidden Advanced, blocked origin leaves Off selected',flush=True)
   b.close()
 def check_fresh_profile(self,cfg,opts,host,direct,enroll,oldcheck,peer):
  del host
  sc,info=self.raw();assert sc==200
  assert info.get('profilePath'), 'stock process clears HOME; a real permanent default is required'
  # Keep all state inside this isolated test, not the host service account's real home.
  # An admin-provisioned directory mirrors a service with a dedicated state volume.
  root=self.d/'managed-state';root.mkdir(mode=0o700)
  r=self.row();self.call('/api/admin/plugins/instances/update',{'id':self.instance,'instance':{'name':r['name'],'artifactSha256':r['artifactSha256'],'enabled':True,'configuration':{'inner-state-dir':str(root)},'bindings':r['bindings'],'secrets':{},'expectedRevision':r['revision']}})
  sc,info=self.raw();assert sc==200
  path=Path(info['profilePath']);assert path.resolve().is_relative_to(root.resolve())
  path.parent.mkdir(parents=True,exist_ok=True,mode=0o700);path.parent.chmod(0o700)
  profile={'inner-public-endpoint':'https://synth.example.invalid/v1/compress','pair-origin-listen':'127.0.0.1:9443','pair-origin-cert':str(direct[0]),'pair-origin-key':str(direct[1]),'pair-origin-trusted-bearer':True}
  path.write_text(json.dumps(profile));path.chmod(0o600)
  def enable_again():
   self.call('/api/admin/plugins/instances/disable',{'id':self.instance})
   r=self.row()
   self.call('/api/admin/plugins/instances/update', {'id':self.instance,'instance':{'name':r['name'],'artifactSha256':r['artifactSha256'],'enabled':True,'configuration':r['configuration'],'bindings':r['bindings'],'secrets':{},'expectedRevision':r['revision']}})
  sc,ready=self.raw();assert sc==200 and not ready['originReady'] and ready['mode']=='off'
  if os.environ.get('RELAY_STOCK_WEB'):self.browser_toggle()
  else:self.update('standard')
  assert self.row()['secretFields']==['relay-key'];material=enroll('POST')['material']
  peer(opts['instance']['secrets']['relay-key']+'~'+material,'standard')
  self.update('forward-secret')
  first=enroll('POST')['material'];assert first.startswith('cre2.') and set(self.row()['secretFields'])=={'relay-key','inner-key'}
  assert first not in json.dumps(self.raw()[1]) and first not in json.dumps(self.row())
  peer(first,'forward-secret')
  enable_again();assert self.raw()[1]['mode']=='forward-secret' and enroll('POST')['material']==first
  peer(first,'forward-secret');self.update('off');oldcheck(True,'off')
  # A previously used identity removed out-of-band must never be silently recreated.
  r=self.row();self.call('/api/admin/plugins/instances/update',{'id':self.instance,'instance':{'name':r['name'],'artifactSha256':r['artifactSha256'],'enabled':True,'configuration':r['configuration'],'bindings':r['bindings'],'secrets':{'inner-key':None},'expectedRevision':r['revision']}})
  sc,info=self.raw();assert sc==200 and info['originReady']
  status,msg=self.raw({'mode':'forward-secret','revision':info['revision']})
  assert status==409 and msg['code']=='restore' and self.raw()[1]['mode']=='off'
  print('SETUP: empty old Off + private trusted profile -> exactly one mode selection; Standard used original credential, High generated once in RS, reused after restart, lost key never regenerated',flush=True)
 def browser_toggle(self):
  from playwright.sync_api import sync_playwright
  from urllib.request import HTTPCookieProcessor
  from urllib.parse import quote
  with sync_playwright() as pw:
   b=pw.chromium.launch(executable_path=os.environ.get('CHROMIUM','/usr/bin/chromium'),headless=True,args=['--no-sandbox'])
   ctx=b.new_context(locale='zh-TW');jar=next(c.cookiejar for c in self.sess.handlers if isinstance(c,HTTPCookieProcessor))
   ctx.add_cookies([{'name':c.name,'value':c.value,'url':self.origin,'httpOnly':True,'sameSite':'Lax'} for c in jar])
   p=ctx.new_page();p.goto(self.origin+'/plugins/'+quote(self.instance,safe='')+'/inner-transport',wait_until='networkidle')
   f=p.frame_locator('iframe').first;f.locator('input[value=off]:checked').wait_for(timeout=10000)
   f.locator('input[value=standard]').click()
   from playwright.sync_api import expect
   expect(f.locator('input[value=standard]')).to_be_checked(timeout=12000)
   expect(f.locator('#configured')).to_have_text('ChaCha20-Poly1305',timeout=10000)
   out=os.environ.get('RELAY_UI_EVIDENCE')
   if out:p.locator('iframe').first.screenshot(path=str(Path(out)/'rs-standard-active.png'))
   print('SETUP: clicking the actual stock-hosted radio applied Standard, active transport confirmed on the refreshed iframe; no other inputs',flush=True)
   b.close()
 def verify_cycle(self,manual,enroll,oldcheck,peer,original):
  # Earlier stock matrix seeded a pre-existing High credential and returned the policy to Off.
  prev=self.raw()[1]['revision']
  for mode in ('standard','forward-secret','standard','off'):
   self.update(mode)
   if mode=='forward-secret':
    payload=enroll('POST');assert payload['material']==original
    peer(original,mode)
   assert enroll('GET')['mode']==mode
   oldcheck(mode=='off',mode)
  assert self.raw({'mode':'standard','revision':prev})[0]==409
  print('SETUP: revision-checked transitions through actual stock admin route: Standard -> High -> Standard -> Off; old key retained; same socket, current policy, no silent fallback',flush=True)


 def verify_published_high_upgrade(self, candidate, original_sha, enroll, peer, original):
  # Fresh database: the released build is running High before RS has ever seen the candidate.
  assert original_sha=="c287e84d0e5e152728fd1e91c45fa8d214778f057d032ae558c5e6a9daf371e7"
  before=self.row();assert before["artifactSha256"]==original_sha and before["running"]
  assert enroll('GET')['mode']=='forward-secret' and enroll('POST')['material']==original
  peer(original,'forward-secret')
  if os.environ.get('RELAY_STOCK_WEB'):
   self.browser_install(candidate)
  else:
   self.call('/api/admin/plugins/artifacts/upload?sha256='+self.sha,candidate,True)
   self.call('/api/admin/plugins/instances/switch-version',{'id':self.instance,'target':{'artifactSha256':self.sha,'expectedRevision':before['revision']}})
  after=self.row();assert after["artifactSha256"]==self.sha and after["running"]
  for field in ("configuration","bindings","secretFields"):
   assert before[field]==after[field], f'{field} unexpectedly changed during the first upgrade'
  assert self.raw()[1]['mode']=='forward-secret' and enroll('POST')['material']==original
  peer(original,'forward-secret')
  print('SETUP: published 0.2.2 c287e84d High -> first install of new candidate; exact configuration, bindings and original protected credential retained; same enrolled peer completes before/after, no replacement',flush=True)
