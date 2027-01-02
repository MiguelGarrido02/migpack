#!/usr/bin/env bash
# Alibaba cluster-trace-gpu-v2023 (FGD, ATC '23). No licence file: the publisher allows use
# "for research or study purpose" (github.com/alibaba/clusterdata README). Never commit the data.
set -euo pipefail

base=https://raw.githubusercontent.com/alibaba/clusterdata/master/cluster-trace-gpu-v2023/csv
dir="$(cd "$(dirname "$0")" && pwd)/alibaba-2023"
mkdir -p "$dir"

files=(openb_node_list_gpu_node.csv openb_pod_list_default.csv "$@")
for f in "${files[@]}"; do
	[[ -s "$dir/$f" ]] && continue
	curl -fsSL --retry 3 -o "$dir/$f.tmp" "$base/$f"
	mv "$dir/$f.tmp" "$dir/$f"
done
echo "$dir"
