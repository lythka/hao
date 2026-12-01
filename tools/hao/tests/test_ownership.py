"""A drive that ignores ownership: hao turns ownership on for drives it erases, asks once before it builds onto one the
user chose, and says plainly what to do when the answer is no."""
from pathlib import Path
import os
import sys
import tempfile
import unittest
from unittest import mock

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent / 'src'))
import builder as BUILD        # noqa: E402
import installer as INST       # noqa: E402
import stick as STICK          # noqa: E402
from console import Stopped    # noqa: E402


class Done:
    def __init__(self, rc=0):
        self.returncode, self.stdout, self.stderr = rc, '', ''


class Console:
    def __init__(self, answer):
        self.answer, self.asked, self.items, self.events = answer, [], [], []
        self.authorization = mock.Mock()

    def ask(self, prompt):
        self.asked.append(prompt)
        return self.answer

    def event(self, name, **kw):
        self.events.append((name, kw))

    def item(self, text, *a, **kw):
        self.items.append(text)


class Host:
    def __init__(self, euid=501):
        self._euid = euid

    def euid(self):
        return self._euid


class Offer(unittest.TestCase):
    def drive(self, d, mode=0o775):
        os.chmod(d, mode)
        state = {'ignores': True}
        calls = []

        def run(argv, **kw):
            calls.append(argv)
            if 'enableOwnership' in argv:
                state['ignores'] = False
            if argv[-2:] == ['go-w', d]:
                os.chmod(d, 0o755)
            return Done()
        return state, calls, run, (lambda p: d if state['ignores'] else None)

    def test_a_drive_that_keeps_ownership_is_not_asked_about(self):
        c = Console('y')
        self.assertFalse(BUILD.offer_ownership(c, Host(), '/x', run=None, ignores=lambda p: None))
        self.assertEqual(c.asked, [])

    def test_yes_turns_ownership_on_with_the_password_already_given(self):
        with tempfile.TemporaryDirectory() as d:
            state, calls, run, ignores = self.drive(d)
            c = Console('')                                     # Return: the default, yes
            self.assertTrue(BUILD.offer_ownership(c, Host(), d + '/macOS27', run=run, ignores=ignores))
            self.assertEqual(c.asked, [BUILD.OWNERSHIP_QUESTION])
            self.assertEqual(calls, [['sudo', '-n', '/usr/sbin/diskutil', 'enableOwnership', d],
                                     ['sudo', '-n', '/bin/chmod', 'go-w', d]])
            c.authorization.check.assert_called_once()
            self.assertIn('ownership turned on for %s' % d, c.items)

    def test_as_root_no_sudo_and_a_private_top_folder_is_left_as_it_is(self):
        with tempfile.TemporaryDirectory() as d:
            state, calls, run, ignores = self.drive(d, mode=0o755)
            BUILD.offer_ownership(Console('y'), Host(euid=0), d, run=run, ignores=ignores)
            self.assertEqual(calls, [['/usr/sbin/diskutil', 'enableOwnership', d]])

    def test_no_stops_with_the_plain_advice(self):
        with tempfile.TemporaryDirectory() as d:
            state, calls, run, ignores = self.drive(d)
            with self.assertRaises(Stopped) as x:
                BUILD.offer_ownership(Console('n'), Host(), d, run=run, ignores=ignores)
            self.assertEqual(calls, [])
            text = str(x.exception.__dict__)
            self.assertIn('lets any user of this Mac change its files', text)
            self.assertIn('Ignore ownership on this volume', text)

    def test_a_drive_that_still_ignores_ownership_stops(self):
        with tempfile.TemporaryDirectory() as d:
            with self.assertRaises(Stopped):
                BUILD.offer_ownership(Console('y'), Host(), d, run=lambda argv, **kw: Done(),
                                      ignores=lambda p: d)

    def test_the_question_is_in_plain_words(self):
        q = BUILD.OWNERSHIP_QUESTION
        self.assertTrue(q.startswith('This drive lets any user of this Mac change its files.'))
        self.assertTrue(q.rstrip().endswith('[Y/n]'))


class Advice(unittest.TestCase):
    def test_each_reason_gets_its_own_advice(self):
        drive = INST.private_folder_advice('/Volumes/X lets any user of this Mac change its files')
        self.assertIn('this Mac\'s own disk', drive[0])
        self.assertIn('Ignore ownership on this volume', drive[1])
        self.assertIn('chmod go-w', INST.private_folder_advice('/x can be written by others')[0])


class ErasedDrive(unittest.TestCase):
    def test_hao_turns_ownership_on_for_a_drive_it_erases_and_not_for_an_image_of_the_user(self):
        calls = []
        host = mock.Mock()
        host.run = lambda argv, **kw: calls.append(list(argv)) or Done()
        STICK.keep_ownership(host, ('disk4s3', '/Volumes/HAO', 'UUID'), ['sudo', '-n'])
        self.assertEqual(calls, [['sudo', '-n', 'diskutil', 'enableOwnership', '/Volumes/HAO']])
        calls.clear()
        STICK.keep_ownership(host, ('disk4s3', '/Volumes/HAO', 'UUID'), [])         # as root
        self.assertEqual(calls, [['diskutil', 'enableOwnership', '/Volumes/HAO']])
        calls.clear()
        STICK.keep_ownership(host, None, [])
        self.assertEqual(calls, [])


if __name__ == '__main__':
    unittest.main()
