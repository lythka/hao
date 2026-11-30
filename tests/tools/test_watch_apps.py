"""Exercise automatic preparation after installation, update, and removal."""
import os
from pathlib import Path
import plistlib
import runpy
import subprocess
import sys
import tempfile
import hashlib
import json
from unittest.mock import patch
import unittest

REPO = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(REPO / "tools"))
reconcile = runpy.run_path(str(REPO / "tools/hao-watch-apps"))["reconcile"]
selection_status = reconcile.__globals__["selection_status"]


class AppUpdates(unittest.TestCase):
    def test_install_update_and_quarantine(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary).resolve()
            install = root / "Applications"
            output = root / "Prepared"
            app = install / "Fixture.app"
            main = app / "Contents/MacOS/Fixture"
            main.parent.mkdir(parents=True)
            (app / "Contents/Info.plist").write_bytes(plistlib.dumps({
                "CFBundleIdentifier": "org.hao.fixture", "CFBundleExecutable": "Fixture",
                "CFBundlePackageType": "APPL", "CFBundleVersion": "1",
            }))
            resources = app / "Contents/Resources"
            resources.mkdir()
            (resources / "value").write_text("content")
            alias = resources / "internal"
            alias.symlink_to("value")
            os.chmod(alias, 0o777, follow_symlinks=False)
            stub = Path(os.environ.get("B", REPO / "build")).resolve() / "hao-stub"
            engine = runpy.run_path(str(REPO / "tools/hao-embed"))
            local_cache = next(Path(path) for path in engine["HOST_X86_CACHES"]
                               if (Path(path) / engine["X86_CACHE_FILE"]).is_file())
            cache = Path(os.path.relpath(local_cache))
            link = output / app.name

            def publish(marker):
                subprocess.run(["clang", "-arch", "arm64", "-x", "c", "-", "-o", main],
                               input=f"int main(void) {{return {marker};}}", text=True, check=True)
                subprocess.run(["codesign", "--force", "--sign", "-", app], check=True, capture_output=True)
                original = main.read_bytes()
                reconcile(install, output, stub, cache)
                self.assertEqual(original, main.read_bytes())
                self.assertTrue(link.exists())

            alias = root / "alias"
            alias.symlink_to(install)
            with self.assertRaises(ValueError):
                reconcile(install, alias / "Nested", stub, cache)
            self.assertFalse((install / "Nested").exists())
            malformed = install / "Bad.app/Contents"
            malformed.mkdir(parents=True)
            (malformed / "Info.plist").write_bytes(b'<?xml version="1.0"?><plist><dict>')
            publish(1)
            self.assertEqual(os.readlink(link / "Contents/Resources/internal"), "value")
            first = link.resolve()
            record = first.parent / "selection.json"
            metadata = record.read_bytes()
            record.unlink()
            self.assertEqual(selection_status(install, output, app.name)["published"], "unknown")
            record.write_bytes(metadata)
            other = root / "OtherApplications"
            other.mkdir()
            subprocess.run(["/bin/cp", "-cRp", app, other / app.name], check=True)
            reconcile(other, output, stub, cache)
            self.assertNotEqual(first, link.resolve())
            self.assertEqual(selection_status(other, output, app.name)["application"], str(other / app.name))
            reconcile(install, output, stub, cache)
            self.assertEqual(first, link.resolve())
            store = output / ".generations"
            subprocess.run(["chmod", "+a", "everyone allow add_file", store], check=True)
            try:
                reconcile(install, output, stub, cache)
                self.assertFalse(link.is_symlink())
            finally:
                subprocess.run(["chmod", "-N", store], check=True)
            reconcile(install, output, stub, cache)
            self.assertEqual(first, link.resolve())
            old_main = first / "Contents/MacOS/Fixture"
            old_main.write_bytes(b"corrupt")
            reconcile(install, output, stub, cache)
            self.assertFalse(link.is_symlink())
            publish(2)
            self.assertNotEqual(first, link.resolve())
            subprocess.run(["xattr", "-w", "com.apple.quarantine", "0081;00000000;fixture;", app], check=True)
            reconcile(install, output, stub, cache)
            self.assertFalse(link.is_symlink())
            self.assertTrue(app.exists())

    def test_universal_choice_and_identity_change(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary).resolve()
            installation = root / "Applications"
            app = installation / "Tool.app"
            info = app / "Contents/Info.plist"
            main = app / "Contents/MacOS/Tool"
            main.parent.mkdir(parents=True)
            info.write_bytes(plistlib.dumps({"CFBundleIdentifier": "org.hao.choice",
                "CFBundleExecutable": "Tool", "CFBundlePackageType": "APPL", "CFBundleVersion": "1"}))
            output = root / "Prepared"
            stub = Path(os.environ.get("B", REPO / "build")).resolve() / "hao-stub"
            state = reconcile.__globals__
            comp = state["components"]
            engine = comp["ENGINE"]
            link = output / app.name

            def install(marker):
                source = root / "tool.c"
                source.write_text(f"int main(void) {{return {marker};}}")
                subprocess.run(["clang", "-arch", "x86_64", "-arch", "arm64", source, "-o", main], check=True)
                subprocess.run(["codesign", "-fs", "-", app], check=True, capture_output=True)

            install(1)
            nested = app / "Contents/Helpers/Inner.app"
            nested_main = nested / "Contents/MacOS/Inner"
            nested_main.parent.mkdir(parents=True)
            nested_main.write_bytes(main.read_bytes())
            nested_main.chmod(0o755)
            (nested / "Contents/Info.plist").write_bytes(plistlib.dumps({"CFBundleIdentifier": "org.hao.choice.inner",
                "CFBundleExecutable": "Inner", "CFBundlePackageType": "APPL", "CFBundleVersion": "1"}))
            subprocess.run(["codesign", "-fs", "-", nested], check=True, capture_output=True)
            subprocess.run(["codesign", "-fs", "-", app], check=True, capture_output=True)
            baseline = main.read_bytes()
            reconcile(installation, output, stub, None)
            self.assertFalse(link.exists())
            earlier = installation / "Another.app"
            earlier_main = earlier / "Contents/MacOS/Tool"
            earlier_main.parent.mkdir(parents=True)
            (earlier / "Contents/Info.plist").write_bytes(info.read_bytes())
            subprocess.run(["lipo", main, "-thin", "arm64", "-output", earlier_main], check=True)
            subprocess.run(["codesign", "-fs", "-", earlier], check=True, capture_output=True)
            reconcile(installation, output, stub, None, (app.name, "arm"))
            self.assertTrue((output / earlier.name).exists())
            selected = link.resolve()
            selected_main = selected / main.relative_to(app)
            members = comp["slices"](selected_main.read_bytes())
            host = next(payload for cpu, _, payload in members if cpu == comp["CPU_X86_64"])
            key = ("__TEXT", "__hao_arm_app")
            offset, size = engine["section_ranges"](host, {key})[key]
            self.assertEqual(host[offset:offset+size], hashlib.sha256(os.fsencode(selected_main)).digest())
            self.assertEqual(engine["arm_slice"](baseline), engine["arm_slice"](selected_main.read_bytes()))
            inner = selected / nested_main.relative_to(app)
            nested_host = next(payload for cpu, _, payload in comp["slices"](inner.read_bytes())
                               if cpu == comp["CPU_X86_64"])
            offset, size = engine["section_ranges"](nested_host, {key})[key]
            self.assertEqual(nested_host[offset:offset+size], hashlib.sha256(os.fsencode(inner)).digest())
            reconcile(installation, output, stub, None)
            self.assertEqual(link.resolve(), selected)
            relocated = root / "Moved"
            output.rename(relocated)
            reconcile(installation, relocated, stub, None)
            relocated_main = (relocated / app.name).resolve() / main.relative_to(app)
            moved_host = next(payload for cpu, _, payload in comp["slices"](relocated_main.read_bytes())
                              if cpu == comp["CPU_X86_64"])
            start, length = engine["section_ranges"](moved_host, {key})[key]
            self.assertEqual(moved_host[start:start+length], hashlib.sha256(os.fsencode(relocated_main)).digest())
            relocated.rename(output)
            original_check = comp["verify_original"]
            def deny_native(path, signature, arch):
                if arch.startswith("x86_64"):
                    raise ValueError("native trust denied")
                original_check(path, signature, arch)
            other = root / "OtherApplications"
            other.mkdir()
            with self.assertRaisesRegex(ValueError, "another installation"):
                reconcile(other, output, stub, None)
            with patch.dict(comp, {"verify_original": deny_native}):
                reconcile(installation, output, stub, None)
                self.assertFalse(link.exists())
            reconcile(installation, output, stub, None)
            self.assertTrue(link.exists())
            checked_helpers = []
            def deny_helper(path, signature, arch):
                if path.name == "Inner":
                    checked_helpers.append(path)
                    raise ValueError("helper trust denied")
                original_check(path, signature, arch)
            with patch.dict(comp, {"verify_original": deny_helper}):
                reconcile(installation, output, stub, None)
                self.assertFalse(link.exists())
            self.assertTrue(checked_helpers)
            reconcile(installation, output, stub, None, (app.name, "native"))
            self.assertEqual((link / main.relative_to(app)).read_bytes(), baseline)
            self.assertEqual(selection_status(installation, output, app.name)["published"], "native")
            replace = os.replace
            def interrupt_after_save(source, destination):
                replace(source, destination)
                if Path(destination).name == ".preferences.json":
                    raise KeyboardInterrupt()
            with patch.object(os, "replace", interrupt_after_save):
                with self.assertRaises(KeyboardInterrupt):
                    reconcile(installation, output, stub, None, (app.name, "arm"))
            status = selection_status(installation, output, app.name)
            self.assertEqual((status["saved"], status["published"]), ("arm", "native"))
            reconcile(installation, output, stub, None)
            self.assertEqual(selection_status(installation, output, app.name)["published"], "arm")
            reconcile(installation, output, stub, None, (app.name, "native"))
            def fail_publication(source, destination):
                if Path(destination).name == app.name:
                    raise OSError("publication interrupted")
                return replace(source, destination)
            with patch.object(os, "replace", fail_publication):
                with self.assertRaisesRegex(OSError, "publication interrupted"):
                    reconcile(installation, output, stub, None, (app.name, "arm"))
            status = selection_status(installation, output, app.name)
            self.assertEqual(status["saved"], "arm")
            self.assertIsNone(status["published"])
            reconcile(installation, output, stub, None)
            self.assertEqual(selection_status(installation, output, app.name)["published"], "arm")
            reconcile(installation, output, stub, None, (app.name, "automatic"))
            self.assertFalse(link.exists())
            self.assertNotIn(str(app), json.loads((output / ".preferences.json").read_text()))
            self.assertEqual(selection_status(installation, output, app.name)["saved"], "automatic")
            self.assertEqual(main.read_bytes(), baseline)
            reconcile(installation, output, stub, None, (app.name, "arm"))
            install(2)
            reconcile(installation, output, stub, None)
            self.assertFalse(link.exists())
            reconcile(installation, output, stub, None, (app.name, "arm"))
            self.assertTrue(link.exists())

    def test_single_architecture_selection_and_uninstall_reset(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary).resolve()
            installation = root / "Applications"
            output = root / "Prepared"
            stub = Path(os.environ.get("B", REPO / "build")).resolve() / "hao-stub"
            for arch, mode, unavailable in [("arm64", "arm", "native"), ("x86_64", "native", "arm")]:
                app = installation / (arch + ".app")
                main = app / "Contents/MacOS/main"
                main.parent.mkdir(parents=True)
                (app / "Contents/Info.plist").write_bytes(plistlib.dumps({
                    "CFBundleIdentifier": "org.hao.single." + arch, "CFBundleExecutable": "main",
                    "CFBundlePackageType": "APPL", "CFBundleVersion": "1"}))
                subprocess.run(["clang", "-arch", arch, "-x", "c", "-", "-o", main],
                               input="int main(void) {return 0;}", text=True, check=True)
                subprocess.run(["codesign", "-fs", "-", app], check=True, capture_output=True)
                original = main.read_bytes()
                reconcile(installation, output, stub, None, (app.name, mode))
                self.assertTrue((output / app.name).exists())
                with self.assertRaises(ValueError):
                    reconcile(installation, output, stub, None, (app.name, unavailable))
                self.assertEqual(json.loads((output / ".preferences.json").read_text())[str(app)]["mode"], mode)
                self.assertEqual(main.read_bytes(), original)
                app.rename(root / app.name)
                reconcile(installation, output, stub, None, (app.name, "automatic"))
                self.assertFalse((output / app.name).exists())
                self.assertNotIn(str(app), json.loads((output / ".preferences.json").read_text()))


if __name__ == "__main__":
    unittest.main()
