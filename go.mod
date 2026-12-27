module github.com/veilbridge-os/veilbridge

go 1.27.5

// Keep the tested gVisor pin. The vendored netstack adapts the upstream
// address type to netip.Prefix (internal/awgnetstack).
// See docs/embedding-notes.md.
//
//	github.com/amnezia-vpn/amneziawg-go/v3 v3.1.20261221
//	github.com/xtls/xray-core           v1.260327.0 (v0.3 — not yet imported)
//	gvisor.dev/gvisor                   go-branch ~2026-12 (forced; vendored patch)
//
// API layer — code-first OpenAPI 3.1 (DESIGN D-8). Swagger UI / spec endpoints are
// dev-only (DESIGN D-9). See internal/api.
//
//	github.com/danielgtaylor/huma/v2    v2.x

require (
	github.com/amnezia-vpn/amneziawg-go/v3 v3.1.20261221
	github.com/danielgtaylor/huma/v2 v2.41.0
	github.com/golang-jwt/jwt/v5 v5.4.0
	golang.org/x/crypto v0.61.0
	golang.org/x/net v0.65.0
	golang.org/x/sys v0.51.0
	gvisor.dev/gvisor v0.0.0-20261212044736-be2bd80cceb2
)

require (
	github.com/google/btree v1.1.3 // indirect
	golang.org/x/exp v0.0.0-20250711185948-6ae5c78190dc // indirect
	golang.org/x/time v0.16.0 // indirect
	golang.zx2c4.com/wintun v0.0.0-20230126152724-0fa3db229ce2 // indirect
)
