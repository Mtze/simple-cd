#!/usr/bin/env bash
# Creates the end-to-end environment: a kind cluster running Vault, Keycloak,
# Postgres, a fake GitHub API, simple-cd (installed with its own chart), two
# Helm target agents (installed with Terraform) and a project that comes from
# its own Terraform configuration, next to a local OCI registry
# and a Compose target agent with its own Docker daemon. Safe to run again;
# it rebuilds and redeploys.
#
# Needs docker, kubectl, helm, terraform, openssl and kind ($KIND, default "kind").
set -euo pipefail
cd "$(dirname "$0")/.."

KIND=${KIND:-kind}
CLUSTER=simple-cd-e2e
CTX=kind-$CLUSTER
REGISTRY=kind-registry           # container name; kind-registry:5000 inside the cluster
PUSH=127.0.0.1:5001              # the same registry from the host
TAG=${E2E_TAG:-$(date +%s)}
TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT

k() { kubectl --context "$CTX" "$@"; }
step() { printf '\n==> %s\n' "$*"; }

step "Registry and kind cluster"
if ! docker inspect "$REGISTRY" >/dev/null 2>&1; then
  docker run -d --restart=always --name "$REGISTRY" -p "$PUSH:5000" registry:3.1.2 >/dev/null
fi
if ! "$KIND" get clusters | grep -qx "$CLUSTER"; then
  "$KIND" create cluster --name "$CLUSTER" --config e2e/kind.yaml --wait 2m
fi
docker network connect kind "$REGISTRY" 2>/dev/null || true
# Let containerd pull kind-registry:5000/... over plain http.
for node in $("$KIND" get nodes --name "$CLUSTER"); do
  docker exec "$node" mkdir -p /etc/containerd/certs.d/kind-registry:5000
  printf '[host."http://kind-registry:5000"]\n' |
    docker exec -i "$node" cp /dev/stdin /etc/containerd/certs.d/kind-registry:5000/hosts.toml
done

step "Building images (tag $TAG)"
docker build -q -t "$PUSH/simple-cd:$TAG" -f build/server.Dockerfile .
docker build -q -t "$PUSH/simple-cd-executor:$TAG" -f build/executor.Dockerfile .
docker build -q -t "$PUSH/fake-github:$TAG" e2e/fakegithub
# The application the test deploys: any small long-running image will do.
docker tag "$PUSH/fake-github:$TAG" "$PUSH/e2e/demo:1"
for img in simple-cd:$TAG simple-cd-executor:$TAG fake-github:$TAG e2e/demo:1; do
  docker push -q "$PUSH/$img" >/dev/null
done
helm package e2e/testchart/demo -d "$TMP" >/dev/null
helm push "$TMP/demo-1.0.0.tgz" "oci://$PUSH/e2e/charts" --plain-http

step "Infrastructure"
# Gateway API CRDs, so the API server validates the chart's HTTPRoute. No Gateway controller runs here.
k apply --server-side -f https://github.com/kubernetes-sigs/gateway-api/releases/download/v1.7.0/standard-install.yaml >/dev/null
sed "s/E2E_TAG/$TAG/g" e2e/manifests.yaml | k apply -f -
k -n simple-cd create configmap keycloak-realm --from-file=realm.json=dev/keycloak-realm.json \
  --dry-run=client -o yaml | k apply -f -
for d in postgres vault keycloak fake-github; do
  k -n simple-cd rollout status "deploy/$d" --timeout 5m
done

step "Vault and target agents (Terraform)"
openssl genrsa -out "$TMP/github.pem" 2048 2>/dev/null
token=""
until [ -n "$token" ]; do
  token=$(k -n default get secret e2e-deployer-token -o jsonpath='{.data.token}' | base64 -d)
  [ -n "$token" ] || sleep 1
done
ca=$(k -n default get secret e2e-deployer-token -o jsonpath='{.data.ca\.crt}')
cat >"$TMP/kubeconfig" <<EOF
apiVersion: v1
kind: Config
clusters: [{name: kind, cluster: {server: "https://kubernetes.default.svc", certificate-authority-data: "$ca"}}]
users: [{name: deployer, user: {token: "$token"}}]
contexts: [{name: kind, context: {cluster: kind, user: deployer}}]
current-context: kind
EOF
# Vault checks the agents' service account tokens with the cluster's signing key.
docker exec "$CLUSTER-control-plane" cat /etc/kubernetes/pki/sa.pub >"$TMP/sa.pub"
terraform -chdir=e2e/terraform init -input=false -upgrade >/dev/null
terraform -chdir=e2e/terraform apply -input=false -auto-approve \
  -var image_tag="$TAG" -var sa_pubkey="$(cat "$TMP/sa.pub")" -var push_kubeconfig="$(cat "$TMP/kubeconfig")" -var github_private_key="$(cat "$TMP/github.pem")" \
  -var kubernetes_ca_cert="$(echo "$ca" | base64 -d)"

step "simple-cd"
# The server reads its secrets from Vault (secret/simple-cd/server, written by Terraform above).
helm upgrade --install simple-cd deploy/helm/simple-cd --kube-context "$CTX" -n simple-cd \
  -f e2e/values.yaml --set image.tag="$TAG" --set executor.tag="$TAG" --wait --timeout 5m
for t in e2e-agent e2e-previews; do
  k -n "simple-cd-agent-$t" rollout status deploy/simple-cd-agent --timeout 3m
done

step "A project with its own Terraform configuration"
# Its fragment needs the running server: the module waits for the receipt.
terraform -chdir=e2e/terraform-project init -input=false -upgrade >/dev/null
terraform -chdir=e2e/terraform-project apply -input=false -auto-approve

step "Compose target agent"
# A Docker-in-Docker daemon stands in for the VM, on the kind network so it
# pulls kind-registry:5000 like the cluster does. The agent runs next to it
# as the Ansible role would start it, and reaches simple-cd and Vault through
# the NodePorts of the kind node.
docker rm -f "$CLUSTER-compose" "$CLUSTER-compose-agent" >/dev/null 2>&1 || true
docker run -d --name "$CLUSTER-compose" --network kind --privileged -e DOCKER_TLS_CERTDIR= \
  docker:28-dind --insecure-registry=kind-registry:5000 >/dev/null
terraform -chdir=e2e/terraform output -raw compose_approle >"$TMP/approle"
docker create --name "$CLUSTER-compose-agent" --network kind --user 0:0 \
  -v /opt/simple-cd/e2e-compose \
  -e DOCKER_HOST="tcp://$CLUSTER-compose:2375" \
  -e SIMPLECD_AGENT_SERVER="http://$CLUSTER-control-plane:30080" \
  -e VAULT_ADDR="http://$CLUSTER-control-plane:30083" \
  -e SIMPLECD_AGENT_VAULT_AUTH=approle:simple-cd-approle:/run/approle \
  -e SIMPLECD_AGENT_REGISTRIES=kind-registry:5000/e2e/ \
  -e SIMPLECD_REGISTRY_PLAIN_HTTP=kind-registry:5000 \
  "$PUSH/simple-cd-executor:$TAG" agent >/dev/null
docker cp "$TMP/approle" "$CLUSTER-compose-agent:/run/approle"
docker start "$CLUSTER-compose-agent" >/dev/null

step "Ready"
echo "simple-cd    http://127.0.0.1:18080"
echo "Keycloak     http://127.0.0.1:18081 (as http://keycloak:18081 for the issuer)"
echo "fake GitHub  http://127.0.0.1:18082"
echo "Vault        http://127.0.0.1:18083 (token root)"
echo "Run the test with: make e2e"
