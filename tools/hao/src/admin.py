"""Keep this command's administrator authorization current until it exits."""
import os
import subprocess
import threading
from console import Stopped


class Authorization:
    def __init__(self, run=None, interval=30):
        self.run = run or subprocess.run
        self.interval = interval
        self.stop = threading.Event()
        self.thread = None
        self.failed = False

    def authorize(self, prompt):
        if self.thread is not None:
            self.check()
            return
        if os.environ.get('HAO_APP'):
            # The hao app runs this command behind its own screen and has asked for the password itself. A prompt here
            # would be invisible, and reading the terminal would freeze the run (a background process group).
            if self.run(['sudo', '-n', '-v'], stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL,
                        stderr=subprocess.DEVNULL).returncode:
                raise Stopped('This Mac did not keep the administrator authorization the app asked for.',
                              options=['Start it again in the app and enter the password when it asks.',
                                       'Or use the plain command: HAO_CLI=1 in front of hao.'])
        elif self.run(['sudo', '-v', '-p', prompt]).returncode:
            raise Stopped('Administrator authorization was not given.',
                          options=['Run the same command again when you are ready.'])
        self.thread = threading.Thread(target=self.refresh, daemon=True)
        self.thread.start()

    def refresh(self):
        while not self.stop.wait(self.interval):
            try:
                result = self.run(['sudo', '-n', '-v'], stdin=subprocess.DEVNULL,
                                  stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, timeout=10)
                if result.returncode:
                    self.failed = True
                    return
            except (OSError, subprocess.TimeoutExpired):
                self.failed = True
                return

    def check(self):
        if self.failed:
            raise Stopped('Administrator authorization ended before the build finished.',
                          options=['Run the same command again. Verified downloads are kept.'])

    def close(self):
        self.stop.set()
        if self.thread:
            self.thread.join()

    def __enter__(self):
        return self

    def __exit__(self, *exc):
        self.close()
