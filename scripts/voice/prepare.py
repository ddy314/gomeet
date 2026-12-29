"""Cache independent 48 kHz speech spectra from an extracted LibriSpeech split."""
import argparse
import subprocess
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

import numpy as np
from scipy.signal import resample_poly

HOP = 480
WINDOW = np.sin(np.pi * (np.arange(2 * HOP) + .5) / (2 * HOP)).astype('f')
WIDTHS = [1] * 32 + [2] * 16 + [4] * 8 + [8] * 8


def read(path):
    raw = subprocess.check_output(['flac', '-sdc', '--force-raw-format',
                                   '--endian=little', '--sign=signed', str(path)])
    return resample_poly(np.frombuffer(raw, '<i2').astype('f') / 32768, 3, 1)


def speech(folder, seconds):
    chunks, count = [], 0
    for path in sorted(folder.glob('*/*.flac')):
        chunks.append(read(path))
        count += len(chunks[-1])
        if count >= seconds * 48000:
            break
    return np.concatenate(chunks)[:seconds * 48000]


def features(folder):
    wave = speech(folder, 250)
    frames = np.lib.stride_tricks.sliding_window_view(wave, 960)[::480]
    freq = np.fft.rfft(frames * WINDOW, n=1024)[:, 1:161]
    power = np.add.reduceat(np.abs(freq)**2, np.cumsum([0] + WIDTHS[:-1]), axis=1)
    return power.astype('f')


def speakers(root):
    return sorted(d for d in root.iterdir() if d.is_dir() and d.name.isdecimal())


if __name__ == '__main__':
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument('corpus', type=Path)
    p.add_argument('cache', type=Path)
    args = p.parse_args()
    with ThreadPoolExecutor(max_workers=2) as pool:
        banks = list(pool.map(features, speakers(args.corpus)))
    frames = min(map(len, banks))
    print(len(banks), 'speakers,', frames, 'frames each')
    np.save(args.cache, np.stack([b[:frames] for b in banks]))
