package amneziawg

import (
	"context"
	"errors"
	"github.com/veilbridge-os/veilbridge/internal/vpn"
	"net"
	"testing"
	"time"
)

type deadDNS struct {
	net.Conn
	step string
}

func (d deadDNS) DialContext(context.Context, string, string) (net.Conn, error) {
	if d.step == "dial" {
		return nil, errors.New("dial")
	}
	return d, nil
}
func (d deadDNS) Close() error { return nil }
func (d deadDNS) SetDeadline(time.Time) error {
	if d.step == "deadline" {
		return errors.New("deadline")
	}
	return nil
}
func (d deadDNS) Write(p []byte) (int, error) {
	if d.step == "write" {
		return 0, errors.New("write")
	}
	return len(p), nil
}
func (d deadDNS) Read([]byte) (int, error) { return 0, errors.New("no reply") }
func TestOnlySentDNSWarns(t *testing.T) {
	for _, step := range []string{"dial", "deadline", "write", "read"} {
		ok, warn := ProbeDNS(t.Context(), deadDNS{step: step}, vpn.NodeConfig{Address: "192.0.2.2/32", DNS: []string{"192.0.2.1"}})
		if ok || warn != (step == "read") {
			t.Fatal(step, ok, warn)
		}
	}
}
