package installer

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/GentleKingson/ocserv-tuner/internal/system"
	"os"
	"path/filepath"
	"strconv"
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
func (r Record) matches(v Inventory) bool {
	return r.Version != "" && r.Version == v.Installed && r.Channel != "" && r.Channel == v.Channel && r.File != "" && r.SHA256 != ""
}
func precheck(ctx context.Context, r Request, run system.Command) error {
	if !r.Downgrade {
		if _, e := run(ctx, "ocserv", "--test-config", "--config", Config); e != nil {
			return fmt.Errorf("CONFIG_PENDING: finish configuration before migration (install --resume for a saved draft): %w", e)
		}
	}
	if r.File != "" {
		return recoveryCheck(ctx, Record{Version: r.Artifact.Version, File: r.File, SHA256: r.Artifact.SHA256}, Config)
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
	if !r.DownloadOnly && !r.Downgrade {
		if e = precheck(ctx, Request{}, system.Exec); e != nil {
			return p, e
		}
	}
	p.ConfigurationRecoverable = true
	if b, e := os.ReadFile(Root + "/source.json"); e == nil {
		var rec Record
		if json.Unmarshal(b, &rec) == nil && rec.matches(inv) && Verify(ctx, Artifact{Version: rec.Version, SHA256: rec.SHA256}, rec.File) == nil {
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
	raw, e := os.ReadFile(Root + "/previous.json")
	if e != nil {
		return p, e
	}
	var inv Inventory
	if json.Unmarshal(raw, &inv) != nil || json.Unmarshal(b, &rec) != nil || !rec.matches(inv) {
		return p, fmt.Errorf("only configuration recovery available, inspect previous.conf")
	}
	if _, e = system.Exec(ctx, "dpkg", "--compare-versions", rec.Version, "lt", v.Installed); e != nil {
		return p, fmt.Errorf("not an older version")
	}
	if e = recoveryCheck(ctx, rec, Config); e != nil {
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
	pid, err := property(ctx, "MainPID")
	n, parseErr := strconv.Atoi(pid)
	same := false
	if err == nil && parseErr == nil && n > 0 {
		proc, pe := os.Stat("/proc/" + pid + "/exe")
		disk, de := os.Stat("/usr/sbin/ocserv")
		same = pe == nil && de == nil && os.SameFile(proc, disk)
	}
	return struct {
		Inventory                       Inventory
		CandidateConfig, RestartPending bool
	}{v, dist == nil, restartPending(v, same)}, nil
}

func restartPending(v Inventory, same bool) bool {
	return len(v.Affected) > 0 && (!v.Affected[0].Active || !same || v.Running == "unknown" || !strings.HasPrefix(v.Installed, v.Running+"-"))
}

func recoveryCheck(ctx context.Context, rec Record, config string) error {
	if e := Verify(ctx, Artifact{Version: rec.Version, SHA256: rec.SHA256}, rec.File); e != nil {
		return e
	}
	temp, e := os.MkdirTemp(Root, "check-")
	if e != nil {
		return e
	}
	defer os.RemoveAll(temp)
	if _, e = system.Exec(ctx, "dpkg-deb", "-x", rec.File, temp); e != nil {
		return e
	}
	exe := filepath.Join(temp, "usr/sbin/ocserv")
	if _, e = system.Exec(ctx, exe, "--test-config", "--config", config); e != nil {
		return fmt.Errorf("target binary cannot validate retained config: %w", e)
	}
	return nil
}
