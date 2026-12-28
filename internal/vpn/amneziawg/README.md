# internal/vpn/amneziawg

AmneziaWG VPN engine (amneziawg-go/v3 v3.1.20261221, MIT). The default and only engine in v0.1.

Two implementations of the `vpn.Engine` interface live here: `kernelEngine` (the
product path — a real `awg0` or `vbawg1` interface, so nftables can forward the whole LAN
through it; needs root and `kmod-tun`) and `netstackEngine` (userspace via the
vendored `internal/awgnetstack`, no root and no kernel TUN, the fallback for
devices without `kmod-tun` and the harness used by `cmd/p4smoke`).

Neither needs `kmod-amneziawg`: the AmneziaWG protocol runs in-process via
amneziawg-go, and the kernel only provides the TUN device. The adapter picks the
engine; the TUN type is an adapter detail. See the architecture notes in
CONTRIBUTING.md

Files:
- `parse.go` — AmneziaWG `.conf` parser → `core.Node` + `config.NodeSecret`
  (keeps Jc/Jmin/Jmax/S1-S4/H1-H4 obfuscation that Keenetic's UI hides);
  `ToNodeConfig` bridges a stored secret to `vpn.NodeConfig`.
- `kernel.go` — `kernelEngine`: creates the candidate TUN interface, configures
  it over UAPI; `Dialer()` is nil because the kernel routes the traffic.
- `netstack.go` — `netstackEngine`: `CreateNetTUN` → `device.NewDevice` →
  `IpcSet`; renders the UAPI config (base64 keys → hex), parses stats from
  `IpcGet`. `Dialer()` returns the netstack `*Net` (egress through the tunnel).
- `helpers.go` — endpoint resolution + time seam.

Manual activation waits up to 30 seconds for a fresh handshake. A one-off
keepalive starts the exchange without requiring DNS or periodic keepalives.
A matching in-tunnel DNS reply or an ordinary incoming IP packet confirms
data transfer. Handshake bytes and keepalives do not count as data.
DNS failures are warnings. Recovery installs the saved route immediately
and lets the device retry handshakes. A second session using the same
normalized client identity requires an explicit disconnect first.

The kernel engine starts with an isolated netstack, then hands the same
device to the kernel TUN. The manager replaces routes without flushing
the live table and saves the choice before retiring the old interface.
Both interface names must be covered by the packaged firewall.

Run `go test -count=1 ./internal/vpn/... ./internal/adapters/openwrt` for
loopback traffic, handoff, failure and simulated restart coverage.
Run `python3 scripts/awg-upgrade.py` from the repository root to verify
traffic on the historical build and recovery by the working checkout
using only synthetic loopback peers. The original Git commit and both
versions of the Go dependencies must be available locally for offline use.

## Automatic Go memory limit

On OpenWrt, the first AmneziaWG Go engine start sets a soft process-wide
Go memory limit based on MemTotal. This does not cap RSS.

| MemTotal (KiB) | Go memory limit |
| --- | --- |
| 196608–229375 | 64 MiB |
| 229376–262144 | 96 MiB |

The 96 MiB setting was chosen from tests on a Cudy router. Neither the
lower range nor the 224 MiB split has been tested on physical hardware.

The first start checks /etc/openwrt_release and /proc/meminfo once.
MemAvailable and the number of saved profiles do not affect the decision.
The policy applies across CPU architectures. It skips unreadable or missing
data and other memory sizes, including multi-GiB mini PCs. No value has been
validated for 128 MiB routers.

The Go kernel TUN and netstack paths share the count. A candidate counts
before TUN allocation and throughout its handshake. The native kernel
module never counts or triggers the policy on its own. The limit stays
in effect after a failed start, cancellation or shutdown, even with no
Go engines left. Two or more concurrent Go engines temporarily release
the automatic limit. Returning to one restores it. Explicit GOMEMLIMIT
(including off or an empty value) and existing finite runtime limits
take precedence.
