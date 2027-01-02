#!/usr/bin/env bash
# E4: can cuda-checkpoint move a process from one MIG instance to another, and what does it cost
# per GB? NVIDIA says MIG is not supported yet (NVIDIA/cuda-checkpoint#42), so the first move
# answers the question; the script stops at the first failure. Needs an empty GPU 0 and root.
#
#   sudo ./e4.sh > out/e4.jsonl
set -euo pipefail
cd "$(dirname "$0")"
mkdir -p out
command -v cuda-checkpoint >/dev/null || { echo "cuda-checkpoint is not on root's PATH" >&2; exit 1; }
nvidia-smi -pm 1 >&2
nvidia-smi --query-gpu=driver_version --format=csv,noheader >&2

now() { date +%s.%N; }
since() { awk "BEGIN { print $2 - $1 }"; }
uuids() { nvidia-smi -L | grep -o 'MIG-[0-9a-f-]*' | sort || true; }
create() { # PROFILE-ID:START; prints the new instance's UUID
  local before
  before=$(uuids)
  nvidia-smi mig -i 0 -cgi "$1" -C >&2 || return
  comm -13 <(echo "$before") <(uuids)
}
cleanup() {
  [[ -n ${pid:-} ]] && kill "$pid" 2>/dev/null || true
  nvidia-smi mig -i 0 -dci >&2 || true
  nvidia-smi mig -i 0 -dgi >&2 || true
}
trap cleanup EXIT

move() { # FROM-PROFILE:START TO-PROFILE:START GB
  local src dst log t0 t1 t2 t3 t4 step
  src=$(create "$1")
  dst=$(create "$2")
  log=out/e4-hold-${1/:/@}-${2/:/@}-$3gb.jsonl
  CUDA_VISIBLE_DEVICES=$src python3 hold.py "$3" > "$log" &
  pid=$!
  until grep -q '"i"' "$log"; do kill -0 "$pid"; sleep 1; done
  t0=$(now)
  for step in "lock" "checkpoint" "restore --device-map $src=$dst" "unlock"; do
    if ! out=$(cuda-checkpoint --action $step --pid "$pid" 2>&1); then
      printf '{"from":"%s","to":"%s","gb":%s,"failed":"%s","err":%s}\n' "$1" "$2" "$3" "${step%% *}" "$(printf '%s' "$out" | python3 -c 'import json,sys; print(json.dumps(sys.stdin.read()))')"
      exit 1
    fi
    case $step in lock) t1=$(now) ;; checkpoint) t2=$(now) ;; restore*) t3=$(now) ;; unlock) t4=$(now) ;; esac
  done
  sleep 5
  kill -0 "$pid"
  printf '{"from":"%s","to":"%s","gb":%s,"lock":%s,"checkpoint":%s,"restore":%s,"unlock":%s,"after":%s}\n' \
    "$1" "$2" "$3" "$(since "$t0" "$t1")" "$(since "$t1" "$t2")" "$(since "$t2" "$t3")" "$(since "$t3" "$t4")" "$(tail -1 "$log")"
  kill "$pid"
  wait "$pid" 2>/dev/null || true
  pid=
  cleanup
}

# The same profile at another placement, then a larger profile. H100 profile IDs: 19 is
# 1g.10gb, 5 is 4g.40gb, 9 is 3g.40gb.
move 19:0 19:1 1
for gb in 1 8 30; do move 9:0 9:4 "$gb"; done
for gb in 1 8; do move 19:6 5:0 "$gb"; done
