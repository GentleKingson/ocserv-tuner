package installer

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/GentleKingson/ocserv-tuner/internal/system"
	"os"
	"strings"
)

type UpgradePlan struct {
	Package                                               PackagePlan
	Before                                                Inventory
	ConfigurationRecoverable, RestartPossible, Authorized bool
	Previous                                              Record
}

func compatible(config []byte, target string) error {
	for line := range strings.SplitSeq(strings.ToLower(string(config)), "\n") {
		line, _, _ = strings.Cut(line, "#")
		if strings.Contains(line, "oidc") && (target == "deb12" || target == "ubuntu22.04") {
			return fmt.Errorf("target lacks OIDC")
		}
	}
	return nil
}
func PlanUpgrade(ctx context.Context, r Request, inv Inventory) (UpgradePlan, error) {
	p := UpgradePlan{Before: inv, RestartPossible: true}
	if inv.Installed == "" || len(inv.Affected) != 1 || inv.Affected[0].Config != Config {
		return p, fmt.Errorf("cannot change source or shared installation automatically")
	}
	raw, e := os.ReadFile(Config)
	if e != nil {
		return p, e
	}
	if e = compatible(raw, inv.Target); e != nil {
		return p, e
	}
	p.ConfigurationRecoverable = true
	if b, e := os.ReadFile(Root + "/source.json"); e == nil {
		var rec Record
		if json.Unmarshal(b, &rec) == nil && rec.Version == inv.Installed && rec.File != "" && Verify(ctx, Artifact{Version: rec.Version, SHA256: rec.SHA256}, rec.File) == nil {
			p.Previous = rec
		}
	}
	r.Current = inv.Installed
	p.Package, e = Simulate(ctx, r)
	return p, e
}
func Previous(ctx context.Context, v Inventory) (UpgradePlan, error) {
	var p UpgradePlan
	b, e := os.ReadFile(Root + "/previous-source.json")
	if e != nil {
		return p, e
	}
	var rec Record
	if json.Unmarshal(b, &rec) != nil || rec.File == "" || rec.Version == "" {
		return p, fmt.Errorf("only configuration recovery available, inspect previous.conf")
	}
	if _, e = system.Exec(ctx, "dpkg", "--compare-versions", rec.Version, "lt", v.Installed); e != nil {
		return p, fmt.Errorf("not an older version")
	}
	if _, e = system.Exec(ctx, "ocserv", "--test-config", "--config", Root+"/previous.conf"); e != nil {
		return p, e
	}
	r := Request{Artifact: Artifact{Version: rec.Version, SHA256: rec.SHA256, Channel: rec.Channel}, File: rec.File, Offline: true, AllowRestart: true, Downgrade: true}
	p, e = PlanUpgrade(ctx, r, v)
	p.Previous = rec
	return p, e
}
func RecoverPackage(ctx context.Context, p UpgradePlan) error {
	r := p.Package.Request
	if !p.Authorized || !r.Downgrade || !r.AllowRestart || p.Previous.File == "" || p.Previous.File != r.File || p.Previous.SHA256 != r.Artifact.SHA256 {
		return fmt.Errorf("verified cache, compatible plan and explicit recovery authorization required")
	}
	return Install(ctx, p.Package)
}
func UpgradeStatus(ctx context.Context) (any, error) {
	v, e := Discover(ctx)
	if e != nil {
		return nil, e
	}
	_, dist := os.Stat(Config + ".dpkg-dist")
	if dist != nil && !os.IsNotExist(dist) {
		return nil, dist
	}
	return struct {
		Inventory                       Inventory
		CandidateConfig, RestartPending bool
	}{v, dist == nil, len(v.Affected) > 0 && v.Affected[0].Active && (v.Running == "unknown" || !strings.HasPrefix(v.Installed, v.Running+"-"))}, nil
}
