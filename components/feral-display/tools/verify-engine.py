"""Reconstruct the shipped CEF DSO from the maintenance archive, independently."""
from pathlib import Path
import hashlib
import json
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile


def validate(pin):
    version = pin['version'].split('+', 1)[0]
    expected = 'https://github.com/feral-file/ff-display-cef/releases/download/'
    if not re.fullmatch(re.escape(expected + 'cef-' + version) +
                        r'(?:-p[1-9][0-9]*)?/' + re.escape(pin['archive']), pin['url']):
        raise ValueError('expected a stable maintenance release')
    if pin['archive'] != 'cef_binary_' + pin['version'] + '_linux64_minimal.tar.xz':
        raise ValueError('archive and version disagree')


def digest(path):
    with open(path, 'rb') as f:
        return hashlib.file_digest(f, 'sha256').hexdigest()


def verify(archive, staged):
    pin = json.loads((Path(__file__).resolve().parents[1] / 'maintenance/cef-ff1.json').read_text())
    validate(pin)
    if digest(archive) != pin['sha256']:
        raise ValueError('untrusted archive')
    with tempfile.TemporaryDirectory() as tmp:
        original = Path(tmp) / 'libcef.so'
        with tarfile.open(archive, 'r|xz') as sdk:
            for item in sdk:
                if item.isfile() and item.name.endswith('/Release/libcef.so'):
                    with original.open('wb') as f:
                        shutil.copyfileobj(sdk.extractfile(item), f)
                    break
        subprocess.run(['strip', '--strip-unneeded', original], check=True)
        if digest(original) != digest(staged):
            raise ValueError('staged engine differs from verified archive')
        print('verified engine', digest(staged))


if __name__ == '__main__':
    verify(*sys.argv[1:])
