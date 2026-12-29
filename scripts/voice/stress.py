"""Opt-in concurrent CUDA load for TestVoiceRealtime/stress only."""
import time

import torch


def main():
    torch.set_num_threads(1)
    name = torch.cuda.get_device_name()
    a = torch.randn((2048, 2048), device="cuda", dtype=torch.float16)
    b = torch.randn_like(a)
    result = torch.empty_like(a)
    count = 0
    report = time.monotonic()
    end = report + 600
    while time.monotonic() < end:
        # Reuse 24 MiB of tensors and bound the number of outstanding kernels.
        for _ in range(8):
            torch.mm(a, b, out=result)
        torch.cuda.synchronize()
        count += 8
        if time.monotonic() >= report:
            # Go terminates the process on cleanup. A closed output pipe also
            # stops the loop if the test runner exits unexpectedly.
            print(f"{name}\t{count}", flush=True)
            report = time.monotonic() + 0.25


if __name__ == "__main__":
    main()
