"""Use RS's actual admin sign-in, file chooser, verification, and install modal."""

import os
from pathlib import Path
from urllib.parse import parse_qs, urlsplit

from playwright.sync_api import sync_playwright


def install_in_browser(url, archive: Path, username, password, digest, relay_key):
    assert url == "http://127.0.0.1:18180"
    assert [s.split(":", 1)[0].strip() for s in open("/proc/net/dev") if ":" in s] == ["lo"]

    def endpoint(path):
        return lambda res: res.request.method == "POST" and urlsplit(res.url).path == path

    def successful(response):
        assert 200 <= response.status < 300, (urlsplit(response.url).path, response.status)

    with sync_playwright() as p:
        browser = p.chromium.launch(
            headless=True, chromium_sandbox=True, executable_path=os.environ.get("LAB_CHROMIUM")
        )
        try:
            context = browser.new_context(locale="en-US")
            context.set_default_timeout(15000)
            context.add_init_script("localStorage.setItem('codex-proxy-rs-locale','en')")
            context.route(
                "**/*",
                lambda route: route.continue_() if
                urlsplit(route.request.url).netloc == "127.0.0.1:18180" else route.abort(),
            )
            page = context.new_page()
            page.goto(url + "/plugins")
            page.locator('input[name="username"]').fill(username)
            page.locator('input[name="password"]').fill(password)
            with page.expect_response(endpoint("/api/auth/login")) as login:
                page.locator('button[type="submit"]').click()
            successful(login.value)
            page.goto(url + "/plugins")
            page.get_by_role("button", name="Install plugin", exact=True).click()
            dialog = page.get_by_role("dialog")
            dialog.locator('input[type="file"]').set_input_files(str(archive))
            with page.expect_response(endpoint("/api/admin/plugins/artifacts/upload/verify")) as preview:
                dialog.get_by_role("button", name="Next", exact=True).click()
            successful(preview.value)
            dialog.get_by_text("Codex Relay Edge", exact=True).wait_for(state="visible")
            with page.expect_response(endpoint("/api/admin/plugins/artifacts/upload")) as accepted:
                dialog.get_by_role("button", name="Installation", exact=True).click()
            assert parse_qs(urlsplit(accepted.value.url).query)["sha256"] == [digest]
            successful(accepted.value)
            settings = page.get_by_role("dialog", name="Plugin settings", exact=True)
            settings.locator('[data-secret-field="relay-key"] input').fill(relay_key)
            with page.expect_response(endpoint("/api/admin/plugins/instances/update")) as update:
                settings.get_by_role("button", name="Save and enable", exact=True).click()
            assert 200 <= update.value.status < 300, update.value.status
            submitted = update.value.request.post_data_json
            assert isinstance(submitted["id"], str) and submitted["id"]
            assert submitted["instance"]["enabled"] is True
            assert submitted["instance"]["artifactSha256"] == digest
            assert not submitted["instance"].get("compatibilityConfirmation")
            return submitted["id"], {"preview": preview.value.status, "install": accepted.value.status,
                                      "enable": update.value.status, "engine": "chromium",
                                      "version": browser.version}
        finally:
            browser.close()
