# Isolated DevPod egress

`ws new NAME PROFILE` uses the ordinary DevPod network. Add `--proxy` for the
primary Xray tunnel or `--proxy-residential` for a SOCKS5 upstream. Either
protected mode gives the workspace one internal IPv4 bridge with no host
gateway and no IPv6. Its only internet route is through the matching proxy.

| Mode | Client network and gateway | Uplink | Services |
| --- | --- | --- | --- |
| `primary` | `ws-proxy`, `172.28.0.2`, `br-ws-isolated` | `ws-egress` | `dev-proxy`, `dev-network-guard` |
| `residential` | `ws-residential`, `172.30.0.2`, `br-ws-resid` | `ws-residential-egress` | `dev-proxy-residential`, `dev-network-guard-residential` |

New client networks allocate dynamic workspace addresses from the upper half
of their subnet. This leaves the static proxy address outside Docker's
dynamic allocation during revision swaps. Existing matching networks
without this pool can be retained. Avoid starting workspaces on those
networks during a proxy replacement.

The primary guard owns the first host firewall hooks. The residential guard
needs those hooks and installs its own second hooks. Residential-only setup
creates the primary client bridge and guard. Primary upstream credentials
are required only when starting the primary proxy. Keep the primary guard
running while either stack uses it.

Docker's internal bridge, the proxy's disabled forwarding and its pinned
uplink rules provide isolation during startup, updates, and upstream loss.
The guards program routes, block Docker DNS, publish current target IDs and
maintain a block in `/etc/hosts`. They look for running DevPods with both
DevPod labels and exactly one network attachment. Clients with their own
resolver may ignore the managed host names. The proxy opens client ingress
after the guard and the expected public exit both pass. Observer timeouts
leave the current state alone. A confirmed wrong exit closes client ingress
while Xray remains available for recovery.

Use a rootful Linux Docker Engine with API 1.48 or later, Docker's iptables
backend and TPROXY support. Docker Desktop on macOS is supported by the
same Linux engine contract. The commands use a local Unix endpoint from the
Docker CLI context or `DOCKER_HOST` and the local DevPod `docker` provider.
The engine must expose its own socket at `/var/run/docker.sock` for the
guards and be able to bind the private config directory. Run setup on the
Docker host or from macOS with Docker Desktop file sharing. The guards need
host PID access and the engine socket. The workspace receives neither.
Docker administrators and workloads with arbitrary host privileges are
outside this isolation contract.

## Install from Git

1. Publish the matching `rtxnik/dotfiles` files to the default branch that
   `chezmoi init --apply` fetches. They include `dot_zshenv`, the executable
   selector, the profile JSON files, the shared bootstrap/readiness scripts
   and all four image targets under `dot_config/workspaces/profiles/proxy`.
2. Publish a signed `workspace-cli` release containing `egress.lock` with
   the SHA-256 hashes of those proxy assets. Keep the CLI and dotfiles at the
   tested pair. The old `recipe.lock` is the separate pinned datapath CI
   fixture.
3. On a fresh machine, install the asset files with chezmoi or use the
   matching Git checkout directly. Set `PROFILES_DIR` to the checkout's
   `dot_config/workspaces/profiles` and `SHARED_DIR` to
   `dot_config/workspaces/shared` for the direct checkout path. Install the
   [verified ws release](../README.md#verified-install-recommended) with
   `WS_VERSION` set to the chosen published tag. For a source install,
   check out the matching CLI commit and run `make build`, then install
   `./ws` to a directory on `PATH`. Check `ws --version` and record both
   checkout SHAs with `git rev-parse HEAD`.
4. Create the selected private upstream profile. Run `ws proxy check --mode
   MODE` to check the asset pin, local engine, config permissions and existing
   resource contracts. Resolve a network or service conflict as a separate
   migration. The CLI keeps existing networks and refuses incompatible
   names.
5. Run `ws proxy up --mode MODE`. It builds any missing images from the pinned
   Git assets and verifies the stack. Repeat the same command to reconcile it.
   Use `ws proxy status --mode MODE` and `ws proxy doctor --mode MODE` to inspect
   it. Proxy/guard health is a service check. Once a DevPod is running,
   `ws proxy test --mode MODE --workspace CONTAINER` checks its route,
   DNS lookup, IPv6 default route and public exit. The argument is an exact
   Docker name, container ID or `dev.containers.id` label. Without it the
   command picks an eligible DevPod on the selected network.

```sh
ws proxy check --mode primary
ws proxy up --mode primary
ws proxy check --mode residential
ws proxy up --mode residential

ws new ordinary go
ws new primary-smoke go --proxy
ws new residential-smoke go --proxy-residential
ws start primary-smoke
ws start residential-smoke
```

For the stable macOS SSH agent bind, run
`WS_DOCKER_DESKTOP_SSH_AGENT=1 ws new NAME PROFILE [--proxy|--proxy-residential]`.
`ws` checks the selected Unix endpoint reports Docker Desktop before adding
the mount. Set the option only for Docker Desktop on macOS. The default
leaves SSH forwarding and mounts to DevPod. The selected mount is recorded
in the generated JSON and checked again at start. Inside the container
`ssh-add -l` checks identities. A successful listing does not establish that
the agent can sign.

## Private upstream profiles

Create `~/.config/ws/egress` (or `WS_EGRESS_DIR`) owned by your user with
mode `0700`. Save `primary.json` and/or `residential.json` in it with
mode `0600`. Use a private editor or your secrets store. Keep these files
and their local backup outside Git. Pass upstream credentials as file
contents only.

Both files use the same envelope. Supply an actual public upstream IPv4
and the independently verified public exit IPv4. The primary `outbound`
is the single VLESS or Hysteria2 tunnel object from Xray. Other Xray
inbounds, outbounds and routing are generated by the image. Use a fixed
VLESS TCP transport or fixed-port Hysteria2 UDP transport. A VLESS or
Hysteria2 service with a DNS name needs the IP pin and its protocol's TLS
name. Port hopping and TLS bypass are incompatible with the uplink rules.

```json
{
  "endpointIPv4": "<pinned-upstream-ipv4>",
  "exitIPv4": "<expected-exit-ipv4>",
  "outbound": {
    "protocol": "vless",
    "settings": {
      "vnext": [{
        "address": "<server-name-or-pinned-ipv4>",
        "port": 443,
        "users": [{"id": "<operator-supplied-id>", "encryption": "none"}]
      }]
    },
    "streamSettings": {
      "network": "tcp",
      "security": "tls",
      "tlsSettings": {"serverName": "<tls-name>"}
    }
  }
}
```

Residential adds the pinned public UDP ASSOCIATE relay IPv4. The relay port
can vary. The TCP upstream and UDP relay may be different IPs.

```json
{
  "endpointIPv4": "<pinned-upstream-ipv4>",
  "exitIPv4": "<expected-exit-ipv4>",
  "udpRelayIPv4": "<pinned-relay-ipv4>",
  "outbound": {
    "protocol": "socks",
    "settings": {
      "address": "<same-pinned-upstream-ipv4>",
      "port": 1080,
      "user": "<operator-supplied-user>",
      "pass": "<operator-supplied-password>"
    }
  }
}
```

`ws` checks the envelope, permissions and pins before acting. It creates a
private, read-only runtime snapshot containing both source credentials and
policy. A disposable container with no network validates the generated Xray
config before the gateway changes. The gateway validates it again before
opening ingress. Active and rollback containers use separate
snapshots. Docker reads the snapshot by bind mount. Build contexts contain
only the pinned public assets. Keep snapshots while their containers use
them. If you clean up retired snapshots, first verify that no running,
stopped or rollback container mounts the path.

Residential intercepts TCP and UDP port 53. A/AAAA use the built-in
`tcp://1.1.1.1` resolver with fallback disabled. Other questions use the DNS
outbound with its TCP connection explicitly proxied through SOCKS5.
Application UDP outside DNS uses the pinned SOCKS UDP relay. Xray builds
A/AAAA replies itself. Test application-specific DNSSEC, EDNS and CNAME
wire behavior before relying on it.

## Update and recovery

- Edit one private profile and run `ws proxy update --mode MODE`. This
  regenerates config and policy together. It leaves Xray's version at the
  running version and updates the proxy without recreating any DevPod.
  Pass an explicit version such as `ws proxy update v26.2.6 --mode MODE`
  to change Xray. On a fresh stack the recipe supplies the default.
- `ws proxy restart --mode MODE` restarts the existing proxy and its
  immutable snapshot. `ws proxy rebuild --mode MODE` rebuilds the selected
  proxy and guard from the installed assets before applying them. A residential rebuild also updates an outdated primary
  guard without requiring a primary upstream profile.
- The proxy replacement keeps the same client and uplink networks and
  static gateway. Expect a short outage while the new proxy verifies its
  exit. An unhealthy candidate is removed and the compatible previous
  proxy is restored and rechecked, when available. The failed update
  returns a nonzero status even after a successful rollback.
- `ws proxy recover --mode MODE` reconciles the stack, restarts the selected
  guard and handles an interrupted proxy replacement. Residential recovery
  also repairs an unhealthy or outdated primary guard. It can bring a
  missing stack back from the pinned assets and private profile. If
  recovery reports a conflict, inspect it before acting. Never remove an
  occupied network to make the command pass.
- `ws proxy logs --mode MODE` and `ws proxy logs --mode MODE --guard` are
  scoped to the selected services. For a residential anchor error also use
  `ws proxy logs --mode primary --guard`. A reported healthy guard does not
  prove that an individual target has been configured.

### Targeted setup diagnosis

`ws new`, `ws start`, `ws restart` and `ws code` run a read-only preflight
for protected projects. The generated `onCreate`, `updateContent`, and
`postCreate` hooks wait up to 60 seconds for a single default route through
the selected proxy, a single resolver at `1.1.1.1`, and a DNS lookup.
Workspace image pulls, build features and host-side `initializeCommand`
run before a protected container can use this route. User
`postStartCommand` keeps its own scheduling. Each attach checks the shared
setup marker before running project post-attach commands.

For an existing failed DevPod, read its first-start logs. In its project
directory inside that container check:

```sh
ip -4 route show default
awk '$1 == "nameserver"' /etc/resolv.conf
bash .devcontainer/network-ready.sh residential   # or primary
bash .devcontainer/post-create.sh --check
getent passwd "$(id -un)" | cut -d: -f7
test -r "$HOME/.zshenv" && test -x "$HOME/.local/bin/devpod-ssh-agent"
```

DevPod v0.6.15 can write the post-create marker before running the hook.
Repeating `ws start` may skip a failed hook. The generated attach check
reports incomplete shared setup. If network health prevents `ws ssh`,
use Docker exec in the already running target container as its remote user
to read the local setup state. If the logs and `--check`
confirm this particular setup failed, fix the asset or network prerequisite,
run the readiness command above for its mode, then rerun
`bash .devcontainer/post-create.sh` in that workspace as its remote user.
Use the matching `.devcontainer` files from a newly generated project when
the old copy still has the failing download path. Review and rerun any
failed project-specific hook separately. The shared script does not clear
DevPod lifecycle markers. Stop if either the rerun or `--check` fails.

| Existing project state | What changes |
| --- | --- |
| New project generated from the ready assets | Gets the new files and the requested network / Desktop mount. |
| New container using an older `.devcontainer` | Review and migrate its saved JSON and scripts before running it. The new CLI refuses older protected templates. |
| Running container with the Desktop mount | The selector can be installed and used by a new Zsh process without recreating the container. Scope any repair to that target. |
| Running container without the Desktop mount | Forwarding can still work. Adding a bind normally requires deliberate recreation of that one container. |
| Running container on an old non-isolated bridge | Plan a migration. Do not move it to a different network or remove its old bridge as a side effect of updating ws. |

## Mac change window and rollback

1. Validate the release pair in an expendable Linux Docker host or VM before
   changing the Mac. On the Mac preflight, record the selected Docker
   context/endpoint, Engine API, active network IDs, proxy/guard container
   names and image IDs, and the active `ws` version. Examine only these
   specific fields. Compare bridge contracts to the table and confirm
   Docker Desktop can bind the private profile directory. These commands
   show the endpoint and Engine API without dumping the environment:

   ```sh
   docker context show
   docker context inspect --format '{{.Endpoints.docker.Host}}'
   docker version --format '{{.Server.APIVersion}}'
   docker network inspect --format '{{.Name}} {{.Id}} {{.Internal}} {{.EnableIPv6}}' ws-proxy ws-residential
   ```

   An explicit `DOCKER_HOST` takes precedence over the saved context when
   `DOCKER_CONTEXT` is unset. Resolve any discrepancy before applying changes.
2. Back up the current `ws` binary, the previous dotfiles revision, the
   bridge plist and the old proxy/guard recipes and private configs as
   private files. Leave the existing upstream credentials in their secrets
   store. Do not overwrite the socket files or modify private keys.
3. Pick a maintenance window for each proxy. If the engine already has the
   isolated bridges but the service names belong to a historical deployment,
   arrange an operator-led cutover of those exact proxy/guard services.
   Preserve the network IDs and static gateway. Take the old proxy offline
   before replacing its guard. Bring up the primary guard first, including a
   residential-only deployment. An ordinary bridge with connected projects
   requires a separate network migration. During any cutover keep affected
   projects disconnected or on a verified isolated bridge, with no fallback
   route. An update within the managed contract uses `ws proxy update` or
   `rebuild` above without this migration.
4. Stage the matching assets and verified `ws`. Install the bridge plist
   separately, from a logged-in GUI session, and reload that LaunchAgent.
   Start a fresh Orca session and a new test workspace. Check the mounted
   socket, GPG priority, the missing-YubiKey case and forwarding. Check
   availability with `ssh-add -l` as the workspace's remote user. Check
   stable socket permissions in that user context before migrating more
   profiles. If the socket is inaccessible, a working forwarded agent is
   still eligible and the selector leaves the socket permissions alone.
   Schedule a separate signing or SSH
   authentication test if required.
5. If a proxy cutover fails, keep clients on the isolated network and use
   `ws proxy recover`. Restore the previous **isolated** image/config if
   the managed rollback cannot restore it. Leave a failing stack offline
   if only a non-isolated recipe is available. Restore the previous
   `ws` binary and bridge plist separately if their rollout fails. A reverted
   binary does not turn the existing protected workspace into a plain one.

## Acceptance on a separate Docker host

Use an ephemeral VM or a separate disposable Docker host with its own kernel.
Confirm the selected endpoint and socket before running any checks. Use
test-only upstreams and credentials. Run clean install, both modes together,
residential-only install, a plain workspace and first startup with real
downloads. After removing only a test DevPod, check the new ID appears.
Repeat up, restart the test daemon and the four services, update an upstream,
change Xray versions, interrupt a replacement and recover.

For each protected workspace, verify one network, one default route, one
resolver, expected exit, and preserved local names. Probe direct IPv4/IPv6,
the bridge gateway and Docker DNS from the workspace. Stop the test proxy
and independently stop its upstream. Assert both loss of connectivity and
absence of direct packets with capture on the test VM's external interface.
Use cache-busting DNS names. Repeat after recovery. For residential, probe
A, AAAA, TXT, HTTPS and both an existing and a missing SRV record in
parallel, over client TCP and UDP. Check that only the pinned TCP upstream
carries DNS and test ordinary SOCKS UDP separately. Verify guard anchor
conflicts on this disposable host only.
