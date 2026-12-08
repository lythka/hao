"""One authorization, renewal without prompts, and bounded lifecycle."""
import sys
from pathlib import Path
import subprocess
import threading
import unittest
sys.path.insert(0, str(Path(__file__).resolve().parents[1]/'src'))
import os
from unittest import mock
from admin import Authorization
from console import Stopped


class AdminTests(unittest.TestCase):
    def test_one_prompt_and_no_refresh_after_exit(self):
        calls, refreshed = [], threading.Event()
        def run(argv, **kw):
            calls.append(argv)
            if '-n' in argv:
                self.assertEqual(kw['timeout'], 10)
                refreshed.set()
            return subprocess.CompletedProcess(argv, 0)
        with Authorization(run, interval=.01) as auth:
            auth.authorize('Password: ')
            auth.authorize('Must not ask again: ')
            self.assertTrue(refreshed.wait(1))
        self.assertFalse(auth.thread.is_alive())
        self.assertEqual(sum('-p' in c for c in calls), 1)

    def test_failure_never_reprompts_and_exception_stops_thread(self):
        failed = threading.Event()
        def run(argv, **kw):
            if '-n' in argv:
                failed.set()
                return subprocess.CompletedProcess(argv, 1)
            return subprocess.CompletedProcess(argv, 0)
        with self.assertRaises(Stopped):
            with Authorization(run, interval=.01) as auth:
                auth.authorize('Password: ')
                self.assertTrue(failed.wait(1))
                auth.thread.join(1)
                auth.authorize('Never again: ')
        self.assertFalse(auth.thread.is_alive())

    def test_unused_authorization_does_nothing(self):
        with Authorization(lambda *a, **k: self.fail('dry run asked')) as auth:
            pass
        self.assertIsNone(auth.thread)

    def test_behind_the_app_hao_never_prompts(self):
        # the app's screen hides a prompt, and reading the terminal from a background process group freezes the run
        for code in (0, 1):
            calls = []
            def run(argv, **kw):
                calls.append(argv)
                self.assertIs(kw.get('stdin'), subprocess.DEVNULL)
                return subprocess.CompletedProcess(argv, code)
            with mock.patch.dict(os.environ, HAO_APP='1'), Authorization(run, interval=60) as auth:
                if code:
                    with self.assertRaisesRegex(Stopped, 'did not keep the administrator authorization'):
                        auth.authorize('Password: ')
                else:
                    auth.authorize('Password: ')
            self.assertEqual([['sudo', '-n', '-v']], calls)
