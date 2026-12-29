"""Train one causal speech mask network with an optional speaker branch."""
import argparse
import time
from pathlib import Path

import numpy as np
import torch
from torch import nn
from torch.nn.functional import interpolate

from prepare import WIDTHS


class VoiceMask(nn.Module):
    def __init__(self):
        super().__init__()
        self.shared = nn.Sequential(nn.Linear(384, 768), nn.ReLU(),
                                    nn.Linear(768, 768), nn.ReLU())
        self.denoise = nn.Linear(768, 64)
        self.personal = nn.Sequential(nn.Linear(1024, 768), nn.ReLU(),
                                      nn.Linear(768, 512), nn.ReLU(),
                                      nn.Linear(512, 64))

    def forward(self, x, condition):
        acoustic = self.shared(x)
        speech = self.denoise(acoustic)
        target = self.personal(torch.cat((acoustic, condition), -1))
        return speech.float().sigmoid(), target.float().sigmoid()


def shape(amp):
    return .5 * (amp / amp.mean(-1, keepdim=True).clamp_min(1e-12) + .001).log()


def examples(bank, batch=48, steps=64):
    device = bank.device
    n, length, _ = bank.shape
    assert n == 32 and length > 1800
    widths = torch.tensor(WIDTHS, device=device).float()
    freq = widths.cumsum(0) - .5 * widths + .5
    index = torch.arange(64, device=device).float()
    t = torch.arange(steps, device=device)
    age = t[:, None] - t

    def smooth(alpha):
        # Evaluate the causal EMA at every training hop as one matrix
        # product. A new stream initializes state from its first sample.
        coeff = ((1 - alpha) ** age.clamp_min(0)).tril() * alpha
        coeff[:, 0] /= alpha
        return coeff

    quick, medium, slow = smooth(.25), smooth(.07), smooth(.025)

    def rand(*dims):
        return torch.rand(*dims, device=device)

    def scalar():
        return rand(batch, 1, 1)

    def normal(*dims):
        return torch.randn(*dims, device=device)

    def sample(ids, duration, count=1):
        start = torch.randint(length - duration, (batch, count, 1), device=device)
        frames = start + torch.arange(duration, device=device)
        return bank[ids[:, None, None], frames].flatten(1, 2)

    def curve(bins):
        noise = normal(batch, 1, bins)
        return interpolate(noise, size=64, mode='linear', align_corners=True)

    def unit(x):
        return x / x.mean((1, 2), keepdim=True).clamp_min(1.e-6)

    def condition(ids, eq, fast, long, spectrum):
        # Several non-contiguous phonetic contexts from the same voice.
        # Vary microphone response and enrollment noise independently.
        ref = sample(ids, 48, 8).view(batch, 8, 48, 64)
        ref = ref * (eq * (.28 * curve(6)).exp())[:, None]
        floor = ref.mean((1, 2, 3), keepdim=True) * (.005 * scalar()**4)[:, None]
        amp = (ref + floor).sqrt().mean(2)
        profile = shape(amp.mean(1, keepdim=True))
        prototypes = shape(amp)
        # Distances only select a template. No gradients, lookahead or
        # dependence on the future mixture are needed for this lookup.
        distance = prototypes.square().sum(-1)[:, None] - 2 * (fast @ prototypes.transpose(1, 2))
        best = distance.argmin(-1, keepdim=True)
        nearest = prototypes.gather(1, best.expand_as(fast))
        nearest = torch.where(scalar() < .22, profile, nearest)  # legacy enrollment
        return torch.cat((profile.expand_as(fast), fast-profile, long-profile, spectrum-nearest), -1)

    while True:
        a = torch.randint(n, (batch,), device=device)
        b = (a + torch.randint(1, n, (batch,), device=device)) % n
        eq = (.95 * curve(6) + .45 * curve(24)).exp()
        clean = unit(sample(a, steps) * eq)
        other = unit(sample(b, steps) * (.95 * curve(6) + .45 * curve(24)).exp())
        clean *= scalar() > .08
        other *= (scalar() < .64) * 10 ** (1.45 * scalar() - .87)
        voices = clean + other

        # Coloured stationary noise, hum with spectral leakage, impulses
        # and independent fluctuations in narrow versus wider bands.
        colour = widths * freq.pow(-2 * scalar()) * curve(8).exp()
        centre = torch.where(scalar() < .45, 1 + 5 * scalar(), 60 * scalar()**2)
        peak = (-((index - centre) / (.48 + 1.8 * scalar()**2)).square()).exp()
        texture = colour + peak * colour.mean(-1, True) * (115 * scalar()**3)
        variation = -rand(batch, steps, 64).clamp_min(1e-8).log()
        noise = unit(texture * (1 + (variation - 1) / widths.sqrt() + scalar()**3))
        noise *= 1 + (rand(batch, steps, 1) < .025) * 12 * scalar()
        noise *= (scalar() < .82) * 10 ** (2.9 * scalar() - 2.3)
        mixed = voices + noise
        # Randomize phase in unresolved bands for both interferers.
        cross = (clean * other + voices * noise).sqrt()
        p = (mixed + 1.55 * cross * (2 * rand(*clean.shape) - 1) / widths.sqrt()).clamp_min(0)
        mean = p.mean(-1, True).clamp_min(1e-12)
        amp = p.sqrt()
        envelope = medium @ p
        short = shape(quick @ amp)
        long = shape(slow @ amp)
        spectrum = .25 * (p / mean + 1e-5).log() + .5
        change = (.25 * ((p + mean * 1e-5)/(envelope + mean * 1e-5)).log()).clamp(-2, 2)
        variation = 1 - (medium @ amp).square() / (envelope + mean*1e-5)
        past = spectrum[:, (t-2).clamp_min(0)]
        acoustic = torch.cat((spectrum, change, short, long, variation, spectrum-past), -1)
        speaker = condition(a, eq, short, long, spectrum)
        generic = (voices/(mixed+1e-8)).sqrt()
        target = (clean/(mixed+1e-8)).sqrt()
        weight = .018 + mixed.clamp_min(1e-8).pow(.42)
        yield acoustic, speaker, generic, target, weight


def train(args):
    torch.manual_seed(751)
    torch.set_float32_matmul_precision('high')
    bank = torch.as_tensor(np.load(args.cache)[:-8], device=args.device)
    batches = examples(bank)
    model = VoiceMask().to(args.device)
    cuda = args.device == 'cuda'
    opt = torch.optim.AdamW(model.parameters(), lr=.00095, fused=cuda)
    schedule = torch.optim.lr_scheduler.CosineAnnealingLR(opt, args.steps, eta_min=.00005)
    now = time.monotonic()
    print('training', len(bank), 'speakers,', sum(p.numel() for p in model.parameters()), 'parameters')
    for step in range(1, args.steps+1):
        acoustic, speaker, speech, target, weight = next(batches)
        with torch.autocast(device_type=args.device, dtype=torch.bfloat16, enabled=cuda):
            generic, personal = model(acoustic, speaker)
        # Preserve clean speech. A personal mask cannot exceed the all-voice
        # mask in the ideal power ratios, even when there are two talkers.
        denoise = (generic-speech).square() * (1 + .5 * (speech > .95))
        extract = (personal-target).square() * (1 + .55 * (target > .95))
        loss = (weight * (.65 * denoise + extract + .2 * (personal-generic).relu().square())).mean()
        opt.zero_grad(set_to_none=True)
        loss.backward()
        opt.step()
        schedule.step()
        if step == 1 or step % 1000 == 0 or step == args.steps:
            print(step, 'loss', round(loss.item(), 6), 'elapsed', round(time.monotonic()-now, 1))
            w = np.concatenate([p.detach().cpu().numpy().ravel() for p in model.parameters()])
            assert w.size == 2149248 and np.isfinite(w).all()
            w.astype('<f4').tofile(args.output)


if __name__ == '__main__':
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument('cache', type=Path)
    p.add_argument('output', type=Path)
    p.add_argument('--steps', type=int, default=30000)
    p.add_argument('--device', choices=['cpu','cuda'], default='cuda')
    train(p.parse_args())
