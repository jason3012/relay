#!/bin/bash
# Builds Relay and runs it on a local cluster. Safe to run again after changes.
# Extra arguments go to helm, such as --set clockSpeed=60.
set -euo pipefail
cd "$(dirname "$0")/.."

# Its own file, so your usual kubectl settings stay as they are.
export KUBECONFIG="$PWD/.kube/config"
mkdir -p .kube

if ! kind get clusters 2>/dev/null | grep -qx relay; then
  kind create cluster --config deploy/local/kind.yaml --wait 120s
fi
# The cluster may be stopped, for example after the computer restarted.
docker start relay-control-plane >/dev/null
kind export kubeconfig --name relay --quiet
for _ in $(seq 60); do
  kubectl get --raw /readyz >/dev/null 2>&1 && break
  sleep 2
done

docker build --quiet --tag relay:dev .
kind load docker-image relay:dev --name relay

if ! helm status keda --namespace keda >/dev/null 2>&1; then
  helm install keda keda --repo https://kedacore.github.io/charts --version 2.21.2 \
    --namespace keda --create-namespace --wait --timeout 5m
fi

kubectl create configmap grafana-dashboard --from-file=relay.json=deploy/local/dashboard.json \
  --dry-run=client --output=yaml | kubectl apply --filename -
for file in secrets postgres sqs monitoring; do
  kubectl apply --filename "deploy/local/$file.yaml"
done
kubectl rollout status statefulset/postgres --timeout 5m
kubectl rollout status deployment/sqs --timeout 5m

scripts/unstick.sh
# The image name never changes, so the build's ID is what restarts the pods.
helm upgrade --install relay charts/relay --set api.nodePort=30080 \
  --set-string imageID="$(docker image inspect relay:dev --format '{{.Id}}')" \
  --wait --timeout 5m "$@"
sed "s/IMAGE_ID/$(docker image inspect relay:dev --format '{{.Id}}')/" deploy/local/demo.yaml | kubectl apply --filename -
kubectl rollout status deployment/demo --timeout 5m
kubectl rollout status deployment/grafana --timeout 5m

echo
echo "API:       http://localhost:18080 (key: local-development-key)"
echo "Dashboard: http://localhost:13000"
echo "kubectl:   KUBECONFIG=$KUBECONFIG"
