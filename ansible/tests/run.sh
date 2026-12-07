#!/usr/bin/env bash
# Runs the compose_agent role twice against this machine and checks that the second run changes nothing.
# Needs ansible-core and a Docker daemon the current user can reach.
set -euo pipefail

here="$(cd "$(dirname "$0")/.." && pwd)"
work="$(mktemp -d)"
container=simple-cd-agent-ansible-test

cleanup() {
  docker rm --force "$container" >/dev/null 2>&1 || true
  rm -rf "$work"
}
trap cleanup EXIT

mkdir -p "$work/ansible_collections/mtze"
ln -s "$here" "$work/ansible_collections/mtze/simple_cd"
echo '{"auths":{}}' > "$work/docker-config.json"
echo 'not a real CA' > "$work/ca.pem"

export ANSIBLE_COLLECTIONS_PATH="$work"
args=(-i localhost, -e "simple_cd_test_dir=$work" -e "simple_cd_approle_owner=$(id -un)" "$here/tests/test.yml")

play() {
  ansible-playbook "${args[@]}" "$@" | tee "$work/out"
  recap="$(grep -E '^localhost +:' "$work/out")"
}

echo "--- first run"
play
echo "--- second run: nothing may change"
play
[[ "$recap" == *" changed=0 "* ]] || { echo "FAIL: the second run changed something"; exit 1; }
echo "--- third run: a new secret-id replaces the container"
play -e simple_cd_secret_id=rotated-secret-id -e simple_cd_test_secret_id=rotated-secret-id
[[ "$recap" != *" changed=0 "* ]] || { echo "FAIL: a new secret-id did not replace the container"; exit 1; }
echo "PASS"
