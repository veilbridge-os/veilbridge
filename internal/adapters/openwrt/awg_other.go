//go:build !linux

package openwrt

import (
	"context"
	"github.com/veilbridge-os/veilbridge/internal/vpn"
)

func CleanupModules() error { return nil }
func tryModule(context.Context, vpn.NodeConfig, string) (vpn.Engine, string, error) {
	return nil, "module", nil
}

func moduleCapability(context.Context, bool) string { return "module" }
