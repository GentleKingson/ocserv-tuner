package installer

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/GentleKingson/ocserv-tuner/internal/ocserv"
	"github.com/GentleKingson/ocserv-tuner/internal/system"
	"github.com/GentleKingson/ocserv-tuner/internal/transaction"
	"os"
	"strings"
)

const Root = transaction.DefaultRoot + "/installation"
const Config = "/etc/ocserv/ocserv.conf"

type Inventory struct {
	Mode, Source, Channel, Installed, Running, Target string
	Affected                                          []Instance
}
type Instance struct {
	Service, Config, Running string
	Active                   bool
	Connections              int
}
type Record struct{ Version, Channel, SHA256, File string }

func Inspect(ctx context.Context, instances []system.Instance) (Inventory, error) {
	v := Inventory{Mode: "observe", Source: "unknown", Running: "unknown"}
	hasDefault := false
	for _, i := range instances {
		if i.Installed != "" {
			v.Installed = i.Installed
			v.Source = "detected"
		}
		if strings.HasPrefix(i.Service, "ocserv-tuner-") {
			continue
		}
		if i.Service == "" && i.Installed != "" && !i.Active {
			i.Service = "ocserv.service"
		}
		v.Affected = append(v.Affected, Instance{i.Service, i.Config, i.Running, i.Active, len(i.Connections)})
		if i.Service == "ocserv.service" {
			hasDefault = true
		}
		if i.Active && i.Running != "" {
			v.Running = i.Running
		}
	}
	// systemctl list-units omits inactive units after garbage collection.
	if v.Installed != "" && !hasDefault {
		v.Affected = append(v.Affected, Instance{Service: "ocserv.service", Config: Config, Running: "unknown"})
	}
	return v, ctx.Err()
}
func Discover(ctx context.Context) (Inventory, error) {
	instances, e := ocserv.Discover(ctx, ocserv.Options{})
	if e != nil {
		return Inventory{}, e
	}
	v, e := Inspect(ctx, instances)
	if e != nil {
		return v, e
	}
	v.Target, e = target()
	if e != nil {
		return v, e
	}
	b, e := os.ReadFile(Root + "/source.json")
	if e == nil {
		var rec Record
		if json.Unmarshal(b, &rec) != nil {
			return v, fmt.Errorf("invalid installation record")
		}
		if v.Installed != "" && rec.Version == v.Installed && rec.Channel != "" {
			v.Channel = rec.Channel
			v.Source = "verified"
		}
	} else if !os.IsNotExist(e) && !os.IsPermission(e) {
		return v, e
	}
	return v, nil
}
func target() (string, error) {
	raw, e := system.Read("/etc/os-release")
	if e != nil {
		return "", e
	}
	fields := map[string]string{}
	for line := range strings.SplitSeq(raw, "\n") {
		k, v, _ := strings.Cut(line, "=")
		fields[k] = strings.Trim(v, "\"")
	}
	t := map[string]string{"debian12": "deb12", "debian13": "deb13", "ubuntu22.04": "ubuntu22.04", "ubuntu24.04": "ubuntu24.04", "ubuntu26.04": "ubuntu26.04"}[fields["ID"]+fields["VERSION_ID"]]
	if t == "" {
		return "", fmt.Errorf("unsupported distribution")
	}
	return t, nil
}
