#!/usr/bin/env python3
"""E3 load: fp16 matmuls on one MIG instance, printing TFLOP/s each second as JSON lines.

CUDA_VISIBLE_DEVICES=MIG-<uuid> python3 load.py [seconds] > load.jsonl
"""
import json
import sys
import time

import torch

seconds = float(sys.argv[1]) if len(sys.argv) > 1 else 600
n = 4096
a = torch.randn(n, n, device="cuda", dtype=torch.float16)
b = torch.randn(n, n, device="cuda", dtype=torch.float16)
print(json.dumps({"device": torch.cuda.get_device_name(), "n": n}), flush=True)

end = time.time() + seconds
while time.time() < end:
    start, done = time.time(), 0
    while time.time() - start < 1:
        for _ in range(8):
            a @ b
        torch.cuda.synchronize()
        done += 8
    now = time.time()
    print(json.dumps({"t": now, "tflops": 2 * n**3 * done / (now - start) / 1e12}), flush=True)
