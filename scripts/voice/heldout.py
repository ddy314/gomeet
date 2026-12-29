"""Prepare disjoint enrollment and evaluation speech for the Go benchmark."""
import sys
from pathlib import Path
from prepare import speakers, speech

root, out = map(Path, sys.argv[1:])
out.mkdir(exist_ok=True)
folders = speakers(root)
assert root.name in ('dev-clean', 'test-clean') and len(folders) == 40
for i, folder in enumerate(folders[-8:] if root.name == 'dev-clean' else folders):
    # Keep the same test interval and legacy enrollment as the 82k baseline.
    # All new enrollment frames start after the evaluation interval.
    x = speech(folder, 165)
    assert len(x) >= 100 * 48000
    x[:19*48000].astype('<f4').tofile(out / f'{i}.pcm')
    x[20*48000:].astype('<f4').tofile(out / f'{i}.enroll')
    print(i, folder.name)
