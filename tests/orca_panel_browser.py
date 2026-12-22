"""Optional packaged UI check (not a native Orca Desktop test). Uses only an isolated fake host."""
import argparse
import os
import zipfile
from pathlib import Path

from playwright.sync_api import expect, sync_playwright


def run(archive, evidence):
    with zipfile.ZipFile(archive) as z:
        content = z.read("codex-relay-edge/panel.html")
    with sync_playwright() as pw:
        browser = pw.chromium.launch(
            executable_path=os.environ.get("CHROMIUM", "/usr/bin/chromium"),
            headless=True, args=["--no-sandbox"])
        ctx = browser.new_context(locale="zh-TW")
        ctx.route("**/*", lambda r: r.fulfill(status=200, content_type="text/html", body=content)
                  if r.request.url == "http://panel.invalid/" else r.abort())
        ctx.add_init_script("""(() => {
          const original="https://sample.invalid/v1/compress"; let requested=false,paired=false;
          window.orca = {host:{async call(_, {name,input}) {
            const state={status:'running',hasKey:true,instance:'active',endpoint:original,mode:'compressed',
             remote:'reachable',version:'0.2.8',supervised:true,streaming:0,waiting:0,total:0,direct:0,
             retry:0,events:[],pairPolicy:paired?'standard':'unverified'};
            if(name==='enableEncryption') {
              if(JSON.stringify(input)!=='{"instance":"active"}') throw Error("unexpected input");
              if(!requested) {requested=true; return {output:{ok:false,code:'pair_shared_unverified'}};}
              paired=true; state.pairPolicy='standard'; state.pairNeedsEnable=false;
            }
            return {output:{ok:true,service:true,state,platform:'linux-x64'}};
          }}};
        })()""")
        p = ctx.new_page(); p.goto("http://panel.invalid/", wait_until="networkidle")
        expect(p.locator("#badge")).to_have_text("運行中")
        assert p.locator("#setup input:visible").count() == 2
        expect(p.locator("#url")).to_have_value("https://sample.invalid/v1/compress")
        expect(p.locator("#key")).to_have_value("")
        btn = p.get_by_role("button", name="配對並啟用加密", exact=True)
        expect(btn).to_have_count(1)
        expect(btn).to_have_text("配對並啟用加密")
        btn.click()
        expect(p.locator("#note")).to_contain_text("未能驗證")
        expect(btn).to_be_enabled()
        if evidence:
            evidence.mkdir(parents=True, exist_ok=True)
            p.locator("main").screenshot(path=str(evidence / "orca-packaged-panel-retry-fixture.png"))
        btn.click()
        expect(p.locator("#note")).to_contain_text("已啟用")
        expect(btn).to_be_hidden()
        expect(p.locator("#url")).to_have_value("https://sample.invalid/v1/compress")
        expect(p.locator("#key")).to_have_value("")
        expect(p.locator("#pairPolicy")).to_have_text("已配對 · 標準加密")
        expect(p.locator("#pairHint")).to_be_hidden()
        p.set_viewport_size({"width": 370, "height": 900})
        if evidence:
            p.locator("main").screenshot(path=str(evidence / "paired.png"))
        p.locator("#url").fill("https://other.invalid")
        expect(btn).to_be_visible()
        btn.click()
        assert p.locator("#key").evaluate("e => e.validity.valueMissing")
        expect(p.locator("#pairPolicy")).to_be_hidden()
        p.locator("#url").fill("https://sample.invalid/v1/compress")
        expect(btn).to_be_hidden()
        p.locator("#key").fill("X" * 40)
        expect(btn).to_be_visible()
        expect(p.locator("#pairHint")).to_be_visible()
        if evidence:
            p.locator("main").screenshot(path=str(evidence / "editing.png"))
        p.locator("#key").fill("")
        expect(btn).to_be_hidden()
        expect(p.locator("#pairPolicy")).to_be_visible()
        browser.close()


if __name__ == "__main__":
    ap=argparse.ArgumentParser(description=__doc__)
    ap.add_argument("archive", type=Path); ap.add_argument("--evidence", type=Path)
    args=ap.parse_args(); run(args.archive,args.evidence)
    print("Actual packaged Orca panel with simulated desktop bridge: original fields kept, authenticating retry surfaced, failed attempt reported, no secret input or false success.")
