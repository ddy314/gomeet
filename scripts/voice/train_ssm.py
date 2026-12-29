"""Train a causal diagonal state-space speech enhancer on complex STFT mixtures."""
import argparse
import time
from pathlib import Path

import numpy as np
import torch
from torch import nn
import torch.nn.functional as F

from prepare import WIDTHS
from train import shape

STEPS, GROUPS, HIDDEN = 64, 16, 1024


class Enhancer(nn.Module):
    def __init__(self):
        super().__init__()
        self.speaker = nn.Sequential(nn.Linear(64, 256), nn.ReLU(), nn.Linear(256, 128))
        self.film = nn.Linear(128, 2048)
        self.first = nn.Linear(768, HIDDEN)
        self.logit = nn.Parameter(torch.linspace(-1.4, 3.5, GROUPS))
        self.readout = nn.Parameter(torch.linspace(-.75, .75, HIDDEN).roll(320))
        self.layers = nn.Sequential(nn.Linear(HIDDEN, HIDDEN), nn.ReLU(),
                                    nn.Linear(HIDDEN, HIDDEN), nn.ReLU(), nn.Linear(HIDDEN, 128))
        t = torch.arange(STEPS)
        self.register_buffer('age', t[:, None] - t)

    def forward(self, x, ref, personal):
        # Embed once. Both modes run the same stack with a zero condition
        # for general speech. Reference envelopes have no temporal ordering.
        embedding = self.speaker(ref).mean(1, keepdim=True)
        gamma, beta = (self.film(embedding) * personal).chunk(2, -1)
        z = F.relu(self.first(x))
        # Evaluate diagonal recurrence h[t] = d*h[t-1] + (1-d)*z[t]
        # as a causal lower triangular convolution during training.
        d = self.logit.sigmoid()[:, None, None]
        kernel = ((1-d) * d.pow(self.age.clamp_min(0))).tril()
        grouped = z.unflatten(-1, (GROUPS, -1)).transpose(1, 2)
        h = (kernel @ grouped).transpose(1, 2).flatten(2)
        a = F.relu((z + self.readout * h) * (1 + gamma) + beta)
        r, i = self.layers(a).float().chunk(2, -1)
        return r.sigmoid(), .5*i.tanh()

    def export(self, path):
        # The streaming runtime uses the expanded learned decay, no exponentiation.
        chunks = [*self.speaker.parameters(), *self.film.parameters(),
                  *self.first.parameters(), self.logit.sigmoid().repeat_interleave(HIDDEN//GROUPS),
                  self.readout, *self.layers.parameters()]
        w = torch.cat([p.detach().flatten() for p in chunks]).cpu().numpy()
        assert np.isfinite(w).all()
        tmp = path.with_suffix('.tmp')
        w.astype('<f4').tofile(tmp)
        tmp.replace(path)


def batches(bank, batch=32):
    device = bank.device
    n, length, _ = bank.shape
    assert n == 32 and length > 1800
    def arange(k):
        return torch.arange(k, device=device)
    def rand(*dims):
        return torch.rand(*dims, device=device)
    def normal(*dims):
        return torch.randn(*dims, device=device)
    def scalar():
        return rand(batch, 1, 1)
    def curve(k):
        return F.interpolate(normal(batch, 1, k), size=160, mode='linear', align_corners=True)
    def segment(ids):
        start = torch.randint(length-STEPS, (batch, 1), device=device)
        return bank[ids[:, None], start + t]
    def unit(x):
        return x * x.abs().square().mean((1, 2), keepdim=True).clamp_min(1e-9).rsqrt()

    t = arange(STEPS)
    f = arange(160).float()+1
    age = t[:, None] - t
    bands = torch.as_tensor(np.repeat(np.arange(64), WIDTHS), device=device)
    group = F.one_hot(bands, 64).float()
    def power(x):
        return (x.real.square() + x.imag.square()) @ group
    def smooth(alpha):
        k = ((1-alpha)**age.clamp_min(0)).tril()*alpha
        k[:, 0] /= alpha
        return k
    quick, medium, slow = smooth(.25), smooth(.07), smooth(.025)
    # Sample reference envelopes from the unmixed speaker bank.
    ref_bank = power(bank).sqrt().unfold(1, 48, 24).mean(-1)

    while True:
        sid = torch.randint(n, (batch,), device=device)
        other = (sid + torch.randint(1, n, (batch,), device=device)) % n
        eq = (.42 * curve(6) + .2 * curve(24)).exp()
        a = unit(segment(sid) * eq) * (scalar() > .06)
        b = unit(segment(other) * (.42 * curve(6) + .2 * curve(24)).exp())
        b = b * (scalar() < .56) * 10**(.8*scalar() - .47)
        # Broad coloured noise, transients, and a coherent low-frequency
        # sinusoid with random sub-bin frequency and phase.
        colour = f.pow(-scalar()) * (.55*curve(8)).exp()
        white = torch.complex(normal(*a.shape), normal(*a.shape)) * colour
        tone = 1.4 + scalar().square()*18
        phase = tone * t[None, :, None] * (2*torch.pi*480/1024) + scalar()*6.283
        peak = torch.polar((-(f-tone).square()/.8).exp(), phase - f*2.94524)
        noise = unit(white) + unit(peak) * (scalar() < .6) * 3*scalar()
        noise = unit(noise * (1 + (rand(batch, STEPS, 1) < .02) * 4 * scalar()))
        noise *= (scalar() < .73) * 10**(1.45*scalar() - 1.12)

        personal = (scalar() < .68).float()
        mix = a+b+noise
        p = power(mix)
        mean = p.mean(-1, True).clamp_min(1e-12)
        amp = p.sqrt()
        envelope = medium @ p
        short = shape(quick @ amp)
        long = shape(slow @ amp)
        spec = .25*(p/mean + 1e-5).log() + .5
        change = (.25*((p+mean*1e-5)/(envelope+mean*1e-5)).log()).clamp(-2, 2)
        variation = 1 - (medium @ amp).square() / (envelope + mean*1e-5)
        past = spec[:, (t-2).clamp_min(0)]
        idx = torch.randint(ref_bank.size(1), (batch, 8), device=device)
        ref = ref_bank[sid[:, None], idx]
        band_eq = ((eq * (.12*curve(6)).exp()) @ group) / group.sum(0)
        ref = ref*band_eq + ref.mean((1, 2), keepdim=True)*.04*scalar()**3
        profile = shape(ref.mean(1, keepdim=True))
        templates = shape(ref)
        dist = templates.square().sum(-1)[:, None] - 2*(short @ templates.transpose(1, 2))
        nearest = templates.gather(1, dist.argmin(-1, keepdim=True).expand_as(short))
        nearest = torch.where(scalar() < .2, profile, nearest)
        condition = torch.cat([profile.expand_as(spec), short-profile, long-profile, spec-nearest], -1)
        # Normalized complex cross spectrum with the preceding hop.
        cross = mix[:, 1:] * mix[:, :-1].conj()
        denom = (amp[:, 1:] * amp[:, :-1]).clamp_min(1e-10)
        phase = torch.cat([cross.real @ group / denom, cross.imag @ group / denom], -1)
        x = torch.cat([spec, change, short, long, variation, spec-past,
                       condition*personal, F.pad(phase, (0, 0, 1, 0))], -1)

        target = a + (1-personal)*b
        clean = power(target)
        total = clean + power(personal*b+noise)
        projection = target * mix.conj()
        real = (projection.real @ group)/(p+1e-8)
        imag = (projection.imag @ group)/(p+1e-8)
        ratio = (clean/(total+1e-8)).sqrt()
        real = .55*real.clamp(0, 1) + .45*ratio
        weight = (.02 + total.clamp_min(1e-8).pow(.44)) * (1 + .65*(ratio > .96))
        yield x, torch.cat([profile, templates], 1), personal, real, imag.clamp(-.5, .5), weight


def train(args):
    torch.manual_seed(877)
    torch.set_float32_matmul_precision('high')
    device = args.device
    bank = torch.as_tensor(np.load(args.cache, mmap_mode='c')[:-8], device=device)
    examples = batches(bank)
    model = Enhancer().to(device)
    cuda = device == 'cuda'
    opt = torch.optim.AdamW(model.parameters(), lr=.00072, fused=cuda)
    schedule = torch.optim.lr_scheduler.CosineAnnealingLR(opt, args.steps, eta_min=.000045)
    print('learned parameters', sum(p.numel() for p in model.parameters()))
    start = time.monotonic()
    for step in range(1, args.steps+1):
        x, ref, personal, r, i, w = next(examples)
        with torch.autocast(device_type=device, dtype=torch.bfloat16, enabled=cuda):
            real, imag = model(x, ref, personal)
        loss = (w * ((real-r).square() + .7*(imag-i).square())).mean()
        opt.zero_grad(set_to_none=True)
        loss.backward()
        opt.step()
        schedule.step()
        if step == 1 or step % 1000 == 0 or step == args.steps:
            print(step, 'loss', round(loss.item(), 6), 'elapsed', round(time.monotonic()-start, 1))
            model.export(args.output)


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('cache', type=Path)
    parser.add_argument('output', type=Path)
    parser.add_argument('--steps', type=int, default=30000)
    parser.add_argument('--device', choices=['cpu', 'cuda'], default='cuda')
    train(parser.parse_args())
