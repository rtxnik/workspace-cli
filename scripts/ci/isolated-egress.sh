#!/usr/bin/env bash
# Run on a disposable Linux Engine. The job owns its networks and containers.
set -euo pipefail

[[ ${GITHUB_ACTIONS:-} == true && ${RUNNER_ENVIRONMENT:-} == github-hosted ]]
export DOCKER_HOST=unix:///var/run/docker.sock
unset DOCKER_CONTEXT DOCKER_API_VERSION
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
export PROFILES_DIR="$work/profiles" SHARED_DIR="$work/shared"
export WS_EGRESS_DIR="$work/egress" WORKSPACES_DIR="$work/workspaces"
mkdir -p "$PROFILES_DIR/smoke" "$SHARED_DIR" "$work/image"
install -d -m 700 "$WS_EGRESS_DIR"
ln -s "$PWD/_egress_recipe/dot_config/workspaces/profiles/proxy" "$PROFILES_DIR/proxy"
printf '{}\n' > "$PROFILES_DIR/smoke/devcontainer.json"
printf 'FROM scratch\n' > "$PROFILES_DIR/smoke/Dockerfile"
touch "$SHARED_DIR/network-ready.sh"

# Run the pinned guards and real proxy configuration validators. Stand in for
# the live tunnel after validation so CI never needs operator credentials.
digest=$(jq -jr '.files | to_entries | sort_by(.key) | map(.key+"="+.value) | join("\n")' internal/proxyrecipe/egress.lock | sha256sum | cut -d' ' -f1)
cat > "$work/image/Dockerfile" <<'DOCKER'
ARG BASE
FROM ${BASE}
COPY --chmod=0755 service.sh /ci-service.sh
ENTRYPOINT ["/ci-service.sh"]
HEALTHCHECK --interval=1s --timeout=3s CMD ["/bin/true"]
DOCKER
cat > "$work/image/service.sh" <<'SERVICE'
#!/bin/sh
if [ "$1" = --validate ]; then exec /entrypoint.sh --validate; fi
iptables -w 2 -S WS_GUARD_CLIENTS >/dev/null 2>&1 || iptables -w 2 -N WS_GUARD_CLIENTS
exec sleep infinity
SERVICE
for mode in residential primary; do
    docker build -q --target "$mode" -t "ws-ci-$mode" "$PROFILES_DIR/proxy"
    docker build -q --build-arg "BASE=ws-ci-$mode" --label ws.egress.contract=1 \
        --label "ws.egress.recipe=$digest" -t "ws-egress/$mode:1-${digest:0:16}" "$work/image"
done
umask 077
cat > "$WS_EGRESS_DIR/primary.json" <<'JSON'
{"endpointIPv4":"1.1.1.1","exitIPv4":"1.1.1.1","outbound":{"protocol":"vless","settings":{"vnext":[{"address":"1.1.1.1","port":443,"users":[{"id":"00000000-0000-4000-8000-000000000001","encryption":"none"}]}]},"streamSettings":{"network":"tcp","security":"tls","tlsSettings":{"serverName":"example.com"}}}}
JSON
cat > "$WS_EGRESS_DIR/residential.json" <<'JSON'
{"endpointIPv4":"1.1.1.1","exitIPv4":"1.1.1.1","udpRelayIPv4":"1.1.1.1","outbound":{"protocol":"socks","settings":{"address":"1.1.1.1","port":1080,"user":"fixture","pass":"fixture"}}}
JSON

go build -o "$work/ws" .
for mode in residential primary; do
    proxy=dev-proxy; network=ws-proxy; flag=--proxy
    if [[ $mode == residential ]]; then
        proxy=dev-proxy-residential; network=ws-residential; flag=--proxy-residential
    fi
    "$work/ws" proxy up --mode "$mode"
    id=$(docker inspect -f '{{.Id}}' "$proxy")
    "$work/ws" proxy up --mode "$mode"
    [[ $(docker inspect -f '{{.Id}}' "$proxy") == "$id" ]]
    "$work/ws" proxy doctor --mode "$mode"
    "$work/ws" new "smoke-$mode" smoke "$flag"
    mapfile -t args < <(jq -r '.runArgs[]' "$WORKSPACES_DIR/smoke-$mode/.devcontainer/devcontainer.json")
    client=$(docker run -d "${args[@]}" --label "dev.containers.id=smoke-$mode" --label devpod.user=ci \
        --entrypoint sleep "ws-ci-$mode" infinity)
    docker inspect "$client" | jq -e --arg net "$network" '.[0].NetworkSettings.Networks | keys == [$net]'

    gateway=$(docker inspect "$proxy" | jq -er --arg net "$network" '.[0].NetworkSettings.Networks[$net].IPAddress')
    # Guard discovery is asynchronous. Verify its route and resolver inside the client.
    deadline=$((SECONDS + 60))
    until docker exec "$client" ip route show default | grep -F "via $gateway " &&
        [[ $(docker exec "$client" cat /etc/resolv.conf) == "nameserver 1.1.1.1" ]]; do
        ((SECONDS < deadline)) || { echo "Guard did not configure $client" >&2; exit 1; }
        sleep 1
    done

    # Leave a never-started replacement beside its stopped rollback container.
    docker inspect "$proxy" | jq '.[0] | .Config + {HostConfig, NetworkingConfig: {
        EndpointsConfig: (.NetworkSettings.Networks | map_values({IPAMConfig, GwPriority}))}}' > "$work/candidate"
    docker stop -t 1 "$proxy"
    docker rename "$proxy" "$proxy-rollback"
    docker network disconnect "$network" "$proxy-rollback"
    curl --fail-with-body --unix-socket /var/run/docker.sock -H 'Content-Type: application/json' \
        --data-binary "@$work/candidate" "http://localhost/v1.48/containers/create?name=$proxy"
    "$work/ws" proxy recover --mode "$mode" --force
    [[ $(docker inspect -f '{{.Id}}' "$proxy") == "$id" ]]
    "$work/ws" proxy doctor --mode "$mode"
done
