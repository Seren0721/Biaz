#!/usr/bin/env python3
"""Exercise the built server using an isolated temporary SQLite and synthetic bytes."""

from contextlib import closing
import json
import os
from pathlib import Path
import socket
import sqlite3
import subprocess
import tempfile
import time
import urllib.error
import urllib.request
from fake_device import write_fake_adb


ROOT = Path(__file__).resolve().parents[1]
ADDR = "127.0.0.1:39192"
BASE = f"http://{ADDR}"


def request(path, body=None, *, headers=None, method=None, raw=None, expected=200):
    request_headers = dict(headers or {})
    data = raw
    if body is not None:
        if path=="/api/projects": body={"device_serial":"emulator-5554",**body}
        data = json.dumps(body).encode()
        request_headers.setdefault("Content-Type", "application/json")
    req = urllib.request.Request(
        BASE + path, data=data, headers=request_headers,
        method=method or ("POST" if data is not None else "GET"),
    )
    try:
        with urllib.request.urlopen(req, timeout=5) as response:
            status, content = response.status, response.read()
    except urllib.error.HTTPError as error:
        status, content = error.code, error.read()
    assert status == expected, f"{req.method} {path}: {status}, expected {expected}: {content[:300]!r}"
    try:
        return json.loads(content)
    except (ValueError, UnicodeError):
        return content.decode(errors="replace")


def wait_for(predicate, description, timeout=25):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        value = predicate()
        if value:
            return value
        time.sleep(0.12)
    raise AssertionError(f"Timed out: {description}")


def main():
    # Never terminate an unrelated listener or reuse its data.
    probe = socket.socket()
    try:
        probe.bind(("127.0.0.1", 39192))
    finally:
        probe.close()

    with tempfile.TemporaryDirectory(prefix="baiz-smoke-") as data_dir:
        adb=write_fake_adb(Path(data_dir))
        env = dict(os.environ, BAIZ_ADDR=ADDR, BAIZ_DATA_DIR=data_dir,
                   BAIZ_WEB_DIR=str(ROOT / "web" / "dist"), BAIZ_ADB_BIN=str(adb), BAIZ_EMULATOR_BIN="/not-used-in-tests/emulator")
        server = None
        log_path = Path(data_dir) / "server.log"
        with log_path.open("wb") as log:
            def launch():
                process = subprocess.Popen([str(Path(os.environ.get("BAIZ_TEST_BIN",str(ROOT / "bin" / ("baiz.exe" if os.name=='nt' else "baiz")))))], cwd=ROOT,
                                           env=env, stdout=log, stderr=log)
                def healthy():
                    if process.poll() is not None:
                        raise AssertionError(f"Server exited: {log_path.read_text()}")
                    try:
                        return request("/healthz")["status"] == "ok"
                    except (OSError, KeyError):
                        return False
                try:
                    wait_for(healthy, "server startup", timeout=10)
                except BaseException:
                    if process.poll() is None:
                        process.terminate()
                        try:
                            process.wait(timeout=5)
                        except subprocess.TimeoutExpired:
                            process.kill()
                            process.wait(timeout=5)
                    raise
                return process

            try:
                server = launch()
                state = request("/api/state")
                assert state["mode"] == "simulation" and state["projects"] == []
                request('/api/devices/emulator-5554/register', {})
                request("/api/state", headers={"Host": "evil.example"}, expected=403)
                request("/api/projects", {"name": "blocked", "scope": ["https://api.baiz.test"]},
                        headers={"Origin": "https://evil.example"}, expected=403)
                project = request("/api/projects", {
                    "name": "本地合成验收", "description": "不访问外部目标",
                    "scope": ["https://api.baiz.test"],
                }, expected=201)
                draft = {"project_id": project["id"], "name": "后端权限验证",
                         "module": "backend", "entry": "https://api.baiz.test/orders",
                         "goal": "仅使用合成账号验证对象权限"}
                request("/api/tasks", {**draft, "entry": "https://api.baiz.test.evil.test/orders"}, expected=400)
                request("/api/tasks", {**draft, "entry": "https://api.baiz.test@evil.test/orders"}, expected=400)
                task = request("/api/tasks", draft, expected=201)
                path = f"/api/tasks/{task['id']}"
                assert task["status"] == "draft"
                request(path + "/report", expected=409)

                secret = "baiz-smoke-not-a-real-secret-7a60b4"
                intelligence = request("/api/intelligence", {
                    "project_id": project["id"], "task_id": task["id"], "type": "credential",
                    "value": secret, "source": "合成凭证测试",
                }, expected=201)
                assert not intelligence["masked"] and intelligence["encrypted"] and intelligence["value"] == secret

                request(path + "/start", {})
                request(path + "/cancel", {})
                cancelled = request(path)
                assert cancelled["status"] == "cancelled"
                time.sleep(0.15)
                assert request(path)["status"] == "cancelled"
                request(path + "/resume", {})
                final = wait_for(lambda: (value if (value := request(path))["status"] == "completed" else None),
                                 "backend simulation completion")
                assert final["graph_version"] >= 2
                assert any(node["kind"] == "dynamic" and node["status"] == "completed" for node in final["nodes"])
                assert final["evidence"] and final["findings"]
                assert all(finding["verdict"] == "verified_simulation" for finding in final["findings"])
                report = request(path + "/report")
                assert "模拟" in report
                answer = request(path + "/follow-ups", {"message": "有哪些验证限制？"})
                assert answer["messages"] and "模拟" in answer["messages"][-1]["content"]
                assert not request("/api/state")["knowledge"], "task automatically stored knowledge"
                knowledge = request(path + "/knowledge", {})
                assert "status" not in knowledge
                assert request(path + "/knowledge", {})["id"] == knowledge["id"]
                published = request(f"/api/knowledge/{knowledge['id']}/publish", {})
                assert published["id"] == knowledge["id"] and "status" not in published

                boundary = "BaizSyntheticBoundary"
                synthetic = b"not-an-executable-package\x00synthetic-sample"
                multipart = (f'--{boundary}\r\nContent-Disposition: form-data; name="project_id"\r\n\r\n{project["id"]}\r\n' + f"--{boundary}\r\nContent-Disposition: form-data; name=\"file\"; filename=\"synthetic.apk\"\r\n"
                             "Content-Type: application/octet-stream\r\n\r\n").encode() + synthetic + f"\r\n--{boundary}--\r\n".encode()
                sample = request("/api/samples", raw=multipart,
                                 headers={"Content-Type": f"multipart/form-data; boundary={boundary}"}, expected=201)
                assert sample["size"] == len(synthetic) and len(sample["sha256"]) == 64
                reverse = request("/api/tasks", {**draft, "name": "客户端合成复核", "module": "reverse",
                                                "entry": f"sample:{sample['id']}"}, expected=201)
                reverse_path = f"/api/tasks/{reverse['id']}"
                request(reverse_path + "/start", {})
                before_crash = wait_for(
                    lambda: (value if (value := request(reverse_path)) and any(n["status"] == "completed" for n in value["nodes"]) else None),
                    "first persisted node")
                retained_evidence = {e["id"] for e in before_crash["evidence"]}
                # Crash only our own temporary server, then verify durable recovery.
                server.kill()
                server.wait(timeout=5)
                server = launch()
                recovered = wait_for(lambda: (value if (value := request(reverse_path))["status"] == "completed" else None),
                                     "crash recovery")
                assert any(n["kind"] == "dynamic" and n["status"] == "completed" for n in recovered["nodes"])
                assert len({e["id"] for e in recovered["evidence"]}) == len(recovered["evidence"])
                assert retained_evidence <= {e["id"] for e in recovered["evidence"]}
                assert len([n for n in recovered["nodes"] if n["kind"] == "dynamic"]) == 1
                saved = request("/api/state")
                assert len(saved["projects"]) == 1 and len(saved["tasks"]) == 2
                assert secret in json.dumps(saved)

                # Empty scope deliberately removes this project's target filter.
                other_project = request('/api/projects', {'name': '另一个项目', 'scope': []}, expected=201)
                other_body = {**draft, 'project_id': other_project['id'], 'entry': 'https://arbitrary.example.test/api'}
                request('/api/tasks', {**other_body, 'module': 'reverse', 'entry': f"sample:{sample['id']}"}, expected=201)
                joint_body = {**draft, 'name': '双端模块手动排队', 'module': 'both', 'client_entry': f"sample:{sample['id']}"}
                request('/api/tasks', {**joint_body, 'client_entry': 'https://outside.baiz.test/'}, expected=400)
                blocker = request('/api/tasks', {**draft, 'name': '在先模块'}, expected=201)
                joint = request('/api/tasks', joint_body, expected=201)
                other = request('/api/tasks', {**other_body, 'name': '跨项目模块'}, expected=201)
                def task_path(item): return f"/api/tasks/{item['id']}"
                for item in [blocker, joint, other]: request('/api/queue/tasks/enqueue', {'task_id':item['id']})
                queue = request('/api/queue/tasks')
                assert len(queue['running']) == 1 and len(queue['waiting']) == 2
                order = [other['id'], joint['id']]
                moved = request('/api/queue/tasks/order', {'task_ids': order, 'revision': queue['revision']}, method='PUT')
                assert [item['id'] for item in moved['waiting']] == order
                request('/api/queue/tasks/order', {'task_ids': order, 'revision': queue['revision']}, method='PUT', expected=409)
                order = [joint['id'], other['id']]
                moved = request('/api/queue/tasks/order', {'task_ids':order, 'revision':moved['revision']}, method='PUT')
                request('/api/state?project_id=' + project['id'] + '&task_id=' + other['id'], expected=403)
                project_view = request('/api/state?project_id=' + other_project['id'])
                assert all(t['project_id'] == other_project['id'] for t in project_view['tasks'])
                assert all(i['project_id'] == other_project['id'] for i in project_view['intelligence'])
                request('/api/projects/' + project['id'], {}, method='DELETE', expected=409)
                server.kill(); server.wait(timeout=5); server = launch()
                assert [item['id'] for item in request('/api/queue/tasks')['waiting']] == order
                assert any(event['kind'] == 'recovery' and '服务重启' in event['message']
                           for event in request(task_path(joint))['events'])
                saw_partial_joint = False
                def finished():
                    nonlocal saw_partial_joint
                    frame = request('/api/queue')
                    assert len(frame['running']) <= 1
                    if frame['running'] and frame['running'][0]['task_id'] == other['id']:
                        partial = request(task_path(joint))
                        assert partial['status'] == 'completed' and partial['report']
                        saw_partial_joint = True
                    result = request(task_path(joint))
                    return result if result['status'] == 'completed' and saw_partial_joint else None
                joint_final = wait_for(finished, 'cross-project module order and shared report', timeout=30)
                assert saw_partial_joint
                dynamics = [n for n in joint_final['nodes'] if n['kind'] == 'dynamic']
                assert len(dynamics) == 2 and {n['module'] for n in dynamics} == {'backend', 'reverse'}
                assert len(joint_final['findings']) == 2 and len(joint_final['evidence']) == 9
                assert joint_final['methodology']['source'].startswith('双方向渗透方法论.md')
                report = request(task_path(joint) + '/report')
                for text in ['E1', 'E4', 'App UID', '读取不等于泄露', '生产可迁移性', '当前仅模拟执行']: assert text in report
                joint_knowledge = request(task_path(joint) + '/knowledge', {})
                assert all(ref in joint_knowledge['content'] for n in dynamics for ref in n['evidence_ids'])
                wait_for(lambda: request(task_path(other))['status']=='completed','next project task completion')
                request('/api/projects/' + other_project['id'], {'name': '已编辑项目', 'description': '', 'scope': [], 'device_serial': other_project['device_serial']}, method='PUT')
                request('/api/tasks', {**other_body, 'name': '编辑后继续创建任务'}, expected=201)
                request('/api/projects/' + other_project['id'], {}, method='DELETE')

                request("/api/demo", {}, expected=404)

                server.terminate()
                server.wait(timeout=8)
                server = None
                # Encryption applies to the structured intelligence record.
                # Local audit records and task exports intentionally keep raw values.
                with closing(sqlite3.connect(Path(data_dir) / "baiz.sqlite")) as db:
                    body, sealed = db.execute("SELECT body,ciphertext FROM intelligence WHERE id=?", (intelligence["id"],)).fetchone()
                    assert sealed and secret.encode() not in body and secret.encode() not in sealed, "Credential master record must remain encrypted"
                for disk_file in Path(data_dir).rglob("*"):
                    if disk_file.is_file():
                        if secret.encode() in disk_file.read_bytes():
                            relative = disk_file.relative_to(data_dir)
                            audit_database = relative.as_posix() in {"baiz.sqlite", "baiz.sqlite-wal"}
                            task_export = len(relative.parts) >= 5 and relative.parts[0] == "workspaces" and relative.parts[3] == "artifacts"
                            assert audit_database or task_export, f"Unexpected original-value storage: {disk_file.name}"
                            # Windows reports emulated Unix mode bits; access is governed by ACLs.
                            if os.name != "nt":
                                assert disk_file.stat().st_mode & 0o777 == 0o600, "Task export permissions too broad"
                print("PASS: empty state, scope/Host/Origin, encrypted credential master record and original local audit/export values, task cancel/resume, replan, dual-module verification, global catalogs, whole-task cross-project queue and task ownership, report, knowledge, sample, crash recovery")
            finally:
                if server is not None and server.poll() is None:
                    server.terminate()
                    try:
                        server.wait(timeout=8)
                    except subprocess.TimeoutExpired:
                        server.kill()
                        server.wait(timeout=5)


if __name__ == "__main__":
    main()
