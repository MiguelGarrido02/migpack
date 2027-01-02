#!/usr/bin/env bash
# E5 setup on the GPU host, after E1-E4: the DRA driver destroys MIG instances it did not create.
# k3s with Kubernetes 1.36, the NVIDIA DRA driver with DynamicMIG, and migpack's chart, with its
# thresholds and restart cost over the replay's speedup of 10. Needs migpack-controller.tar, from
#   docker buildx build --platform linux/amd64 -t migpack-controller:hw -o type=docker,dest=migpack-controller.tar .
#
#   sudo ./e5-setup.sh
set -euo pipefail
cd "$(dirname "$0")"
mkdir -p out
export KUBECONFIG=/etc/rancher/k3s/k3s.yaml

nvidia-ctk --version >/dev/null || { echo "install nvidia-container-toolkit 1.18 or later first" >&2; exit 1; }
curl -sfL https://get.k3s.io | INSTALL_K3S_VERSION=v1.36.8+k3s1 sh -s - --write-kubeconfig-mode 644
command -v helm >/dev/null || curl -fsSL https://raw.githubusercontent.com/helm/helm/main/scripts/get-helm-3 | bash
until kubectl get nodes 2>/dev/null | grep -q ' Ready'; do sleep 2; done
k3s crictl info | grep -q '"enableCDI": true' || echo "warning: containerd has CDI off" >&2

# The driver's kubelet plugin wants NFD's label; one node does without NFD.
kubectl label node --all --overwrite feature.node.kubernetes.io/pci-10de.present=true
helm upgrade --install dra-driver-nvidia-gpu oci://registry.k8s.io/dra-driver-nvidia/charts/dra-driver-nvidia-gpu \
  --version 0.5.1 --namespace dra-driver-nvidia-gpu --create-namespace --wait \
  --set featureGates.DynamicMIG=true --set gpuResourcesEnabledOverride=true \
  --set resources.computeDomains.enabled=false
until kubectl get resourceslices -o name | grep -q .; do sleep 2; done
kubectl get resourceslices -o yaml > out/e5-resourceslices.yaml

k3s ctr images import migpack-controller.tar
helm upgrade --install migpack ../../deploy/helm/migpack -n migpack-system --create-namespace --wait \
  --set image.repository=docker.io/library/migpack-controller --set image.tag=hw --set image.pullPolicy=Never \
  --set defragAfter=180s --set cooldown=6s --set restart=6s
../../bin/linux-amd64/migpack status -kubeconfig "$KUBECONFIG"
