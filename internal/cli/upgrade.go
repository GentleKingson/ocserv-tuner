package cli

import (
	"context"
	"fmt"
	"github.com/GentleKingson/ocserv-tuner/internal/installer"
)

func upgrade(ctx context.Context, cmd string, o packageOptions) (any, error) {
	v, e := installer.Discover(ctx)
	if e != nil {
		return nil, e
	}
	if v.Installed == "" {
		return v, fmt.Errorf("no dpkg installation, preserve source build")
	}
	if o.restore {
		if cmd != "upgrade" {
			return v, fmt.Errorf("use upgrade --restore")
		}
		p, e := installer.Previous(ctx, v)
		if e != nil || o.dry || !o.yes {
			return p, e
		}
		p.Authorized = o.allow
		return p, installer.RecoverPackage(ctx, p)
	}
	if cmd == "migrate" {
		if o.to != "apt" && o.to != "ocserv-pkg" {
			return v, fmt.Errorf("specify --to apt or ocserv-pkg")
		}
		o.source = o.to
		if o.file != "" {
			return v, fmt.Errorf("migration requires published source")
		}
	} else {
		if v.Channel == "" {
			return v, fmt.Errorf("unknown channel, use migrate --to ... --dry-run")
		}
		if o.source != "" && o.source != v.Channel || o.file != "" && v.Channel != "local" || v.Channel == "local" && o.file == "" {
			return v, fmt.Errorf("preserve channel or use migrate, local upgrades require --file")
		}
		o.source = v.Channel
	}
	r, e := request(ctx, o, v)
	if e != nil {
		return v, e
	}
	if o.check {
		return struct {
			Current   installer.Inventory
			Available installer.Artifact
		}{v, r.Artifact}, nil
	}
	if o.download && r.File != "" {
		return r, nil
	}
	r.DownloadOnly = o.download
	p, e := installer.PlanUpgrade(ctx, r, v)
	if e != nil || o.dry || !o.yes && !o.download {
		return p, e
	}
	if e = installer.Install(ctx, p.Package); e != nil {
		return p, e
	}
	return installer.UpgradeStatus(ctx)
}
