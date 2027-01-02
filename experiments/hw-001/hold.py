#!/usr/bin/env python3
"""E4 workload: holds GB of GPU memory and counts, printing the count and a checksum each second.

After a move the count must go on and the checksum must not change.
"""
import json
import sys
import time

import torch

gb = float(sys.argv[1])
x = torch.rand(int(gb * 2**30 / 4), device="cuda")
checksum = x.sum().item()
i = torch.zeros(1, device="cuda")
while True:
    i += 1
    x.mul_(1)
    print(json.dumps({"t": time.time(), "i": int(i.item()), "sum": x.sum().item(), "was": checksum}), flush=True)
    time.sleep(1)
