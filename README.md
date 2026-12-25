# workspace-cli

Workspace manager CLI (`ws` binary) for [DevPod](https://devpod.sh/) environments with transparent proxy support.

## Install

### Verified install (recommended)

```bash
curl -fsSL https://raw.githubusercontent.com/rtxnik/workspace-cli/main/scripts/install.sh | sh
```

The installer verifies the SHA-256 of the downloaded archive against the release `checksums.txt`, and the minisign signature over `checksums.txt` against the release signing key embedded in the script. It refuses to install when `minisign` is not installed or the signature is missing, and always when the signature does not verify. To accept checksum-level verification only, which does not protect against a compromised release:

```bash
curl -fsSL https://raw.githubusercontent.com/rtxnik/workspace-cli/main/scripts/install.sh -o install.sh
sh install.sh --allow-unsigned
```

Overrides: `WS_VERSION` installs a specific tag; `PREFIX` sets the install root (default `/usr/local`).

### Manual verification

Every release ships `checksums.txt`, its minisign signature `checksums.txt.minisig`, and a Syft SBOM (`*.sbom.json`) per artifact:

```bash
minisign -Vm checksums.txt -P RWS9SKDBxXVQRL27p1aOVmdoSffl83dqJqKtnwDO6IqEMpdoRf+AMDGL
sha256sum -c --ignore-missing checksums.txt
```

The signing key and reporting policy are published in [SECURITY.md](SECURITY.md).

### From source

```bash
go install github.com/rtxnik/workspace-cli@latest
```

## Usage

### Workspaces

```bash
ws new myproject go          # Create workspace with Go profile
ws new primary go --proxy   # Create with isolated primary egress
ws new home go --proxy-residential # Create with isolated SOCKS5 egress
ws list                      # List all workspaces
ws start myproject           # Start workspace
ws ssh myproject             # SSH into workspace
ws code myproject            # Open in VS Code
ws stop myproject            # Stop workspace
ws delete myproject          # Delete workspace
ws detect .                  # Detect profile for current directory
ws status                    # Show workspace health across all repositories
ws agents-update             # Update the agent layer in every workspace
ws agents-update api web     # Update it in the named workspaces only
```

`ws agents-update` downloads the released update script from the `stable` branch of
[ai-agents-infra](https://github.com/rtxnik/ai-agents-infra) on every run and runs it. It needs
`devpod`, `jq` and a signed-in [`gh`](https://cli.github.com/) that can read that repository.
After a workspace's name the script can stay silent for up to three minutes while it updates that
workspace. `ws agents-update --help` lists the exit codes.

### Profiles

```bash
ws profiles                              # List available profiles
ws profile-create myprofile --image ...  # Create custom profile
ws profile-delete myprofile              # Delete custom profile
```

### Proxy

Protected workspaces use separate internal bridges for the primary
VLESS/Hysteria2 tunnel and residential SOCKS5. Follow the [isolated egress
runbook](docs/isolated-egress.md) for the version pair, private credentials,
installation, recovery and acceptance checks.

```bash
ws proxy check --mode primary
ws proxy up --mode primary
ws proxy up --mode residential
ws proxy status --mode residential
ws proxy logs --mode residential --guard
ws proxy update --mode residential       # Apply private profile edits
ws proxy rebuild --mode primary          # Rebuild the pinned proxy and guard
ws proxy recover --mode residential
```

The [Xray profile tools](docs/proxy-profiles.md) can prepare VLESS/Hysteria2
outbounds offline. Use the private egress profile to apply them to the
isolated primary stack.

#### Hysteria2 URI parameters

```
hysteria2://<auth>@<host>:<port>[,<hop-ranges>]?sni=<host>&pinSHA256=<sha256>&obfs=salamander&obfs-password=<pw>&hopInterval=30&up=50mbps&down=200mbps&congestion=brutal
```

Key parameters:

| Parameter | Notes |
|-----------|-------|
| `pinSHA256` | Leaf cert SHA-256 (hex-colon, bare hex, or base64) for self-signed endpoints; stored and compared as lowercase hex. `allowInsecure`/`insecure` is not supported on xray-core v26.2.6. |
| `<port>,<ranges>` | Port-hopping: e.g. `443,5000-6000`. Requires `hopInterval` (default 30 s, min 5). |
| `congestion` | `reno` \| `bbr` \| `brutal` \| `force-brutal` |

### Scripts and CI

`ws` asks a question only when stdin and stderr are both terminals. Without them — in a script, a CI job, a pipe — a command that would ask exits 1 instead, and prints the command to run with what skips the question:

| Command | Without a terminal, pass |
|---------|--------------------------|
| `ws delete`, `ws profile-delete`, `ws proxy profile rm` | `--force` |
| `ws proxy down`, `rebuild`, `restart`, `recreate`, `update`, `recover` (they ask only while workspaces are connected) | `--force` |
| `ws ssh`, `ws code` | a workspace name |

`ws profile-create` skips its wizard without a terminal and creates the profile from its flags.

At a terminal, answering no prints `Aborted` and exits 0. Ctrl-C at a question ends `ws` by SIGINT (a shell reports 130), and SIGTERM and SIGHUP end it by their signals; after a hang-up the terminal's settings are restored. Under `TERM=dumb` — a screen reader, an editor's shell buffer — questions stay interactive, drawn as plain lines on stderr, and Ctrl-D cancels a question rather than taking its default.

## Configuration

Environment variables (with defaults):

| Variable | Default | Description |
|----------|---------|-------------|
| `WORKSPACES_DIR` | `~/workspaces` | Workspace root directory |
| `PROFILES_DIR` | `~/.config/workspaces/profiles` | Profile definitions |
| `SHARED_DIR` | `~/.config/workspaces/shared` | Shared scripts |
| `XRAY_CONFIG` | `~/.config/xray/config.json` | Active-profile symlink target |
| `XRAY_PROFILES_DIR` | `~/.config/xray/profiles` | Profile storage directory |
| `WS_EGRESS_DIR` | `~/.config/ws/egress` | Private isolated proxy profiles and snapshots |
| `WS_DOCKER_DESKTOP_SSH_AGENT` | `0` | Set to `1` to request the stable Desktop socket on macOS |

## Build

```bash
make build                   # Build binary
make test                    # Run tests
make vet                     # Static analysis
make lint                    # golangci-lint
make install                 # Install to GOPATH/bin
make test-e2e                # Docker e2e harness (requires Docker + a live primary profile)
make test-golden-xray        # Golden xray-config validation suite
make test-integration-proxy  # Profile-lifecycle integration suite
make pin-recipe              # Re-pin the known-good proxy recipe
```

## License

MIT
