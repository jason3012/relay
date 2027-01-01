#!/bin/bash
# Helm refuses every change after one that was killed halfway. Going back to the
# version before it clears that. Does nothing when no change is stuck.
set -euo pipefail
status=$(helm status relay --output json 2>/dev/null | jq -r .info.status || true)
if [[ $status == pending-upgrade || $status == pending-rollback ]]; then
  echo "recovering from a change that was cut off"
  helm rollback relay --wait --timeout 3m >/dev/null
fi
