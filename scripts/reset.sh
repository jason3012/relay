#!/bin/bash
# Puts Relay back to the chart's own settings, which are the safe ones: real
# waits, and no private addresses. The demo and the checks run this at the end.
set -euo pipefail
cd "$(dirname "$0")/.."
export KUBECONFIG="$PWD/.kube/config"
scripts/unstick.sh
image=$(helm get values relay --output json | jq -r .imageID)
helm upgrade relay charts/relay --reset-values --set api.nodePort=30080 \
  --set-string imageID="$image" --wait --timeout 3m >/dev/null
