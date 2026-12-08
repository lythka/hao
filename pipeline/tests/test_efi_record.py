"""pipeline/efi-record on fixtures: a qemu_reference target, a fake OpenCore release, a small OCLP source archive (no
OCLP builder runs). The record is deterministic, names each file by archive and member, and gives back the tree
build-efi.py made; a ready tree (EFI_TREE) is taken only when it is that tree."""
import hashlib
import io
import json
import os
from pathlib import Path
import runpy
import subprocess
import sys
import tarfile
import tempfile
import unittest
import zipfile

TOP = Path(__file__).resolve().parents[2]
TOOL = TOP/'pipeline/efi-record'
R = runpy.run_path(str(TOOL))
BUILD = runpy.run_path(str(TOP/'pipeline/stages/build-efi.py'))


def zipped(files):
    b = io.BytesIO()
    with zipfile.ZipFile(b, 'w') as z:
        for name, data in files.items():
            z.writestr(zipfile.ZipInfo(name), data)
    return b.getvalue()


def fixtures(root):
    """The archives, the reference tree made of their files, and a folder with one reviewed target."""
    lilu = zipped({'Lilu.kext/Contents/Info.plist': b'lilu', 'Other.kext/Contents/Info.plist': b'same bytes'})
    other = zipped({'Unrelated.kext/Contents/x': b'lilu'})      # holds Lilu's bytes under another name
    source = root/'oclp-source.tar'
    with tarfile.open(source, 'w') as t:
        for name, data in (('payloads/Drivers/apfs_aligned.efi', b'ref apfs'), ('payloads/Kexts/A-first.zip', other),
                           ('payloads/Kexts/Lilu-v1-RELEASE.zip', lilu)):
            info = tarfile.TarInfo(name)
            info.size = len(data)
            t.addfile(info, io.BytesIO(data))
    opencore = root/'OpenCore-1.0.5-RELEASE.zip'
    opencore.write_bytes(zipped({'X64/EFI/BOOT/BOOTx64.efi': b'release boot', 'X64/EFI/OC/OpenCore.efi': b'release core',
                                 'X64/EFI/OC/Drivers/OpenRuntime.efi': b'release runtime', 'IA32/EFI/OC/OpenCore.efi': b'32'}))
    hfsplus = root/'HfsPlus.efi'
    hfsplus.write_bytes(b'ref hfs')
    virtualsmc = root/'VirtualSMC-1.3.8-RELEASE.zip'
    virtualsmc.write_bytes(zipped({'Kexts/VirtualSMC.kext/Contents/MacOS/VirtualSMC': b'smc'}))
    ref = root/'reference'
    import plistlib
    for name, data in {'EFI/BOOT/BOOTx64.efi': b'ref boot', 'EFI/OC/OpenCore.efi': b'ref core',
                       'EFI/OC/Drivers/OpenRuntime.efi': b'ref runtime', 'EFI/OC/Drivers/HfsPlus.efi': b'ref hfs',
                       'EFI/OC/Drivers/apfs_aligned.efi': b'ref apfs', 'EFI/OC/Kexts/Lilu.kext/Contents/Info.plist': b'lilu',
                       'EFI/OC/Kexts/VirtualSMC.kext/Contents/MacOS/VirtualSMC': b'smc',
                       'EFI/OC/config.plist': plistlib.dumps({
                           'Kernel': {'Add': [dict(BundlePath='Lilu.kext', Enabled=True)]},
                           'UEFI': {'Drivers': [], 'APFS': {'EnableJumpstart': True, 'GlobalConnect': False}}})}.items():
        (ref/name).parent.mkdir(parents=True, exist_ok=True)
        (ref/name).write_bytes(data)
    targets = root/'targets'
    targets.mkdir()
    (targets/'generic.json').write_text(json.dumps(dict(model='iMac20,1', efi_build=dict(base='qemu_reference'))))
    return dict(source=source, opencore=opencore, hfsplus=hfsplus, virtualsmc=virtualsmc, reference=ref, targets=targets)


def tool(*args, **env):
    return subprocess.run([sys.executable, '-I', '-B', str(TOOL), *map(str, args)], capture_output=True, text=True,
                          env=dict(os.environ, **env))


def make(root, f, out, **env):
    work = root/('work-' + out)
    work.mkdir()
    return tool('make', root/out, '--python', sys.executable, '--source', f['source'], '--opencore', f['opencore'],
                '--revision', 'abc123', '--reference', f['reference'], '--hfsplus', f['hfsplus'],
                '--virtualsmc', f['virtualsmc'], '--models', '', '--targets', f['targets'], '--work', work, **env)


class Record(unittest.TestCase):
    def setUp(self):
        self.folder = tempfile.TemporaryDirectory()
        self.addCleanup(self.folder.cleanup)
        self.root = Path(self.folder.name).resolve()
        self.f = fixtures(self.root)
        done = make(self.root, self.f, 'record.json')
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.record = json.loads((self.root/'record.json').read_text())

    def tree(self, out, record='record.json', key='qemu_reference/generic'):
        return tool('tree', self.root/record, key, self.root/out, '--source', self.f['source'], '--opencore',
                    self.f['opencore'], '--hfsplus', self.f['hfsplus'], '--virtualsmc', self.f['virtualsmc'])

    def test_the_record_is_the_same_bytes_again_and_holds_no_path_or_date(self):
        again = make(self.root, self.f, 'again.json', TZ='Asia/Tokyo', HOME=str(self.root/'elsewhere'))
        self.assertEqual(again.returncode, 0, again.stderr)
        self.assertEqual((self.root/'record.json').read_bytes(), (self.root/'again.json').read_bytes())
        self.assertNotIn(str(self.root), (self.root/'record.json').read_text())
        self.assertEqual(list((self.root/'work-record.json').iterdir()), [])        # nothing left of the builds
        # and nothing written beside the inputs (the builder runs with -B: a row read in place stays as it is)
        self.assertEqual([p for p in self.root.rglob('__pycache__')], [])

    def test_each_file_is_named_by_archive_and_member_or_carried(self):
        r = self.record
        self.assertEqual(sorted(r['trees']), ['qemu_reference/generic'])
        self.assertEqual(r['refused'], {})
        self.assertEqual({k: v['kind'] for k, v in r['archives'].items()},
                         {'opencore': 'zip', 'oclp_source': 'tar', 'ocbinarydata_hfsplus': 'file', 'virtualsmc_release': 'zip'})
        self.assertEqual(r['archives']['oclp_source']['sha256'], hashlib.sha256(self.f['source'].read_bytes()).hexdigest())
        where = {e[0]: r['blobs'][e[2]] for e in R['joined'](r, 'qemu_reference/generic') if e[2]}
        self.assertEqual(where['EFI/OC/OpenCore.efi']['from'], ['opencore', 'X64/EFI/OC/OpenCore.efi'])    # the release's
        self.assertEqual(where['EFI/OC/Drivers/HfsPlus.efi']['from'], ['ocbinarydata_hfsplus', ''])
        self.assertEqual(where['EFI/OC/Drivers/apfs_aligned.efi']['from'], ['oclp_source', 'payloads/Drivers/apfs_aligned.efi'])
        # the kext's own zip, not the first that holds the same bytes
        self.assertEqual(where['EFI/OC/Kexts/Lilu.kext/Contents/Info.plist']['from'],
                         ['oclp_source', 'payloads/Kexts/Lilu-v1-RELEASE.zip', 'Lilu.kext/Contents/Info.plist'])
        self.assertEqual(where['EFI/OC/Kexts/VirtualSMC.kext/Contents/MacOS/VirtualSMC']['from'],
                         ['virtualsmc_release', 'Kexts/VirtualSMC.kext/Contents/MacOS/VirtualSMC'])
        # what build-efi.py wrote itself is carried; nothing else is
        self.assertEqual([p for p, b in where.items() if 'from' not in b], ['EFI/OC/config.plist'])
        self.assertIn('<plist', where['EFI/OC/config.plist']['text'])
        # every entry has a mode; a kext is a part of its own
        self.assertIn('EFI/OC/Kexts/Lilu.kext', r['trees']['qemu_reference/generic']['parts'])
        self.assertEqual({e[1] for e in R['joined'](r, 'qemu_reference/generic')}, {0o755, 0o644})

    def test_the_tree_from_the_record_is_build_efis(self):
        old = os.umask(0o022)       # the record's modes are those of this umask (make runs the builder under it)
        try:
            BUILD['build'](None, None, self.f['targets']/'generic.json', 'abc123', self.f['opencore'], self.root/'theirs',
                           reference=self.f['reference'])
        finally:
            os.umask(old)
        done = self.tree('ours')
        self.assertEqual(done.returncode, 0, done.stderr)
        same = tool('compare', self.root/'theirs', self.root/'ours')
        self.assertEqual((same.returncode, same.stdout), (0, 'equal: 18 entries\n'), same.stderr)
        (self.root/'ours/EFI/OC/config.plist').write_text('other')
        (self.root/'ours/EFI/OC/OpenCore.efi').chmod(0o755)
        (self.root/'ours/EFI/extra').mkdir()
        differs = tool('compare', self.root/'theirs', self.root/'ours')
        self.assertEqual(differs.returncode, 1)
        self.assertRegex(differs.stdout, r'EFI/OC/OpenCore.efi: mode 0644, 0755\nEFI/OC/config.plist: sha256 \w+, \w+\n'
                                         r'EFI/extra: only in .*/ours\n')
        self.assertEqual(tool('compare', self.root/'theirs', self.root/'none').returncode, 1)     # not "equal" to nothing

    def test_a_tree_is_refused_without_its_record_or_its_archives(self):
        self.assertIn('has no tree oclp/MacBookPro9,2', self.tree('a', key='oclp/MacBookPro9,2').stderr)
        self.f['opencore'].write_bytes(zipped({'X64/EFI/OC/OpenCore.efi': b'another release'}))
        self.assertIn('is not the opencore this record names', self.tree('b').stderr)
        self.assertFalse((self.root/'a').exists() or (self.root/'b').exists())

    def ready(self, folder, **change):
        args = dict(record_path=self.root/'record.json', target=self.f['targets']/'generic.json', revision='abc123',
                    opencore_sha256=hashlib.sha256(self.f['opencore'].read_bytes()).hexdigest(), dest=self.root/'staged/esp')
        args.update(change)
        (self.root/'staged').mkdir(exist_ok=True)
        return R['ready'](folder, **args)

    def test_a_ready_tree_is_taken_when_it_is_the_records(self):
        self.assertEqual(self.tree('ready').returncode, 0)
        made = self.ready(self.root/'ready')
        self.assertEqual(tool('compare', self.root/'ready', self.root/'staged/esp').returncode, 0)
        self.assertEqual((made['operation'], made['base'], made['model'], made['tree']),
                         ('qemu-reference-base-efi', 'qemu_reference', 'iMac20,1', 'qemu_reference/generic'))
        self.assertEqual(made['files']['EFI/OC/OpenCore.efi'], hashlib.sha256(b'release core').hexdigest())
        self.assertEqual(made['record_sha256'], hashlib.sha256((self.root/'record.json').read_bytes()).hexdigest())

    def test_a_ready_tree_is_refused(self):
        self.assertEqual(self.tree('ready').returncode, 0)
        tree = self.root/'ready'

        def refused(why, folder=tree, **change):
            with self.assertRaisesRegex(R['Failed'], why):
                self.ready(folder, **change)
            self.assertFalse((self.root/'staged/esp').exists())
        refused('not a folder given by its whole path', folder='ready')
        (self.root/'link').symlink_to(tree)
        refused('not a folder given by its whole path', folder=self.root/'link')
        refused('the record is of OCLP abc123, this assembly of fd83bda09', revision='fd83bda09')
        refused('not of this assembly\'s OpenCore archive', opencore_sha256='0' * 64)
        (self.root/'mbp.json').write_text(json.dumps(dict(model='MacBookPro9,2', efi_build=dict(settings={}))))
        refused('the record has no tree oclp/MacBookPro9,2', target=self.root/'mbp.json')
        (self.root/'own.json').write_text(json.dumps(dict(model='PC', efi_build=dict(base='user', folder='/x'))))
        refused('brings its own OpenCore', target=self.root/'own.json')
        (self.root/'staged/esp').mkdir(parents=True)
        with self.assertRaisesRegex(R['Failed'], 'EFI output must be new'):
            self.ready(tree)
        (self.root/'staged/esp').rmdir()
        # the tree itself
        config = tree/'EFI/OC/config.plist'
        text = config.read_bytes()
        config.write_bytes(text + b'\n')
        refused('is not the tree qemu_reference/generic of the record: EFI/OC/config.plist')
        config.write_bytes(text)
        (tree/'EFI/OC/Drivers/More.efi').write_bytes(b'x')
        refused('is not the tree .*: EFI/OC/Drivers/More.efi')
        (tree/'EFI/OC/Drivers/More.efi').unlink()
        config.chmod(0o664)
        refused('holds EFI/OC/config.plist, which others can write')
        config.chmod(0o600)
        refused('is not the tree .*: EFI/OC/config.plist')
        config.chmod(0o644)
        (tree/'EFI/OC/Drivers/HfsPlus.efi').unlink()
        (tree/'EFI/OC/Drivers/HfsPlus.efi').symlink_to(self.f['hfsplus'])
        refused('holds EFI/OC/Drivers/HfsPlus.efi, which is not a file or a folder')
        (tree/'EFI/OC/Drivers/HfsPlus.efi').unlink()
        (tree/'EFI/OC/Drivers/HfsPlus.efi').write_bytes(b'ref hfs')
        self.ready(tree)                                      # whole again: taken

    def test_golden_run_takes_a_ready_tree_only_with_the_record_row(self):
        text = (TOP/'pipeline/golden-run').read_text()
        self.assertIn("os.environ.get('EFI_TREE')", text)
        self.assertIn("checked_row('efi_record')", text)
        self.assertIn('EFI_TREE needs the input row efi_record', text)


if __name__ == '__main__':
    unittest.main()
