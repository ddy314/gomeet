"""Create a memory-mapped bank of complex spectra for causal training."""
import argparse
from pathlib import Path

import numpy as np

from prepare import speakers, speech, WINDOW


def build(corpus, output):
    # Same split and duration as the VoiceMask baseline.
    ids = speakers(corpus)
    assert len(ids) == 40
    n = 250 * 100 - 1
    print(len(ids), 'speakers,', n, 'frames each')
    bank = np.lib.format.open_memmap(output, 'w+', '<c8', (len(ids), n, 160))
    for i, folder in enumerate(ids):
        x = speech(folder, 250)
        if len(x) < 250 * 48000:
            raise ValueError(f'{folder} has under 250 seconds of speech')
        frames = np.lib.stride_tricks.sliding_window_view(x, 960)[::480][:n]
        for j in range(0, n, 512):
            bank[i, j:j+512] = np.fft.rfft(frames[j:j+512] * WINDOW, n=1024)[:, 1:161]
    bank.flush()


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('corpus', type=Path)
    parser.add_argument('output', type=Path)
    args = parser.parse_args()
    build(args.corpus, args.output)
