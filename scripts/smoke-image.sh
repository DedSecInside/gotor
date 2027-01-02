#!/usr/bin/env bash
# Checks that a GoTor image runs as non-root and answers its probes.
set -euo pipefail

image="${1:?usage: smoke-image.sh IMAGE}"

user="$(docker image inspect --format '{{.Config.User}}' "$image")"
case "$user" in
  "" | root | root:* | 0 | 0:*)
    echo "image runs as root (user: '${user}')" >&2
    exit 1
    ;;
esac

container="$(docker run --detach --read-only --cap-drop ALL \
  --env GOTOR_API_TOKEN=smoke-test-token-0123456789abcdef0123456789abcdef \
  --publish 127.0.0.1::8081 "$image")"
trap 'docker rm --force "$container" >/dev/null' EXIT

address="$(docker port "$container" 8081/tcp || true)"
for probe in _healthz _readyz; do
  if ! curl --fail --silent --show-error --max-time 5 \
    --retry 10 --retry-delay 1 --retry-all-errors \
    "http://${address}/${probe}"; then
    docker logs "$container" >&2
    exit 1
  fi
done
echo "image ${image} runs as ${user} and is ready"
