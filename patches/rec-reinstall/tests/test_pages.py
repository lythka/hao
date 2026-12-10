"""The installer's pages (src/recovery/install-assistant/Reinstall.m) as Apple's Tahoe installer lays them out: one
fixed window with no title bar, the macOS artwork (OSBadge of the bundle's Assets.car, which this recipe installs from
Golden Gate's installer) at the top of every page, larger on the introduction, the buttons centred at the bottom.
The pages themselves are checked on screen (a QEMU Recovery); here the source and the artwork row.
python3.14 -I -B -m unittest discover -s patches/rec-reinstall/tests"""
import json
from pathlib import Path
import runpy
import shutil
import subprocess
import tarfile
import tempfile
import unittest

TOP = Path(__file__).resolve().parents[3]
SRC = (TOP / 'installer/recovery/install-assistant/Reinstall.m').read_text()


def body(start, end):
    return SRC[SRC.index(start):SRC.index(end, SRC.index(start))]


def art_row():
    try:
        p = Path(runpy.run_path(str(TOP / 'pipeline/lock.py'))['path'](str(TOP / 'pipeline/inputs/golden/26B131'),
                                                                        'golden_gate_installer_art'))
        return p if p.is_file() else None
    except (Exception, SystemExit):
        return None


class Window(unittest.TestCase):
    def test_no_title_bar(self):
        launch = body('- (void)applicationDidFinishLaunching:', '\n}\n')
        self.assertIn('NSWindowStyleMaskFullSizeContentView', launch)
        self.assertNotIn('NSWindowStyleMaskClosable', launch)
        for want in ('titleVisibility = NSWindowTitleHidden', 'titlebarAppearsTransparent = YES',
                     'standardWindowButton:b].hidden = YES', 'NSMakeRect(0, 0, WIDTH, HEIGHT)'):
            self.assertIn(want, launch)

    def test_buttons_centred_at_the_bottom_from_the_first_layout(self):
        page = body('- (void)showPage:(NSArray<NSView *> *)views buttons:(NSArray<NSButton *> *)buttons default:'
                    '(NSButton *)def top:', '\n}\n')
        self.assertIn('[row.centerXAnchor constraintEqualToAnchor:page.centerXAnchor]', page)
        self.assertIn('[row.bottomAnchor constraintEqualToAnchor:page.bottomAnchor constant:-34]', page)
        self.assertIn('layoutSubtreeIfNeeded', page)
        self.assertNotIn('NSBoxSeparator', SRC)                      # no rule above the buttons (Tahoe has none)

    def test_intro_is_the_large_artwork_and_continue(self):
        intro = body('- (void)intro:', '\n}\n')
        self.assertIn('[self iconView:INTRO_ART], [self heading]', intro)
        self.assertIn('fmt1(@"To set up the installation of %@, click Continue.", product())', intro)
        self.assertIn('buttons:@[go] default:go top:', intro)
        self.assertIn('[NSImage imageNamed:@"OSBadge"]', SRC)

    def test_license_reads_as_apples(self):
        page = body('- (void)license:', '\n}\n')
        self.assertIn('usesAdaptiveColorMappingForDarkAppearance = YES', page)   # the RTF's black text made light
        self.assertIn('[self iconView:ART], [self heading]', page)
        self.assertIn('L(@"To continue installing the software, you must agree to the terms of the software "\n'
                      '                                   "license agreement.")', page)
        self.assertIn('buttons:@[disagree, agree] default:nil', page)            # Disagree, Agree; no Return key
        sheet = body('- (void)agree:', '\n}\n')
        self.assertIn('a.icon = appIcon(64)', sheet)

    def test_the_icon_is_read_from_the_bundle(self):
        # NSWorkspace's icon of the bundle left a blank placeholder in the Recovery's alert sheets
        icon = body('static NSImage *appIcon(', '\n}\n')
        self.assertIn('info[@"CFBundleIconFile"]', icon)
        self.assertIn('[NSImage imageNamed:name]', icon)
        self.assertNotIn('iconForFile', SRC)

    def test_a_stop_reads_as_one_sentence(self):
        self.assertIn('[NSString stringWithFormat:@"%@: %@", what, cause]', SRC)
        self.assertNotIn('componentsJoinedByString:@" "]', SRC)

    @unittest.skipUnless(art_row() and shutil.which('assetutil'), 'needs the golden_gate_installer_art row and assetutil')
    def test_the_artwork_and_icon_are_in_golden_gates_assets(self):
        with tempfile.TemporaryDirectory() as d, tarfile.open(art_row()) as t:
            t.extract('Resources/Assets.car', d, filter='data')
            info = json.loads(subprocess.run(['assetutil', '--info', str(Path(d) / 'Resources/Assets.car')],
                                             capture_output=True, text=True, check=True).stdout)
        names = {e.get('Name') for e in info[1:]}
        self.assertIn('OSBadge', names)                              # the pages' artwork
        self.assertIn('InstallAssistant', names)                     # CFBundleIconName: the app's and the alerts' icon


if __name__ == '__main__':
    unittest.main()
