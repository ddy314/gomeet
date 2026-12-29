"""Prepare enrollment and different evaluation sentences for the Go tests."""
import sys
from pathlib import Path
from prepare import speakers, speech

root, out = map(Path, sys.argv[1:])
out.mkdir(exist_ok=True)
folders = speakers(root)
assert root.name in ('dev-clean', 'test-clean') and len(folders) == 40
for i, folder in enumerate(folders[-8:] if root.name == 'dev-clean' else folders):
    x = speech(folder, 19)
    assert len(x) == 19 * 48000
    x.astype('<f4').tofile(out / f'{i}.pcm')
    print(i, folder.name)
