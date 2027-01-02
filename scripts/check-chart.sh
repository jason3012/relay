#!/usr/bin/env bash
# Checks the limit for slow endpoints that the chart works out or refuses.
set -euo pipefail
cd "$(dirname "$0")/.."

gives() { # the limit, then Helm's arguments
  local want=$1 got
  shift
  got=$(helm template charts/relay "$@" | grep -A1 RELAY_SLOW_LIMIT | grep -o '"[0-9]*"' | tr -d '"' | sort -u | xargs)
  [[ $got == "$want" ]] || { echo "slowLimit with '$*' is '$got', want $want everywhere"; exit 1; }
}
refuses() {
  if helm template charts/relay "$@" > /dev/null 2>&1; then echo "the chart accepted $*"; exit 1; fi
}

gives 100
gives 400 --set worker.minReplicas=4
gives 499 --set worker.minReplicas=8 # below half of the queue
gives 100 --set worker.minReplicas=0
gives 1 --set worker.concurrency=1
gives 30 --set slowLimit=30
refuses --set slowLimit=101
refuses --set slowLimit=0
echo "the chart's limit for slow endpoints is right"
