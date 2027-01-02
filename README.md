# migpack

**Dynamic MIG partitioning that places, replans and defragments GPU slices as jobs come and
go.**

> **Status: pre-release.** The planner, the simulator and the controller work on a simulated
> cluster; nothing has run on a real GPU yet. [`docs/PLAN.md`](docs/PLAN.md) is the roadmap.

NVIDIA Multi-Instance GPU (MIG) splits a GPU into hardware-isolated instances, but only in
fixed sizes and at fixed positions. Tools that create the right-sized instance when a job
arrives already exist. None of them decides *where* it goes with the next jobs in mind, or
*rearranges* running instances when a request is blocked only because the free slices are in
the wrong places. migpack is that missing layer.

Users ask for memory — `migpack submit -memory 18 IMAGE` — and migpack works at three levels, from cheapest to
most expensive:

1. **Place** each new request where it fragments the GPU least.
2. **Replan** the queue as a batch whenever a partition is released.
3. **Defragment** by moving preemptible or checkpointable jobs, only when the gain outweighs
   the cost.

## Approach

Simulation first. Placement and defragmentation policies are developed and compared in a
discrete-event simulator, then in a Kubernetes cluster with simulated GPUs
([gpu-sim](https://github.com/MiguelGarrido02/gpu-sim)), and only then validated on real
hardware in one short, pre-scripted session. The same planner library runs in all three.

migpack does not reimplement what exists: the
[NVIDIA DRA driver](https://dra-driver-nvidia-gpu.sigs.k8s.io/) creates and destroys the
instances, Kueue handles queues and quotas, and SkyPilot can stay the front door.

## Try it

On a kind cluster with simulated MIG GPUs from gpu-sim (`hack/setup-cluster.sh
topologies/h100-mig.yaml` there):

```sh
docker build -t migpack-controller:dev . && kind load docker-image migpack-controller:dev --name gpu-sim
helm install migpack deploy/helm/migpack -n migpack-system --create-namespace \
  --set image.repository=migpack-controller,image.tag=dev,image.pullPolicy=Never
go run ./cmd/migpack submit -memory 18 -tolerate kwok.x-k8s.io/node busybox
go run ./cmd/migpack status
```

Any pod annotated `migpack.io/memory: "18"` with a claim from the MIG device class is placed
the same way; only migpack allocates such claims. With Kueue, map the class to a quota
resource (`resources.deviceClassMappings` in its configuration) and submit with `-queue`:
migpack places a pod once Kueue admits it. `go run ./cmd/migpack-sim run experiments/001-l1-placement/experiment.yaml` runs a
simulation.

## Documentation

- [Project plan](docs/PLAN.md)
- [Prior art](docs/research/prior-art.md)
- [Architecture decisions](docs/adr/)

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md).

## License

[Apache License 2.0](LICENSE). NVIDIA, MIG and CUDA are trademarks of NVIDIA Corporation;
this project is not affiliated with or endorsed by NVIDIA. See [NOTICE](NOTICE).
