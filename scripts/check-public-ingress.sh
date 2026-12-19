#!/usr/bin/env bash
# Fail if more than one running container claims the public Veriforge
# Traefik router. Duplicate ingress stacks make HTML and hashed bundles
# alternate between builds, stranding clients on the boot fallback.
set -euo pipefail
holders=()
for id in $(docker ps -q); do
  rule=$(docker inspect "$id" --format "{{index .Config.Labels \"traefik.http.routers.veriforge-https.rule\"}}" 2>/dev/null || true)
  if [ -n "$rule" ] && [ "$rule" != "<no value>" ]; then
    holders+=("$(docker inspect "$id" --format "{{.Name}}" | sed "s|^/||")")
  fi
done
if [ "${#holders[@]}" -ne 1 ]; then
  echo "FAIL: ${#holders[@]} containers claim veriforge-https router (expected 1):" >&2
  printf "  %s\n" "${holders[@]}" >&2
  exit 1
fi
echo "OK: single public ingress holder: ${holders[0]}"
