#!/usr/bin/env bash
# Removes the end-to-end cluster, the Compose target agent and the local registry.
set -euo pipefail
docker rm -f simple-cd-e2e-compose-agent simple-cd-e2e-compose >/dev/null 2>&1 || true
"${KIND:-kind}" delete cluster --name simple-cd-e2e
docker rm -f kind-registry >/dev/null 2>&1 || true
