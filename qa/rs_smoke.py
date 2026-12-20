#!/usr/bin/env python3
"""Offline A/B smoke harness. Use exclusively with an isolated, disposable, loopback-only RS installation."""
import base64
import hashlib
import http.client
import http.cookies
import http.server
import json
import os
from pathlib import Path
import secrets
import signal
import socket
import subprocess
import sys
import tempfile
import threading
import time
from urllib.parse import urlsplit

ROOT = os.environ["LAB_RS_URL"]
assert ROOT == "http://127.0.0.1:18180"
assert [s.split(":", 1)[0].strip() for s in open("/proc/net/dev") if ":" in s] == ["lo"], "refuse non-isolated network"
PKG, REV = Path(sys.argv[1]), sys.argv[2]
assert REV in {"A", "B"}
OUT = Path(os.environ["LAB_STATE"])
pair = secrets.token_urlsafe(36)
upkey = "fixture-" + secrets.token_hex(24)
cookie = ""
results = {"variant": REV, "fixtures":{}}

def post_json(j):
    return json.dumps(j, separators=(",", ":"), ensure_ascii=False).encode()

def call(method, path, headers=None, body=None, base=ROOT, timeout=15, accept_truncated=False):
    u = urlsplit(base)
    assert u.hostname == "127.0.0.1"
    c = http.client.HTTPConnection(u.hostname, u.port, timeout=timeout)
    try:
        start = time.monotonic_ns()
        c.request(method, path, body=body, headers=headers or {})
        r = c.getresponse()
        head = dict((k.lower(), v) for k,v in r.getheaders() if k.lower() != "set-cookie")
        for item in r.headers.get_all("set-cookie", []):
            if item.startswith("cpr_session="): head["set-cookie"] = item
        timing = (time.monotonic_ns()-start)/1e6
        if not accept_truncated:
            return r.status, head, r.read(), timing
        saved = bytearray()
        try:
            while one := r.read1(8192):
                saved.extend(one)
                assert len(saved) <= 128 * 1024, "Unexpected test response size"
        except http.client.IncompleteRead as e:
            saved.extend(e.partial)
        except (ConnectionError, socket.timeout):
            pass
        return r.status, head, bytes(saved), timing
    finally:
        c.close()

def admin(path, data=None, archive=None):
    global cookie
    h = {"Origin":ROOT,"Accept":"application/json"}
    if cookie: h["Cookie"] = cookie
    if archive is not None:
        method, body, h["Content-Type"] = "POST", archive, "application/gzip"
    elif data is not None:
        method, body, h["Content-Type"] = "POST", post_json(data), "application/json"
    else:
        method, body = "GET", None
    st, headers, out, _ = call(method, path, h, body)
    if headers.get("set-cookie"):
        jar = http.cookies.SimpleCookie(); jar.load(headers["set-cookie"])
        if "cpr_session" in jar: cookie = "cpr_session=" + jar["cpr_session"].value
    j = json.loads(out)
    if not 200 <= st < 300:
        # No raw response bodies, source data, or credentials in the report.
        val = j.get("error") or j
        summary = val.get("message","") if isinstance(val,dict) else ""
        for secret in (pair, upkey, os.environ["LAB_ADMIN_PASSWORD"]):
            summary = summary.replace(secret, "[redacted]")
        raise RuntimeError(f"{method} {path.split('?')[0]}: HTTP {st}, {str(j.get('code',''))[:20]}, {summary[:220]}")
    return j.get("data", j)

def rows(v):
    if isinstance(v,list): return v
    return v.get("items") or v.get("instances") or []
def event(kind, data):
    return b"event: "+kind.encode()+b"\ndata: "+post_json({"type":kind,**data})+b"\n\n"
def fixture():
    return [event("response.created",{"response":{"id":"resp_smoke","status":"in_progress"}}),
            event("response.output_text.delta",{"sequence_number":1,"delta":"first \u6e2c\u8a66"}),
            event("response.output_text.delta",{"sequence_number":2,"delta":" second"}),
            event("response.completed",{"response":{"id":"resp_smoke","status":"completed","output":[],"usage":{"input_tokens":4,"output_tokens":3,"total_tokens":7}}})]
frames = fixture()
cut = 0
requests_seen = []
class Model(http.server.BaseHTTPRequestHandler):
    protocol_version="HTTP/1.1"
    def log_message(self,*_): pass
    def do_GET(self):
        if self.path.split("?")[0] != "/v1/models":
            self.send_error(404);return
        buf=post_json({"object":"list","data":[{"id":"gpt-5","object":"model","owned_by":"offline"}]})
        self.send_response(200);self.send_header("Content-Type","application/json");self.send_header("Content-Length",str(len(buf)));self.end_headers();self.wfile.write(buf)
    def do_POST(self):
        if self.path.split("?")[0]!="/v1/responses": self.send_error(404);return
        data=self.rfile.read(int(self.headers.get("Content-Length",0)))
        requests_seen.append((hashlib.sha256(data).hexdigest(), "x-relay-key" in self.headers, self.headers.get("Authorization")==("Bearer "+upkey)))
        self.send_response(200);self.send_header("Content-Type","text/event-stream");self.send_header("Transfer-Encoding","chunked");self.end_headers()
        try:
            for idx,frame in enumerate(frames):
                self.wfile.write(("%x\r\n"%len(frame)).encode()+frame+b"\r\n");self.wfile.flush()
                if cut and idx + 1 == cut:
                    self.close_connection=True
                    self.connection.shutdown(socket.SHUT_RDWR);return
                if idx==0 or idx%6==0: time.sleep(.005)
            self.wfile.write(b"0\r\n\r\n");self.wfile.flush()
        except (OSError,ConnectionError): pass

def z(args, buf, check=True):
    return subprocess.run(["zstd","-q","-c",*args],input=buf,stdout=subprocess.PIPE,stderr=subprocess.PIPE,check=check).stdout
def dict_decode(wire, req, check=True):
    if not req: return z(["-d"], wire, check=check)
    with tempfile.NamedTemporaryFile(dir=OUT) as d:
        d.write(b"\0"+req[-96*1024:]);d.flush()
        return z(["-d","-D",d.name],wire,check=check)
def report(stage):
    results["stage"]=stage
    (OUT/"relay-smoke-results.json").write_text(json.dumps(results, sort_keys=True, indent=2))
    print("stage:",stage,flush=True)

def run(after_functional=None):
    global frames,cut
    server=http.server.ThreadingHTTPServer(("127.0.0.1",0),Model)
    thread=threading.Thread(target=server.serve_forever,daemon=True);thread.start()
    admin("/api/auth/login",{"mode":"admin","username":os.environ["LAB_ADMIN_USER"],"password":os.environ["LAB_ADMIN_PASSWORD"]})
    assert cookie
    report("authenticated")
    archive=PKG.read_bytes();digest=hashlib.sha256(archive).hexdigest()
    browser_upload=os.environ.get("LAB_WEB_UPLOAD") == "1"
    if browser_upload:
        assert REV == "B", "Browser gate targets current RS packages."
        from rs_browser import install_in_browser
        installed_id,results["webUpload"]=install_in_browser(
            ROOT,PKG,os.environ["LAB_ADMIN_USER"],os.environ["LAB_ADMIN_PASSWORD"],digest,pair)
        v=next(a for a in rows(admin("/api/admin/plugins/artifacts")) if a["metadata"]["sha256"]==digest)
        install={"defaultInstanceId":installed_id}
    else:
        v=admin("/api/admin/plugins/artifacts/upload/verify",archive=archive)
        install=admin("/api/admin/plugins/artifacts/upload?sha256="+digest,archive=archive)
    instance_id=install["defaultInstanceId"]
    def instance(): return next(x for x in rows(admin("/api/admin/plugins/instances")) if x["id"]==instance_id)
    old=instance()
    assert old.get("compatibilityWarning") is None and old.get("loadError") is None,(bool(old.get("compatibilityWarning")),bool(old.get("loadError")))
    if browser_upload:
        assert old["artifactSha256"]==digest and old["enabled"] and not old["configurationRequired"]
    else:
        assert old["configurationRequired"] and not old["running"]
        update={"name":old["name"],"artifactSha256":digest,"enabled":True,"configuration":{},"secrets":{"relay-key":pair},"bindings":old["bindings"],"expectedRevision":old["revision"]}
        admin("/api/admin/plugins/instances/update",{"id":instance_id,"instance":update})
    deadline=time.monotonic()+12
    while time.monotonic()<deadline and not instance()["running"]: time.sleep(.12)
    info=instance()
    assert info["running"] and info.get("compatibilityWarning") is None,{"running":info.get("running"),"failureCode":(info.get("runtime",{}).get("failure") or {}).get("code")}
    md=v.get("metadata",v)
    con=md.get("contributes",{}).get("middleware",{})
    results["artifact"]={"sha256":digest,"displayName":md.get("displayName"),"paths":con.get("httpPaths"),"running":True,"overridden":False}
    if REV=="B":
        assert md.get("displayName")=="Codex Relay Edge"
        assert con["httpPaths"]==["/v1/compress","/v1/compress/*"]
        exact_root=call("GET","/v1/compress")
        assert exact_root[0]==404 and b"RELAY_ROUTE_NOT_FOUND" in exact_root[2]
    report("installed-enabled-no-override")
    admin("/api/admin/accounts/import",{"provider":"openai","data":{"authentication_kind":"api_key","name":"local-synthetic","base_url":f"http://127.0.0.1:{server.server_port}/v1","api_key":upkey,"protocol":"responses","transport":"http"}})
    mk=admin("/api/admin/client-keys/create",{"name":"offline-smoke","groupIds":[],"maxConcurrency":8,"requestsPerMinute":0})
    model_auth={"Authorization":"Bearer "+mk["plaintextKey"]}
    hdr={"X-Relay-Codec":"zstd-r1","X-Relay-Key":pair,**model_auth}
    for _ in range(15):
        direct=call("GET","/v1/models",model_auth)
        if direct[0]==200: break
        time.sleep(.2)
    assert direct[0]==200,("direct models",direct[0])
    missing_pair=call("GET","/v1/compress/models",model_auth)[0]
    assert missing_pair in (401,403),("no pair",missing_pair)
    missing_model=call("GET","/v1/compress/models",{"X-Relay-Key":pair,"X-Relay-Codec":"zstd-r1"})[0]
    assert missing_model in (401,403),("no model auth",missing_model)
    r=call("GET","/v1/compress/models",hdr)
    assert r[0]==200 and r[1].get("x-relay-codec")=="zstd-r1",("compressed models",r[0],r[1].get("content-type"))
    a=json.loads(direct[2]);b=json.loads(dict_decode(r[2],b""))
    def ids(doc): return sorted(x["id"] for x in doc["data"])
    for _ in range(8):
        if ids(a)==ids(b): break
        time.sleep(.25)
        a=json.loads(call("GET","/v1/models",model_auth)[2])
        fresh=call("GET","/v1/compress/models",hdr)
        b=json.loads(dict_decode(fresh[2],b""))
    assert ids(a)==ids(b),("catalogs disagree",ids(a),ids(b))
    neighbors=call("GET","/v1/compression",model_auth)
    assert neighbors[1].get("x-relay-codec") is None
    results["access"]={"noPair":missing_pair,"noModel":missing_model,"models":r[0],"neighbor":neighbors[0]}
    report("authenticated-models-roundtrip")
    req=post_json({"model":"gpt-5","input":"Respond briefly.","stream":True})
    plain={**model_auth,"Content-Type":"application/json"}
    coded={**hdr,"Content-Type":"application/zstd","X-Relay-Content-Type":"application/json","X-Relay-Id":hashlib.sha256(req).hexdigest()}
    packed=z(["-5"],req)
    cases={"small":fixture()}
    if len(sys.argv)>3:
        for name,blocks in json.loads(Path(sys.argv[3]).read_text()).items():
            cases[name]=[base64.b64decode(s,validate=True) for s in blocks]
    for k in ("mixed","mixed_text"):
        if k in cases:
            # The stock fixture contains an internal completed event. Real gateways
            # stop there. Also run a legal single-response stream with the same data.
            body=[f for f in cases[k] if not f.startswith(b"event: response.completed")]
            ending=[f for f in cases[k] if f.startswith(b"event: response.completed")]
            if ending: cases[k+"_terminal_last"]=body+[ending[-1]]
    for name,blocks in cases.items():
        frames=blocks
        direct=call("POST","/v1/responses",plain,req)
        via=call("POST","/v1/compress/responses",coded,packed)
        assert direct[0]==200 and via[0]==200 and via[1].get("x-relay-codec")=="zstd-r1",(name,direct[0],via[0],via[1].get("content-type"))
        decoded=dict_decode(via[2],req)
        assert decoded==direct[2],(name,len(decoded),len(direct[2]),"direct != decoded")
        results["fixtures"][name]={"plainBytes":len(decoded),"wireBodyBytes":len(via[2]),"remainingPercent":round(100*len(via[2])/max(1,len(decoded)),3),"sha256":hashlib.sha256(decoded).hexdigest(),"exactVsDirect":True}
        report("fixture:"+name)
    assert requests_seen and all(not pair_seen and ok for _,pair_seen,ok in requests_seen)
    frames=fixture();cut=3
    try:
        x=call("POST","/v1/compress/responses",coded,packed,accept_truncated=True)
        assert x[0]==200 and x[1].get("x-relay-codec")=="zstd-r1"
        prefix=dict_decode(x[2],req,check=False)
        assert b"response.output_text.delta" in prefix, "Test never received a positive prefix"
        assert b"response.completed" not in prefix
    finally: cut=0
    results["cutWithoutSuccess"]={"partialTextReceived":True,"decodedBytes":len(prefix)}
    if after_functional:
        after_functional(server,model_auth["Authorization"],pair,upkey,results)
    if REV=="B":
        # Stop only this disposable test host's worker; pin its identity with a pidfd.
        # Match both lineage and exact executable digest to avoid ever signaling other processes.
        import tarfile
        with tarfile.open(PKG,"r:gz") as tf:
            expected=hashlib.sha256(tf.extractfile("bin/relay-edge").read()).digest()
        def parent(pid):
            for ln in Path(f"/proc/{pid}/status").read_text().splitlines():
                if ln.startswith("PPid:"): return int(ln.split()[1])
            return 0
        def descendant(pid,root):
            for _ in range(40):
                if pid==root: return True
                if pid<2: return False
                pid=parent(pid)
            return False
        root=int(os.environ["LAB_RS_PID"]); handles=[]
        for item in Path("/proc").iterdir():
            if not item.name.isdecimal(): continue
            fd=None
            try:
                pid=int(item.name); exe=item/"exe"
                if not os.readlink(exe).endswith("/bin/relay-edge") or not descendant(pid,root): continue
                fd=os.pidfd_open(pid)
                if hashlib.sha256(exe.read_bytes()).digest()!=expected: continue
                handles.append(fd);fd=None
            except (OSError,ValueError): pass
            finally:
                if fd is not None: os.close(fd)
        assert len(handles)==1,("isolated worker count",len(handles))
        fd=handles[0]
        try:
            signal.pidfd_send_signal(fd,signal.SIGSTOP)
            normal=call("GET","/v1/models",model_auth,timeout=2)[0]
            mgmt=call("GET","/api/admin/plugins/instances",{"Cookie":cookie},timeout=2)[0]
            prefix_peer=call("GET","/v1/compression",model_auth,timeout=2)[0]
            results["workerStopped"]={"models":normal,"admin":mgmt,"neighbor":prefix_peer}
            assert (normal,mgmt,prefix_peer)==(200,200,neighbors[0])
        finally:
            signal.pidfd_send_signal(fd,signal.SIGCONT);os.close(fd)
    # With the worker disabled, native model/admin routes must remain independent.
    admin("/api/admin/plugins/instances/disable",{"id":instance_id})
    assert call("GET","/v1/models",model_auth,timeout=4)[0]==200
    assert any(i["id"]==instance_id for i in rows(admin("/api/admin/plugins/instances")))
    results["disabledModelAndAdmin"]=True
    if REV=="B":
        disabled=instance()
        deadline=time.monotonic()+12
        while disabled["running"] and time.monotonic()<deadline:
            time.sleep(.1)
            disabled=instance()
        assert not disabled["enabled"] and not disabled["running"]
        # Restart using the saved secret. Never copy or resend secret material.
        admin("/api/admin/plugins/instances/update",{"id":instance_id,"instance":{
            "name":disabled["name"],"artifactSha256":digest,"enabled":True,
            "configuration":{},"bindings":disabled["bindings"],"expectedRevision":disabled["revision"]}})
        deadline=time.monotonic()+12
        while time.monotonic()<deadline and not instance()["running"]: time.sleep(.1)
        resumed=instance()
        assert resumed["running"] and resumed.get("compatibilityWarning") is None
        assert call("GET","/v1/models",model_auth,timeout=4)[0]==200
        assert call("GET","/v1/compress/models",hdr,timeout=4)[0]==200
        assert call("GET","/v1/compress/models",{**hdr,"X-Relay-Key":secrets.token_urlsafe(36)},timeout=4)[0]==401
        results["restart"]={"running":True,"ordinaryApi":200,"retainedPair":200,"wrongPair":401,"resentSecret":False}
    report("completed")
    server.shutdown()

if __name__=="__main__":
    try: run()
    except Exception as exc:
        results["failureType"]=type(exc).__name__
        report("failed-after:"+str(results.get("stage","start")))
        raise
