"""仅用合成身份、回环二进制和临时数据库验证评测页面。运行方法见 docs/EVALUATIONS.md。"""

import base64
import http.cookiejar
import json
import os
from pathlib import Path
import runpy
import secrets
import sqlite3
import subprocess
import tempfile
import threading
import urllib.request
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

from playwright.sync_api import expect, sync_playwright

ROOT = Path(__file__).resolve().parents[2]
smoke = runpy.run_path(str(ROOT / "scripts/smoke-platform.py"))


class Provider(BaseHTTPRequestHandler):
    calls = []
    blocked = threading.Event()
    release = threading.Event()

    def log_message(self, *_):
        pass

    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        if self.headers.get("Authorization") != "Bearer " + self.server.secret:
            self.send_error(403)
            return
        prompt = body["messages"][0]["content"]
        self.calls.append(prompt)
        if len(self.calls) == 5:
            self.blocked.set()
            self.release.wait(timeout=10)
        answer = "4" if prompt == "2 + 2" else ("Paris" if len(self.calls) == 2 else "巴黎")
        response = {"choices": [{"message": {"role": "assistant", "content": answer}, "finish_reason": "stop"}],
                    "usage": {"prompt_tokens": 4, "completion_tokens": 3, "total_tokens": 7}}
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.end_headers()
        try:
            self.wfile.write(json.dumps(response).encode())
        except (BrokenPipeError, ConnectionResetError):
            pass  # 主动取消时连接可能已经关闭。


def browser_checks(url, env, api, publish):
    team = api("/api/teams", {"name": "Evaluation team"}, 201)["id"]
    project = api("/api/projects", {"team_id": team, "name": "Project"}, 201)["id"]
    app = api("/api/apps", {"project_id": project, "name": "App"}, 201)["id"]
    api("/api/services", {"id": "chat", "name": "Chat", "route_id": "direct", "targets": ["target"], "max_calls": 1}, 201)
    api("/api/grants", {"team_id": team, "service_id": "chat"}, 204)
    api("/api/grants", {"app_id": app, "service_id": "chat"}, 204)
    key = api("/api/keys", {"app_id": app, "name": "evaluation"}, 201)["key"]
    member_password = secrets.token_urlsafe(32)
    member = api("/api/users", {"username": "member", "role": "member", "password": member_password}, 201)["id"]
    api("/api/memberships", {"team_id": team, "user_id": member}, 204)
    first = publish(0.6)
    destination = os.environ.get("EVAL_SCREENSHOTS")
    if destination:
        Path(destination).mkdir(parents=True, exist_ok=True)

    with sync_playwright() as pw:
        browser = pw.chromium.launch(headless=True)
        page = browser.new_page(viewport={"width": 1360, "height": 960}, locale="zh-CN")
        page.set_default_timeout(6000)
        errors = []
        page.on("pageerror", lambda exc: errors.append(type(exc).__name__))

        def button(text):
            return page.get_by_role("button", name=text, exact=True)

        def login(user, password):
            page.goto(url + "/evaluations")
            page.get_by_label("用户名").fill(user)
            page.get_by_label("密码").fill(password)
            page.get_by_label("密码").press("Enter")
            expect(page.get_by_role("heading", name="批量评测")).to_be_visible()

        page.route("**/api/evaluations", lambda route: route.fulfill(
            status=503, json={"error": {"message": "暂时无法读取数据集"}}), times=1)
        login("admin", env["PLATFORM_ADMIN_PASSWORD"])
        expect(page.get_by_text("暂时无法读取数据集", exact=False)).to_be_visible()
        button("重新读取列表").click()
        expect(page.get_by_text("还没有可查看的数据集")).to_be_visible()
        button("新建数据集").click()
        button("保存数据集").click()
        expect(page.get_by_text("请输入名称")).to_be_visible()
        page.get_by_label("所属团队").press("ArrowDown")
        page.get_by_label("所属团队").press("Enter")
        page.get_by_label("数据集名称").fill("城市与算术")
        page.get_by_label("样本", exact=True).fill("2 + 2 => 4\n法国首都 => 巴黎")
        button("保存数据集").click()
        expect(page.get_by_text("法国首都", exact=True)).to_be_visible()
        page.get_by_label("应用 Key").fill("invalid")
        button("核对授权和版本").click()
        expect(page.get_by_text("需要本团队的评测管理权限", exact=False)).to_be_visible()

        def preview():
            calls = len(Provider.calls)
            page.get_by_label("应用 Key").fill(key)
            button("核对授权和版本").click()
            button("开始评测").click()
            expect(page.get_by_text("可能消耗应用额度", exact=False)).to_be_visible()
            assert len(Provider.calls) == calls

        def run():
            preview()
            button("确认并执行").click()

        run()
        expect(page.get_by_text("Paris", exact=True)).to_be_visible()
        assert Provider.calls == ["2 + 2", "法国首都"]
        preview()
        second = publish(0.7)
        assert first != second
        button("确认并执行").click()
        expect(page.get_by_text("样本、应用、授权或版本已变化", exact=False)).to_be_visible()
        assert len(Provider.calls) == 2
        run()
        expect(page.locator(".eval-summary")).to_contain_text(second)
        page.get_by_role("combobox", name="添加对照").press("ArrowDown")
        page.get_by_role("combobox", name="添加对照").press("Enter")
        expect(page.get_by_text("文本一致", exact=True)).to_be_visible()
        expect(page.get_by_text("文本不同", exact=True)).to_be_visible()
        expect(page.locator(".eval-summary").nth(1)).to_contain_text(first)
        for _ in range(24):
            if page.get_by_text("已归集 2 次尝试", exact=True).count() == 2:
                break
            button("刷新结果").click()
            page.wait_for_timeout(150)
        expect(page.get_by_text("已归集 2 次尝试", exact=True)).to_have_count(2)
        assert page.get_by_text("已知 14 Token", exact=False).count() == 2
        assert len(Provider.calls) == 4
        page.locator(".eval-answer summary").first.click()
        expect(page.locator(".eval-attempt").first).to_contain_text("已知 7 Token")
        assert key not in page.locator("body").inner_text()
        assert not page.evaluate("Object.keys(localStorage).length + Object.keys(sessionStorage).length")
        for label, width in [("desktop", 1360), ("mobile", 375)]:
            page.set_viewport_size({"width": width, "height": 900})
            page.wait_for_timeout(400)
            assert page.evaluate("document.documentElement.scrollWidth <= innerWidth"), label
            if destination:
                page.screenshot(path=str(Path(destination) / (label + ".png")), full_page=True)

        run()
        assert Provider.blocked.wait(5)
        button("取消本次运行").click()
        expect(page.locator(".eval-summary").first).to_contain_text("已取消")
        Provider.release.set()
        assert len(Provider.calls) == 5
        page.set_viewport_size({"width": 1360, "height": 960})
        page.context.clear_cookies()
        login("member", member_password)
        expect(page.get_by_text("无此应用的用量查看权限").first).to_be_visible()
        assert button("新建数据集").count() == button("开始评测").count() == page.get_by_label("应用 Key").count() == 0
        dataset_id = api("/api/evaluations")["data"][0]["id"]
        dataset = api("/api/evaluations/" + dataset_id)
        registration = api("/api/evaluations/" + dataset_id + "/runs",
                           {"service_id": "chat", "algorithm": "external", "target_revision": second}, 201)
        api("/api/eval_runs/" + registration["id"],
            {"sample_id": dataset["samples"][0]["id"], "output": "external answer", "verdict": "pass"}, 201)
        # 在脚本独占的临时库模拟 v8 遗留运行。它与当前数据集同名，只有已删除样本的结果。
        with sqlite3.connect(env["PLATFORM_DB"]) as db:
            db.execute("""INSERT INTO eval_runs(id,dataset_id,team_id,service_id,base_revision,target_revision,
                       algorithm,status,created_by,created_at)
                       SELECT 'legacy',dataset_id,team_id,service_id,base_revision,target_revision,algorithm,
                       status,created_by,created_at FROM eval_runs WHERE id=?""", (registration["id"],))
            db.execute("""INSERT INTO eval_results(id,run_id,sample_id,output,verdict)
                       VALUES('legacy-result','legacy','deleted-sample','prior answer','pass')""")
        db.close()
        page.reload()
        expect(page.get_by_text("external answer", exact=True)).to_be_visible()
        expect(page.get_by_text("登记判定 · 通过", exact=True)).to_be_visible()
        expect(page.get_by_text("prior answer", exact=True)).to_have_count(0)
        button("查看历史").click()
        drawer = page.get_by_role("dialog", name="历史运行详情")
        expect(drawer).to_contain_text("prior answer")
        expect(drawer).to_contain_text("deleted-sample")
        expect(drawer).not_to_contain_text("法国首都")
        assert not errors and len(Provider.calls) == 5
        browser.close()


def main():
    processes = []
    mock = ThreadingHTTPServer(("127.0.0.1", 0), Provider)
    threading.Thread(target=mock.serve_forever, daemon=True).start()
    with tempfile.TemporaryDirectory(prefix="xrouter-evaluation-") as root:
        try:
            core_port, admin_port, platform_port = [smoke["free_port"]() for _ in range(3)]
            core = f"http://127.0.0.1:{core_port}"
            platform = f"http://127.0.0.1:{platform_port}"
            env = {"HOME": root, "PATH": os.environ["PATH"]}
            for name in ("SMOKE_DATA", "SMOKE_ADMIN", "SMOKE_WRITER", "SMOKE_SIGNING", "SMOKE_UPSTREAM", "PLATFORM_ADMIN_PASSWORD"):
                env[name] = secrets.token_urlsafe(32)
            mock.secret = env["SMOKE_UPSTREAM"]
            env["SMOKE_MASTER"] = base64.b64encode(secrets.token_bytes(32)).decode()
            config = {
                "schema_version": "xrouter/v1", "mode": "managed",
                "server": {"listen": f"127.0.0.1:{core_port}", "state_dir": root + "/core", "secret_key_env": "SMOKE_MASTER"},
                "admin": {"enabled": True, "listen": f"127.0.0.1:{admin_port}", "api_keys_env": "SMOKE_ADMIN", "platform_keys_env": "SMOKE_WRITER"},
                "auth": {"api_keys_env": "SMOKE_DATA"}, "managed": {"signing_key_env": "SMOKE_SIGNING"},
                "providers": {"mock": {"kind": "openai", "adapter": "openai_http_v1", "protocols": ["chat"]}},
                "accounts": {"mock": {"provider": "mock", "base_url": f"http://127.0.0.1:{mock.server_port}/v1", "credential_ref": {"env": "SMOKE_UPSTREAM"}}},
                "models": {"mock": {"capabilities": {"chat": True}, "quality": 0.5}},
                "targets": {"target": {"model": "mock", "account": "mock", "upstream_model": "mock", "protocol": "chat"}},
                "routes": {"direct": {"type": "direct", "target": "target"}},
            }
            path = Path(root, "config.json")
            path.write_text(json.dumps(config))
            env.update(PLATFORM_LISTEN=f"127.0.0.1:{platform_port}", PLATFORM_DB=root + "/tmp.db", PLATFORM_PUBLIC_URL=platform,
                       XROUTER_URL=core, XROUTER_ADMIN_URL=f"http://127.0.0.1:{admin_port}", XROUTER_PLATFORM_ADMIN_KEY=env["SMOKE_WRITER"],
                       XROUTER_PLATFORM_API_KEY=env["SMOKE_DATA"], XROUTER_PLATFORM_SIGNING_KEY=env["SMOKE_SIGNING"])
            for url, cmd in [(core, [ROOT / "dist/xrouter", "-config", path]), (platform, [ROOT / "dist/xrouter-platform"])]:
                p = subprocess.Popen(cmd, env=env, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
                processes.append(p)
                smoke["ready"](url, p)
            opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))

            def api(path, data=None, expected=200):
                status, value = smoke["call"](opener, platform, path, "GET" if data is None else "POST", data)
                assert status == expected, (path, status)
                return value

            def publish(quality):
                manifest = api("/api/runtime/export")
                manifest["models"]["mock"]["quality"] = quality
                before = api("/api/runtime")["revision_id"]
                release = api("/api/publish", {"manifest": manifest, "expected_revision": before})
                assert release["status"] == "active"
                return release["revision"]

            api("/api/login", {"username": "admin", "password": env["PLATFORM_ADMIN_PASSWORD"]})
            browser_checks(platform, env, api, publish)
            print("Evaluation UI passed: two active revisions, four completed samples, one cancellation, scoped usage and 375px")
        finally:
            Provider.release.set()
            for p in reversed(processes):
                if p.poll() is None:
                    p.terminate()
                    try:
                        p.wait(timeout=5)
                    except subprocess.TimeoutExpired:
                        p.kill()
                        p.wait()
            mock.shutdown()
            mock.server_close()


if __name__ == "__main__":
    main()
