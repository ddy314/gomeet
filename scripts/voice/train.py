"""Train the small causal mask estimator. See scripts/voice/README.md."""
import argparse
import time
from pathlib import Path

import numpy as np
import torch
from torch import nn
from torch.nn.functional import interpolate

from prepare import WIDTHS


def shape(amp):
    return (0.5 * (amp / amp.mean(-1, keepdim=True).clamp_min(1e-12) + .001).log()).clamp(-4, 4)


def train(args):
    torch.manual_seed(751)
    torch.set_float32_matmul_precision('high')
    device = args.device
    # The last eight speakers never enter the training batches or enrollment.
    bank = torch.as_tensor(np.load(args.cache)[:-8], device=device)
    n, length, _ = bank.shape
    assert n >= 2 and length > 1200
    batch, steps = 96, 48
    rand = lambda *sz: torch.rand(*sz, device=device)
    normal = lambda *sz: torch.randn(*sz, device=device)
    model = nn.Sequential(nn.Linear(256, 192), nn.ReLU(), nn.Linear(192, 128),
                          nn.ReLU(), nn.Linear(128, 64), nn.Sigmoid()).to(device)
    opt = torch.optim.AdamW(model.parameters(), lr=.002, fused=device == 'cuda')
    schedule = torch.optim.lr_scheduler.CosineAnnealingLR(opt, args.steps, eta_min=.00015)
    offsets = torch.arange(steps, device=device)
    frame = offsets[:, None] - offsets
    # The triangular matrix evaluates the same one-pole state as the Go code,
    # resetting to the first sample at the start of each training sequence.
    coeff = (.93 ** frame.clamp_min(0)).tril() * .07
    coeff[:, 0] /= .07
    widths = torch.tensor(WIDTHS, device=device).float()
    freq = widths.cumsum(0) - .5 * widths + .5
    i = torch.arange(64, device=device).float()

    def sample(ids, duration):
        start = torch.randint(length - duration, (batch, 1), device=device)
        steps = torch.arange(duration, device=device)
        return bank[ids[:, None], start + steps]

    def curve(bins):
        noise = normal(batch, 1, bins)
        return interpolate(noise, size=64, mode='linear', align_corners=True)

    def power(x):
        return x / x.mean((1, 2), keepdim=True).clamp_min(1.e-6)

    def example():
        a = torch.randint(n, (batch,), device=device)
        b = (a + torch.randint(1, n, (batch,), device=device)) % n
        # Independent EQ per voice. The target and its enrollment have a
        # shared colour plus a smaller mismatch for changes of position.
        eq = (.9 * curve(6) + .45 * curve(24)).exp()
        reference = sample(a, 320).sqrt().mean(1, keepdim=True)
        profile = shape(reference * (eq * (.24 * curve(6)).exp()).sqrt())
        clean = power(sample(a, steps) * eq)
        other = power(sample(b, steps) * (.9 * curve(6) + .45 * curve(24)).exp())
        # Include pauses, noise-only, interfering talkers, stationary and
        # impulsive noise, slowly coloured hiss, and narrow hum peaks.
        def scalar():
            return rand(batch, 1, 1)
        clean = clean * (scalar() > .09)
        other = other * (scalar() < .64) * 10 ** (1.45 * scalar() - .95)
        colour = widths * freq.pow(-2 * scalar()) * curve(8).exp()
        peak = (-((i - 60 * scalar()**2) / (.35 + 2 * scalar())).square()).exp()
        texture = colour + peak * colour.mean(-1, True) * (80 * scalar()**3)
        # A steady tone flickers less than wide-band random hiss.
        flicker = normal(batch, steps, 64).square()
        noise = power(texture * (flicker + .08 + 2.5 * scalar()**2))
        noise *= (1 + (rand(batch, steps, 1) < .025) * 10 * scalar())
        noise *= (scalar() < .86) * 10 ** (2.8 * scalar() - 2.45)
        background = other + noise
        # Random phase cross-term is weaker in the wider high bands.
        p = clean + background + 1.8 * (clean * background / widths).sqrt() * (2 * rand(*clean.shape) - 1)
        mean = p.mean(-1, True).clamp_min(1e-12)
        envelope = coeff @ p
        slow = shape(coeff @ p.sqrt())
        spectrum = .25 * (p / mean + 1e-5).log() + .5
        change = (.25 * ((p + mean * 1e-5) / (envelope + mean * 1e-5)).log()).clamp(-2, 2)
        inputs = torch.cat((spectrum, change, profile.expand_as(p), slow - profile), dim=-1)
        target = (clean / (clean + background + 1e-8)).sqrt()
        weight = (.018 + (clean + background).clamp_min(1e-8).pow(.42))
        # Clean target-only spans should incur a higher cost for colouring
        # isolated speech. Penalize suppressing the first consonant as well.
        weight *= 1 + .8 * (background == 0) + .35 * (change > .5) * target
        return inputs, target, weight

    now = time.monotonic()
    print('training', n, 'speakers,', sum(p.numel() for p in model.parameters()), 'parameters')
    for step in range(1, args.steps + 1):
        x, target, weight = example()
        pred = model(x)
        loss = ((pred - target).square() * weight).mean()
        opt.zero_grad(set_to_none=True)
        loss.backward()
        opt.step()
        schedule.step()
        if step % 1000 == 0 or step == 1 or step == args.steps:
            print(step, 'loss', round(loss.item(), 6), 'elapsed', round(time.monotonic()-now, 1))
            w = np.concatenate([p.detach().cpu().numpy().ravel() for p in model.parameters()])
            assert w.size == 82304 and np.isfinite(w).all()
            w.astype('<f4').tofile(args.output)


if __name__ == '__main__':
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument('cache', type=Path)
    p.add_argument('output', type=Path)
    p.add_argument('--steps', type=int, default=36000)
    p.add_argument('--device', default='cuda')
    train(p.parse_args())
