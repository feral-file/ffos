"""Regression checks for the maintenance SDK and public compositor boundary."""
import json
from pathlib import Path
import runpy
import unittest

root = Path(__file__).resolve().parents[1]
verify = runpy.run_path(str(root / 'tools/verify-engine.py'))
pin = json.loads((root / 'maintenance/cef-ff1.json').read_text())


class EngineBoundary(unittest.TestCase):
    def test_pin(self):
        verify['validate'](pin)
        for prefix in ('-rc1', '-native', '-ff1', '-pre', '-feature'):
            bad = dict(pin, url=pin['url'].rsplit('/', 1)[0] + prefix + '/' + pin['archive'])
            with self.assertRaises(ValueError):
                verify['validate'](bad)

    def test_archive(self):
        with self.assertRaisesRegex(ValueError, 'untrusted archive'):
            verify['verify'](root / 'dependencies.json', root / 'dependencies.json')

    def test_boundary(self):
        for name in ['atomic_output.cpp', 'atomic_output.hpp', 'browser_surface.c']:
            code = (root / 'src' / name).read_text()
            for forbidden in ('include/cef_', 'ui/ozone/', 'third_party/blink/',
                              'FF1BoundedWebGL', 'FF1_KMS_RENDER', 'ScanoutPresenter'):
                self.assertNotIn(forbidden, code)
        launch = (root / 'src/sandbox.cpp').read_text()
        self.assertIn('--ozone-platform=wayland', launch)
        self.assertNotIn('--no-sandbox', launch)
        build = (root / 'tools/build-ff1.sh').read_text()
        self.assertIn('pin=maintenance/cef-ff1.json', build)
        self.assertIn('python3 tools/verify-engine.py', build)


if __name__ == '__main__':
    unittest.main()
