#!/usr/bin/env python3
"""Build a deterministic, platform-matched Orca plugin folder ZIP. Run from any directory."""
import argparse
import base64
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import zipfile

ROOT = Path(__file__).resolve().parent
VERSION = json.loads((ROOT / "plugin" / "orca-plugin.json").read_text())["version"]
MODS = ("github.com/zalando/go-keyring","github.com/godbus/dbus/v5","github.com/danieljoos/wincred","github.com/breml/rootcerts","github.com/cloudflare/circl","github.com/flynn/noise","golang.org/x/crypto","github.com/Microsoft/go-winio", "github.com/klauspost/compress", "golang.org/x/sys", "golang.org/x/term")

def main():
    p = argparse.ArgumentParser()
    p.add_argument("--go", default="go")
    p.add_argument("--output", type=Path, default=ROOT.parent / "dist")
    p.add_argument("--target",choices=("windows-x64","linux-x64","linux-arm64"),required=True)
    a = p.parse_args()
    system,arch=a.target.split("-")
    go = str(Path(a.go).resolve()) if os.path.sep in a.go else a.go
    env = dict(os.environ, GOOS=system, GOARCH={"x64":"amd64","arm64":"arm64"}[arch], CGO_ENABLED="0", GOWORK="off")
    def run(*args):
        return subprocess.check_output([go, *args], env=env, cwd=ROOT / "peer", text=True).strip()
    with tempfile.TemporaryDirectory(prefix="orca-build-") as td:
        stage = Path(td) / "codex-relay-edge"
        shutil.copytree(ROOT/"plugin", stage)
        # Both Orca isolated guests and its one-document panel shell allow inline
        # local assets. Hash only our immutable UI, with no network permission.
        ui=(stage/"panel.html").read_text(); js=(stage/"panel.mjs").read_text(); css=(stage/"panel.css").read_text()
        if "</script" in js.lower() or "</style" in css.lower(): raise RuntimeError("Unsafe inline delimiter")
        def sri(s): return base64.b64encode(hashlib.sha256(s.encode()).digest()).decode()
        ui=ui.replace("script-src 'self'; style-src 'self'",f"connect-src 'none'; script-src 'sha256-{sri(js)}'; style-src 'sha256-{sri(css)}'")
        ui=ui.replace('<link rel="stylesheet" href="panel.css">','<style>'+css+'</style>').replace('<script type="module" src="panel.mjs"></script>','<script type="module">'+js+'</script>')
        if "<style>" not in ui or "script-src 'sha256-" not in ui or 'src="panel.mjs"' in ui: raise RuntimeError("Incomplete panel build")
        (stage/"panel.html").write_text(ui);(stage/"panel.css").unlink();(stage/"panel.mjs").unlink()
        (stage/"bin").mkdir()
        exe = stage/"bin"/("codex-relay-peer.exe" if system=="windows" else "codex-relay-peer")
        run("build","-mod=readonly","-trimpath","-buildvcs=false","-ldflags=-s -w -buildid=","-o",str(exe),".")
        raw=exe.read_bytes()
        if len(raw)>45*1024*1024: raise RuntimeError("Invalid executable")
        if system=="windows":
            off=int.from_bytes(raw[60:64],"little")
            if raw[:2]!=b"MZ" or raw[off:off+6]!=b"PE\0\0\x64\x86": raise RuntimeError("Not Windows x64")
        elif raw[:6]!=b"\x7fELF\x02\x01" or int.from_bytes(raw[18:20],"little")!={"x64":62,"arm64":183}[arch]:
            raise RuntimeError("Not a matching Linux ELF")
        (stage/"bundle.json").write_text(json.dumps({"sha256":hashlib.sha256(raw).hexdigest(),"version":VERSION,"target":a.target})+"\n")
        shutil.copyfile(ROOT.parent / "LICENSE", stage / "LICENSE")
        (stage/"licenses").mkdir()
        goroot = Path(run("env","GOROOT"))
        license_file = goroot/"LICENSE"
        # Debian/Ubuntu split the toolchain notices out of GOROOT.
        if not license_file.exists() and goroot.parent == Path("/usr/lib") and goroot.name.startswith("go-"):
            license_file = Path("/usr/share/doc")/("golang-"+goroot.name[3:]+"-go")/"copyright"
        shutil.copyfile(license_file,stage/"licenses"/"Go.txt")
        for m in MODS:
            mod=json.loads(run("list","-m","-json",m)); folder=Path(mod["Dir"])
            f=next((f for f in (folder/"LICENSE",folder/"LICENSE.txt",folder/"COPYING") if f.is_file()),None)
            if not f: raise RuntimeError("Missing dependency license: "+m)
            shutil.copyfile(f,stage/"licenses"/(m.replace("/","_")+".txt"))
            if m=="github.com/breml/rootcerts":shutil.copyfile(folder/"LICENSE.certificates",stage/"licenses"/"Mozilla-root-certificates.txt")
        a.output.mkdir(parents=True,exist_ok=True)
        out=a.output / f"codex-relay-edge-orca-{VERSION}-{a.target}.zip"
        with zipfile.ZipFile(out,"w") as z:
            for f in sorted(stage.rglob("*")):
                if f.is_file():
                    info=zipfile.ZipInfo((Path(stage.name)/f.relative_to(stage)).as_posix(),(2020,1,1,0,0,0))
                    info.create_system=3
                    info.external_attr=(0o100755 if f==exe else 0o100644)<<16
                    z.writestr(info,f.read_bytes(),compress_type=zipfile.ZIP_DEFLATED,compresslevel=9)
        digest=hashlib.sha256(out.read_bytes()).hexdigest()
        out.with_suffix(out.suffix+".sha256").write_text(f"{digest}  {out.name}\n")
        print(f"{digest}  {out} ({out.stat().st_size} bytes)")
if __name__=="__main__":
    main()
