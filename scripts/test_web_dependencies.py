"""Exercise the source launcher with a local npm dependency and a dummy executable."""

import json
import os
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path


ROOT = Path(__file__).resolve().parents[1]
WINDOWS = os.name == "nt"


class WebDependenciesTest(unittest.TestCase):
    def test_dependency_sync_and_retry(self):
        with tempfile.TemporaryDirectory(prefix="launcher test ") as tmp:
            root = Path(tmp)
            web = root / "web"
            for directory in ("scripts", "bin", "dep", "web/src", "web/public", "web/dist", "web/node_modules"):
                (root / directory).mkdir(parents=True, exist_ok=True)
            for name in ("start.command", "scripts/start.sh", "scripts/start.ps1", "scripts/web-dependency-key.cjs"):
                shutil.copy2(ROOT / name, root / name)

            # The launcher does its normal toolchain checks, then runs only this fixture.
            dummy = root / "dummy.go"
            dummy.write_text('''package main
import "os"
func main() {
    if err := os.WriteFile("launched", nil, 0600); err != nil { panic(err) }
}
''')
            env = {
                **os.environ,
                "npm_config_offline": "true",
                "npm_config_audit": "false",
                "npm_config_fund": "false",
                "npm_config_ignore_scripts": "false",
                "npm_config_cache": str(root / "npm-cache"),
                "GOPROXY": "off",
                "GOTOOLCHAIN": "local",
                "GOWORK": "off",
            }
            binary = root / "bin" / ("baiz.exe" if WINDOWS else "baiz")
            subprocess.run(["go", "build", "-o", binary, dummy], cwd=root, env={**env, "CGO_ENABLED": "0"}, check=True)
            (root / "dep/package.json").write_text(json.dumps({"name": "dep", "version": "1.0.0"}))
            (web / "package.json").write_text(json.dumps({
                "name": "fixture", "version": "1.0.0",
                "dependencies": {"dep": "file:../dep"},
                "scripts": {"preinstall": "node event.cjs install", "build": "node event.cjs build"},
            }))
            (web / "event.cjs").write_text("""
const fs = require('node:fs');
const event = process.argv[2];
fs.appendFileSync('events', event + '\\n');
if (event === 'build') fs.writeFileSync('dist/index.html', 'fixture');
if (fs.existsSync('fail-' + event)) process.exit(23);
""")
            npm = "npm.cmd" if WINDOWS else "npm"
            subprocess.run([npm, "install", "--package-lock-only", "--ignore-scripts"], cwd=web, env=env, check=True)
            dist = web / "dist/index.html"
            dist.write_text("previous build")
            command = (
                ["powershell", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", "scripts/start.ps1", "-NoOpen"]
                if WINDOWS else ["./start.command", "--no-open"]
            )

            def launch(expected_events, success=True):
                events = web / "events"
                events.write_text("")
                launched = root / "launched"
                launched.unlink(missing_ok=True)
                result = subprocess.run(
                    command, cwd=root, env=env, stdin=subprocess.DEVNULL,
                    stdout=subprocess.PIPE, stderr=subprocess.STDOUT, timeout=90,
                )
                output = result.stdout.decode(errors="replace")
                self.assertEqual(result.returncode == 0, success, output)
                self.assertEqual(events.read_text().splitlines(), expected_events, output)
                self.assertEqual(launched.exists(), success, output)

            launch(["install", "build"])
            launch([])
            lock = web / "package-lock.json"
            dependency = {"name": "dep", "version": "1.1.0"}
            (root / "dep/package.json").write_text(json.dumps(dependency))
            locked = json.loads(lock.read_text())
            locked["packages"]["../dep"]["version"] = dependency["version"]
            lock.write_text(json.dumps(locked))
            old_time = dist.stat().st_mtime - 60
            os.utime(lock, (old_time, old_time))

            fail = web / "fail-install"
            fail.touch()
            launch(["install"], success=False)
            fail.unlink()
            # A failed build may have already replaced index.html.
            fail = web / "fail-build"
            fail.touch()
            launch(["install", "build"], success=False)
            fail.unlink()
            launch(["install", "build"])
            launch([])

            presets = root / "internal/platform/provider-presets.json"
            presets.parent.mkdir(parents=True, exist_ok=True)
            presets.write_text("[]")
            now_time = dist.stat().st_mtime
            os.utime(dist, (now_time - 20, now_time - 20))
            os.utime(presets, (now_time - 10, now_time - 10))
            os.utime(binary, (now_time, now_time))
            launch(["build"])
            launch([])


if __name__ == "__main__":
    unittest.main()
