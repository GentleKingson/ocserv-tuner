package installer

import (
	"context"
	"fmt"
	"github.com/GentleKingson/ocserv-tuner/internal/system"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"time"
)

type Request struct {
	Artifact                                                          Artifact
	File, Current                                                     string
	Offline, AllowRestart, AllowDependencies, Downgrade, DownloadOnly bool
}
type PackagePlan struct {
	Request          Request
	Changes, Missing []string
	Status           string
}

func aptArgs(r Request, sim bool) []string {
	args := []string{"-y", "--no-remove", "--no-install-recommends", "-o", "Dpkg::Options::=--force-confold", "-o", "DPkg::Lock::Timeout=0"}
	if sim {
		args = append(args, "-s")
	}
	if r.DownloadOnly {
		args = append(args, "--download-only")
	}
	if r.Offline {
		args = append(args, "--no-download")
	}
	if r.Downgrade {
		args = append(args, "--allow-downgrades")
	}
	pkg := r.File
	if pkg == "" {
		pkg = "ocserv=" + r.Artifact.Version
	}
	return append(args, "install", pkg)
}
func parsePlan(r Request, raw string) (PackagePlan, error) {
	p := PackagePlan{Request: r}
	matched := false
	for line := range strings.SplitSeq(raw, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		if f[0] == "Remv" || f[0] == "Purg" {
			return p, fmt.Errorf("unsafe APT removal: %s", line)
		}
		if f[0] != "Inst" {
			continue
		}
		if len(f) < 3 {
			return p, fmt.Errorf("invalid APT plan")
		}
		p.Changes = append(p.Changes, line)
		name := strings.TrimSuffix(f[1], ":"+runtime.GOARCH)
		_, rest, _ := strings.Cut(line, "(")
		parts := strings.Fields(rest)
		if len(parts) == 0 {
			return p, fmt.Errorf("missing package version")
		}
		if name == "ocserv" {
			if matched || strings.TrimSuffix(parts[0], ")") != r.Artifact.Version {
				return p, fmt.Errorf("APT chose unexpected ocserv version")
			}
			matched = true
		} else if r.Offline {
			p.Missing = append(p.Missing, name)
		} else if strings.HasPrefix(f[2], "[") && !r.AllowDependencies {
			return p, fmt.Errorf("dependency change requires --allow-dependencies: %s", line)
		}
	}
	if len(p.Missing) > 0 {
		return p, fmt.Errorf("offline: preinstall dependencies %v", p.Missing)
	}
	if !matched {
		return p, fmt.Errorf("APT did not select requested ocserv package")
	}
	return p, nil
}
func apt(ctx context.Context, r Request, sim bool) (string, error) {
	return runAPT(ctx, aptArgs(r, sim))
}
func downloadArchives(ctx context.Context, r Request, dir string) error {
	args := append([]string{"-o", "Dir::Cache::archives=" + dir + "/"}, aptArgs(r, false)...)
	_, e := runAPT(ctx, args)
	return e
}
func runAPT(ctx context.Context, args []string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "apt-get", args...)
	cmd.Env = append(os.Environ(), "LC_ALL=C", "DEBIAN_FRONTEND=noninteractive", "NEEDRESTART_MODE=l")
	b, e := cmd.CombinedOutput()
	if e != nil {
		return string(b), fmt.Errorf("apt-get: %w: %s", e, b)
	}
	return string(b), nil
}
func Simulate(ctx context.Context, r Request) (PackagePlan, error) {
	var zero PackagePlan
	if r.Offline && r.File == "" {
		return zero, fmt.Errorf("--offline requires --file")
	}
	if r.File != "" {
		if e := Verify(ctx, r.Artifact, r.File); e != nil {
			return zero, e
		}
	}
	if r.Current != "" && !r.Downgrade {
		if _, e := system.Exec(ctx, "dpkg", "--compare-versions", r.Artifact.Version, "gt", r.Current); e != nil {
			return zero, fmt.Errorf("not an upgrade from %s", r.Current)
		}
	}
	held, e := system.Exec(ctx, "apt-mark", "showhold")
	if e != nil {
		return zero, e
	}
	if slices.Contains(strings.Fields(string(held)), "ocserv") {
		return zero, fmt.Errorf("ocserv held")
	}
	policy, e := system.Exec(ctx, "apt-cache", "policy", "ocserv")
	if e != nil {
		return zero, e
	}
	if r.File == "" && !strings.Contains(string(policy), "Candidate: "+r.Artifact.Version+"\n") {
		return zero, fmt.Errorf("version is not APT candidate")
	}
	status, e := os.ReadFile("/var/lib/dpkg/status")
	if e != nil {
		return zero, e
	}
	raw, e := apt(ctx, r, true)
	if e != nil {
		return zero, e
	}
	p, e := parsePlan(r, raw)
	p.Status = checksum(status)
	return p, e
}
