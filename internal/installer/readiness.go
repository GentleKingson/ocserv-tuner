package installer

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"github.com/GentleKingson/ocserv-tuner/internal/system"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type Readiness struct {
	State                    string
	Running, NetworkVerified bool
}

func readiness(running, verified bool) Readiness {
	if !running {
		return Readiness{State: "CONFIG_VALID"}
	}
	if !verified {
		return Readiness{State: "NETWORK_PENDING", Running: true}
	}
	return Readiness{"READY", true, true}
}
func (d Draft) serverRoots() string {
	if d.ServerCA != "" || d.Auth == "certificate" {
		return d.ServerCA
	}
	return d.CA
}
func certificate(d Draft) error {
	if d.Domain == "" || !filepath.IsAbs(d.Key) || !filepath.IsAbs(d.Cert) || strings.Contains(strings.ToLower(filepath.Base(d.Cert)), "test.") {
		return fmt.Errorf("provide production certificate, private key and domain")
	}
	pair, e := tls.LoadX509KeyPair(d.Cert, d.Key)
	if e != nil {
		return e
	}
	opts := x509.VerifyOptions{DNSName: d.Domain, Intermediates: x509.NewCertPool()}
	if roots := d.serverRoots(); roots != "" {
		b, e := os.ReadFile(roots)
		if e != nil {
			return e
		}
		opts.Roots = x509.NewCertPool()
		if !opts.Roots.AppendCertsFromPEM(b) {
			return fmt.Errorf("invalid CA")
		}
	}
	for _, der := range pair.Certificate[1:] {
		c, e := x509.ParseCertificate(der)
		if e != nil {
			return e
		}
		opts.Intermediates.AddCert(c)
	}
	_, e = pair.Leaf.Verify(opts)
	return e
}

// A successful systemd start may precede ocserv binding its sockets.
func waitListeners(ctx context.Context, port int, run system.Command) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		if e := ctx.Err(); e != nil {
			return e
		}
		missing := ""
		for _, protocol := range []string{"-t", "-u"} {
			b, e := run(ctx, "ss", "-H", "-lnp", protocol, "sport", "=", ":"+strconv.Itoa(port))
			if e != nil {
				return fmt.Errorf("inspect %s listener: %w", protocol, e)
			}
			if !strings.Contains(string(b), "ocserv") {
				missing = protocol
				break
			}
		}
		if missing == "" {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("ocserv listener missing: %s %d: %w", missing, port, ctx.Err())
		case <-ticker.C:
		}
	}
}
