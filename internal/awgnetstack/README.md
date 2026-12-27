# internal/awgnetstack

Vendored from amneziawg-go/v3 v3.1.20261221 (MIT), tun/netstack/tun.go.
Besides the package name we adapt the address in CreateNetTUN to the
netip.Prefix type required by our gVisor pin. Compare to upstream on updates.
