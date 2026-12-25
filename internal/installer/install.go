package installer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/GentleKingson/ocserv-tuner/internal/system"
	"github.com/GentleKingson/ocserv-tuner/internal/transaction"
	"os"
	"reflect"
	"strings"
)

func Maintenance(fn func() error) error {
	if os.Geteuid() != 0 {
		return fmt.Errorf("root required")
	}
	store, e := transaction.Open(transaction.DefaultRoot)
	if e != nil {
		return e
	}
	return store.Maintenance(fn)
}
func writeJSON(path string, v any) error {
	b, e := json.Marshal(v)
	if e != nil {
		return e
	}
	return save(path, b)
}
func ctl(ctx context.Context, args ...string) error {
	_, e := system.Exec(ctx, "systemctl", args...)
	return e
}
func property(ctx context.Context, key string) (string, error) {
	b, e := system.Exec(ctx, "systemctl", "show", "ocserv.service", "--value", "-p", key)
	return strings.TrimSpace(string(b)), e
}
func Install(ctx context.Context, p PackagePlan) error {
	return Maintenance(func() error { return execute(ctx, p) })
}
func execute(ctx context.Context, p PackagePlan) (err error) {
	r := p.Request
	fresh := r.Current == ""
	current, e := Discover(ctx)
	if e != nil {
		return e
	}
	if current.Installed != r.Current || fresh && len(current.Affected) > 0 {
		return fmt.Errorf("installation changed, inspect again")
	}
	if e = Preflight(ctx, current.Target); e != nil {
		return e
	}
	if !fresh && !r.AllowRestart && !r.DownloadOnly {
		return fmt.Errorf("package scripts may restart services, specify --allow-restart")
	}
	check, e := Simulate(ctx, r)
	if e != nil {
		return e
	}
	if !reflect.DeepEqual(check, p) {
		return fmt.Errorf("APT plan changed")
	}
	if r.DownloadOnly {
		_, e = apt(ctx, r, false)
		return e
	}
	if r.Downgrade {
		if e = recoveryCheck(ctx, Record{Version: r.Artifact.Version, File: r.File, SHA256: r.Artifact.SHA256}, Config); e != nil {
			return e
		}
	}
	if !fresh {
		if len(current.Affected) != 1 || current.Affected[0].Config != Config {
			return fmt.Errorf("shared or custom instance requires manual maintenance")
		}
		if !r.Downgrade {
			if e = backup(current); e != nil {
				return e
			}
		}
	}
	if e = writeJSON(Root+"/pending.json", p); e != nil {
		return e
	}
	if fresh {
		for _, path := range []string{"/etc/systemd/system/ocserv.service", "/run/systemd/system/ocserv.service"} {
			if _, e = os.Lstat(path); !os.IsNotExist(e) {
				return fmt.Errorf("existing service policy: %s", path)
			}
		}
		if e = ctl(ctx, "mask", "ocserv.service"); e != nil {
			return e
		}
		defer func() {
			if err != nil {
				err = errors.Join(err, ctl(context.WithoutCancel(ctx), "unmask", "ocserv.service"))
			}
		}()
	}
	log, runErr := apt(ctx, r, false)
	if e = errors.Join(runErr, save(Root+"/apt.log", []byte(log))); e != nil {
		return e
	}
	b, e := system.Exec(ctx, "dpkg-query", "-W", "-f=${Status} ${Version}", "ocserv")
	if e != nil || string(b) != "install ok installed "+r.Artifact.Version {
		return fmt.Errorf("package readback failed")
	}
	if fresh {
		if e = ctl(ctx, "unmask", "ocserv.service"); e != nil {
			return e
		}
		if e = ctl(ctx, "disable", "ocserv.service"); e != nil {
			return e
		}
		if active, e := property(ctx, "ActiveState"); e != nil || active != "inactive" {
			return fmt.Errorf("unexpected service state: %s", active)
		}
	}
	if e = writeJSON(Root+"/source.json", Record{r.Artifact.Version, r.Artifact.Channel, r.Artifact.SHA256, r.File}); e != nil {
		return e
	}
	if !fresh {
		if _, e = system.Exec(ctx, "ocserv", "--test-config", "--config", Config); e != nil {
			return fmt.Errorf("configuration invalid, no further restart: %w", e)
		}
	}
	return os.Remove(Root + "/pending.json")
}
func backup(inv Inventory) error {
	b, e := os.ReadFile(Config)
	if e != nil {
		return e
	}
	if e = save(Root+"/previous.conf", b); e != nil {
		return e
	}
	if e = writeJSON(Root+"/previous.json", inv); e != nil {
		return e
	}
	rec, e := os.ReadFile(Root + "/source.json")
	if os.IsNotExist(e) {
		rec = []byte("{}")
	} else if e != nil {
		return e
	}
	return save(Root+"/previous-source.json", rec)
}
