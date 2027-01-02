package transaction

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/GentleKingson/ocserv-tuner/internal/network"
	"github.com/GentleKingson/ocserv-tuner/internal/ocserv"
	"github.com/GentleKingson/ocserv-tuner/internal/system"
	"github.com/GentleKingson/ocserv-tuner/internal/tuning"
)

type Adapter struct {
	sendQueue          network.NetlinkSend
	Root               string
	Run                system.Command
	AllowRestart, Boot bool
}

func (a Adapter) Runtime() *Runtime {
	return &Runtime{Arm: system.Arm, Disarm: system.Disarm, Prepare: a.Prepare, Execute: a.Execute, Check: a.Check, restoredControl: a.restoredControl}
}

// BindManaged runs after budgeting on both preview and live resampling. Only
// selected keys belong to the approval, not their entire shared sysctl file.
func (a Adapter) BindManaged(ctx context.Context, p tuning.Plan, config string) (tuning.Plan, error) {
	control, err := ocserv.ReadControl(ctx, a.Root, a.Run)
	if err != nil {
		return tuning.Plan{}, err
	}
	if control.Config != config {
		return tuning.Plan{}, fmt.Errorf("%w: ocserv configuration changed during sampling", ErrDrift)
	}
	p.Operations = slices.Clone(p.Operations)
	for i := range p.Operations {
		op := &p.Operations[i]
		op.Control = &control
		if op.Kind == "sysctl" {
			d, err := network.ResolveSysctl(a.Root, op.Key)
			if err != nil {
				return tuning.Plan{}, fmt.Errorf("%s: %w", op.Key, err)
			}
			op.BootBefore = &d
		}
	}
	p.Digest = p.Hash()
	return p, nil
}

func (a Adapter) checkControl(ctx context.Context, op tuning.Operation) error {
	if op.Control == nil {
		return ErrIntegrity
	}
	current, err := ocserv.ReadControl(ctx, a.Root, a.Run)
	if err != nil {
		return err
	}
	if current != *op.Control || op.Kind == "ocserv" && current.Config != op.Scope.Config {
		return fmt.Errorf("%w: ocserv process or configuration changed", ErrDrift)
	}
	return nil
}

func (a Adapter) bootDefinition(op tuning.Operation) (network.Definition, error) {
	d, err := network.ResolveSysctl(a.Root, op.Key)
	if err == nil && op.BootBefore != nil && d != *op.BootBefore {
		err = fmt.Errorf("%w: boot definition changed for %s", ErrDrift, op.Key)
	}
	return d, err
}

// After an offline restore the old PID cannot return. Verify only the
// resources that were actually prepared, then pin the live health check to
// the service now running. A transport-only trial never edited its config.
func (a Adapter) restoredControl(ctx context.Context, entries []Entry) (ocserv.Control, error) {
	c, err := ocserv.ReadControl(ctx, a.Root, a.Run)
	if err != nil {
		return c, err
	}
	for _, en := range entries {
		if en.Stage != "prepared" || en.Persistent {
			continue
		}
		op := en.Operation
		var value string
		switch op.Kind {
		case "ocserv":
			if op.Control == nil || c.Config != op.Control.Config || c.Resolved != op.Control.Resolved {
				return c, ErrDrift
			}
			img, err := Capture(en.Path)
			if err != nil {
				return c, err
			}
			value, err = ocserv.Value(img.Data, "", op.Key)
			if err != nil {
				return c, err
			}
		case "sysctl":
			if err := a.checkSysctlNamespace(op, true); err != nil {
				return c, err
			}
			value, err = readValue(a.kernel(op.Key))
			if err != nil {
				return c, err
			}
		default:
			return c, ErrIntegrity
		}
		if value != op.Before {
			return c, fmt.Errorf("%w: inspect restored %s", ErrDrift, op.Key)
		}
	}
	return c, nil
}

func (a Adapter) kernel(k string) string {
	return filepath.Join(a.Root, "proc/sys", strings.ReplaceAll(k, ".", "/"))
}

func readValue(path string) (string, error) {
	v, e := system.Read(path)
	return strings.Join(strings.Fields(v), " "), e
}

func (a Adapter) checkSysctlNamespace(op tuning.Operation, recovery bool) error {
	if !strings.HasPrefix(op.Key, "net.") {
		return nil
	}
	ns, err := os.Readlink(filepath.Join(a.Root, "proc/self/ns/net"))
	if err != nil {
		return err
	}
	// After reboot only the new system namespace can restore boot settings.
	if !(recovery && a.Boot) && ns != op.Scope.Namespace {
		return ErrDrift
	}
	if !recovery || a.Boot {
		manager, err := os.Readlink(filepath.Join(a.Root, "proc/1/ns/net"))
		if err != nil {
			return err
		}
		if ns != manager {
			return fmt.Errorf("%w: sysctl requires the recovery service network namespace", ErrAuthorization)
		}
	}
	return nil
}

// UserConfig resolves only an existing per-user override, never a shared fallback.
func UserConfig(root, main, user string) (string, string, error) {
	if !filepath.IsAbs(main) || !filepath.IsLocal(user) || user == "." || filepath.Base(user) != user {
		return "", "", ErrAuthorization
	}
	conf, err := Capture(filepath.Join(root, main))
	if err != nil {
		return "", "", err
	}
	dir, err := ocserv.Value(conf.Data, "", "config-per-user")
	if err != nil || !filepath.IsAbs(dir) {
		return "", "", fmt.Errorf("requires one absolute config-per-user directory")
	}
	path := filepath.Join(dir, user)
	img, err := Capture(filepath.Join(root, path))
	if err != nil {
		return "", "", err
	}
	if !img.Exists || img.Path != filepath.Join(root, path) || img.Path == conf.Path {
		return "", "", fmt.Errorf("requires an existing, non-symlink user file")
	}
	fallback, ok, err := ocserv.OptionalValue(conf.Data, "", "default-user-config")
	if err != nil {
		return "", "", err
	}
	if ok {
		resolved, err := filepath.EvalSymlinks(filepath.Join(root, fallback))
		if !filepath.IsAbs(fallback) || err != nil || resolved == img.Path {
			return "", "", fmt.Errorf("cannot isolate user from default-user-config")
		}
	}
	value, err := ocserv.Value(img.Data, "", "no-udp")
	if err != nil || value != "true" && value != "false" {
		return "", "", fmt.Errorf("requires one explicit no-udp = true or false in user file")
	}
	return path, value, nil
}

func (a Adapter) Prepare(ctx context.Context, op tuning.Operation, persistent bool) (Entry, error) {
	en := Entry{Operation: op, Persistent: persistent}
	sp, ok := tuning.Lookup(op.Key)
	if !ok || sp.Kind != op.Kind || !validTarget(sp, op) {
		return en, ErrIntegrity
	}
	if a.Root == "/" {
		if op.Scope.Host == "" || op.Scope.Host != boot() {
			return en, ErrDrift
		}
		if op.Kind != "sysctl" && op.Scope.Namespace != "" {
			ns, e := os.Readlink("/proc/self/ns/net")
			if e != nil || ns != op.Scope.Namespace {
				return en, ErrDrift
			}
		}
	}
	var path string
	switch op.Kind {
	case "qdisc":
		return a.queue(ctx, op, persistent)
	case "sysctl":
		if err := a.checkSysctlNamespace(op, false); err != nil {
			return en, err
		}
		d, e := a.bootDefinition(op)
		if e != nil {
			return en, e
		}
		v, e := readValue(a.kernel(op.Key))
		if e != nil {
			return en, e
		}
		if !persistent {
			img, err := Capture(d.Path)
			if err != nil {
				return en, err
			}
			en.Path = d.Path
			en.Image = &img
			if v != op.Before {
				return en, ErrDrift
			}
			return en, nil
		}
		if v != op.Target {
			return en, ErrDrift
		}
		path = d.Path
	case "ocserv":
		if !system.Unit(op.Scope.Service) || !filepath.IsAbs(op.Scope.Config) {
			return en, ErrIntegrity
		}
		if persistent {
			return en, nil
		}
		path = filepath.Join(a.Root, op.Scope.Config)
		if op.Key == "no-udp" {
			file, _, err := UserConfig(a.Root, op.Scope.MainConfig, filepath.Base(op.Scope.Config))
			if err != nil || file != op.Scope.Config {
				return en, errors.Join(ErrDrift, err)
			}
		}
	case "systemd":
		if !a.AllowRestart {
			return en, ErrAuthorization
		}
		if persistent {
			return en, nil
		}
		var e error
		path, e = system.DropIn(a.Root, op.Scope.Service)
		if e != nil {
			return en, e
		}
		old, e := system.Limit(ctx, a.Run, op.Scope.Service)
		if e != nil {
			return en, e
		}
		if old != op.Before {
			return en, ErrDrift
		}
	default:
		return en, ErrIntegrity
	}
	img, e := Capture(path)
	if e != nil {
		return en, e
	}
	en.Path = path
	en.Image = &img
	switch op.Kind {
	case "ocserv":
		old, e := ocserv.Value(img.Data, "", op.Key)
		if e != nil || old != op.Before {
			return en, ErrDrift
		}
		en.Next, e = ocserv.Edit(img.Data, "", op.Key, op.Target)
		if e != nil {
			return en, e
		}
		if op.Key != "no-udp" {
			if e = ocserv.Validate(ctx, a.Run, path, en.Next); e != nil {
				return en, e
			}
		}
	case "sysctl":
		if !img.Exists {
			en.Next = []byte("# managed by ocserv-tuner\n")
		}
		if img.Exists {
			en.Next = img.Data
		}
		if bytes.Contains(en.Next, []byte(op.Key+" = ")) {
			en.Next, e = ocserv.Edit(en.Next, "", op.Key, op.Target)
			if e != nil {
				return en, e
			}
		} else {
			en.Next = []byte(strings.TrimRight(string(en.Next), "\n") + "\n" + op.Key + " = " + op.Target + "\n")
		}
	case "systemd":
		if img.Exists && !bytes.HasPrefix(img.Data, []byte("# managed by ocserv-tuner\n")) {
			return en, ErrDrift
		}
		en.Next = []byte("# managed by ocserv-tuner\n[Service]\nLimitNOFILE=" + op.Target + "\n")
	}
	return en, nil
}

func (a Adapter) runtimeSysctl(en Entry, phase Phase) error {
	op := en.Operation
	path := a.kernel(op.Key)
	v, e := readValue(path)
	if e != nil {
		return e
	}
	want := op.Target
	switch phase {
	case Verify:
		if v != want {
			return ErrDrift
		}
		return nil
	case Undo:
		want = op.Before
		if a.Boot {
			d, e := network.ResolveSysctl(a.Root, op.Key)
			if e != nil {
				return e
			}
			if d.Value == "" {
				return fmt.Errorf("boot value unknown for %s", op.Key)
			}
			if v != d.Value {
				return fmt.Errorf("%w: %s differs from restored boot configuration", ErrDrift, op.Key)
			}
			return nil
		}
		if v == want {
			return nil
		}
		if v != op.Target {
			return ErrDrift
		}
	case Trial:
		if v != op.Before {
			return ErrDrift
		}
	default:
		return ErrIntegrity
	}
	f, e := os.OpenFile(path, os.O_WRONLY|os.O_TRUNC, 0)
	if e != nil {
		return e
	}
	_, e = f.WriteString(want + "\n")
	if e = errors.Join(e, f.Close()); e != nil {
		return e
	}
	actual, e := readValue(path)
	if e != nil {
		return e
	}
	if actual != want {
		return ErrDrift
	}
	return nil
}

func restoreFile(en Entry) error {
	base := en.Image
	now, e := Capture(en.Path)
	if e != nil {
		return e
	}
	if now.Path != base.Path {
		return ErrDrift
	}
	if now.Exists == base.Exists && bytes.Equal(now.Data, base.Data) {
		return nil
	}
	if !now.Exists {
		if en.Remove && base.Exists {
			return Replace(en.Path, now, base.Data)
		}
		return ErrDrift
	}
	if !bytes.Equal(now.Data, en.Next) {
		if en.Operation.Kind != "ocserv" {
			return ErrDrift
		}
		merged, conflicts, e := ocserv.Merge(base.Data, en.Next, now.Data)
		if e != nil {
			return e
		}
		if len(conflicts) > 0 {
			return ErrDrift
		}
		if bytes.Equal(merged, now.Data) {
			return nil
		}
		return Replace(en.Path, now, merged)
	}
	if base.Exists {
		return Replace(en.Path, now, base.Data)
	}
	if e = os.Remove(base.Path); e != nil {
		return e
	}
	return syncDir(filepath.Dir(base.Path))
}

func (a Adapter) Execute(ctx context.Context, en Entry, phase Phase) error {
	op := en.Operation
	if en.bootRecovery {
		a.Boot = true
	}
	if en.ReloadVia != "" {
		if en.ReloadVia != "occtl" || op.Kind == "ocserv" && op.Scope.Service != "ocserv.service" {
			return ErrIntegrity
		}
		// Undo must be able to restore the original file even if the old
		// process is gone. Recheck the owner immediately before reloading.
		if phase != Undo {
			if err := a.checkControl(ctx, op); err != nil {
				return err
			}
		}
	}
	if op.Kind == "sysctl" {
		if err := a.checkSysctlNamespace(op, phase == Undo); err != nil {
			return err
		}
		if op.BootBefore != nil && phase != Undo && !(phase == Verify && en.Persistent) {
			if _, err := a.bootDefinition(op); err != nil {
				return err
			}
		}
	}
	if op.Kind == "qdisc" && !en.Persistent {
		err := a.executeQueue(ctx, en, phase)
		if err != nil && phase == Undo && en.Queue != nil && en.Queue.Tunnel && a.tunnelGone(ctx, en) {
			return nil
		}
		return err
	}
	if op.Kind == "sysctl" && !en.Persistent {
		if phase == Verify && en.Image != nil && op.BootBefore == nil {
			now, e := Capture(en.Path)
			if e != nil {
				return e
			}
			if !reflect.DeepEqual(now, *en.Image) {
				return ErrDrift
			}
		}
		return a.runtimeSysctl(en, phase)
	}
	if en.Image == nil {
		if !en.Persistent {
			return ErrIntegrity
		}
		return nil
	}
	unit := op.Scope.Service
	if phase == Verify {
		now, e := Capture(en.Path)
		if e != nil {
			return e
		}
		if en.Remove && now.Exists {
			return ErrDrift
		}
		if now.Path != en.Image.Path {
			return ErrDrift
		}
		if op.Kind == "ocserv" {
			v, e := ocserv.Value(now.Data, "", op.Key)
			if e != nil || v != op.Target {
				return ErrDrift
			}
		} else if !en.Remove && !bytes.Equal(now.Data, en.Next) {
			return ErrDrift
		}
		if op.Kind == "systemd" {
			v, e := system.Limit(ctx, a.Run, unit)
			if e != nil {
				return e
			}
			if v != op.Target {
				return ErrDrift
			}
		}
		if op.Kind == "sysctl" {
			d, e := network.ResolveSysctl(a.Root, op.Key)
			if e != nil {
				return e
			}
			if op.Restore == "" && d.Value != op.Target {
				return ErrDrift
			}
		}
		return nil
	}
	if phase == Undo {
		if e := restoreFile(en); e != nil {
			return e
		}
	} else if phase == Trial || phase == Persist {
		if en.Remove {
			now, e := Capture(en.Path)
			if e != nil {
				return e
			}
			if !reflect.DeepEqual(now, *en.Image) {
				return ErrDrift
			}
			if now.Exists {
				if e = os.Remove(now.Path); e != nil {
					return e
				}
				if e = syncDir(filepath.Dir(now.Path)); e != nil {
					return e
				}
			}
		} else if e := Replace(en.Path, *en.Image, en.Next); e != nil {
			return e
		}
	} else {
		return ErrIntegrity
	}
	if op.Kind == "sysctl" || op.Kind == "qdisc" || op.Key == "no-udp" {
		return nil
	}
	if op.Kind == "ocserv" {
		if _, e := a.Run(ctx, "ocserv", "--test-config", "--config", en.Path); e != nil {
			return e
		}
		if a.Boot {
			return nil
		}
		if en.ReloadVia == "occtl" {
			if err := a.checkControl(ctx, op); err != nil {
				if phase == Undo && en.localRepair && op.Control != nil {
					// Only the file is restored. The transaction remains pending
					// until the administrator starts the service and retries.
					return ocserv.CheckStopped(ctx, a.Root, a.Run, *op.Control)
				}
				return err
			}
			_, err := a.Run(ctx, "occtl", "reload")
			return err
		}
		_, e := a.Run(ctx, "systemctl", "reload", unit)
		return e
	}
	if op.Kind == "systemd" {
		if _, e := a.Run(ctx, "systemctl", "daemon-reload"); e != nil {
			return e
		}
		if a.Boot {
			return nil
		}
		_, e := a.Run(ctx, "systemctl", "restart", unit)
		return e
	}
	return ErrIntegrity
}

func (a Adapter) Check(ctx context.Context, p tuning.Plan) (Health, error) {
	h := Health{Checks: map[string]bool{}, Evidence: map[string]string{}}
	if a.Root != "/" || p.BootID == "" || p.BootID != boot() {
		return h, ErrDrift
	}
	for _, op := range p.Operations {
		unit := op.Scope.Service
		if e := system.CheckGuard(ctx, unit); e != nil {
			return h, e
		}
		if unit != "" {
			if !system.Unit(unit) {
				return h, ErrIntegrity
			}
			if _, e := a.Run(ctx, "systemctl", "is-active", "--quiet", unit); e != nil {
				return h, e
			}
			pre, e := a.Run(ctx, "systemctl", "show", "-p", "ExecStartPre", "--value", unit)
			if e != nil {
				return h, e
			}
			if e = system.StartupGuard(unit, string(pre)); e != nil {
				return h, e
			}
			deps, e := a.Run(ctx, "systemctl", "show", "-p", "After", "--value", unit)
			if e != nil || !slices.Contains(strings.Fields(string(deps)), system.RecoveryUnit) {
				return h, fmt.Errorf("missing startup guard for %s", unit)
			}
		}
		if op.Activation == "new-connection" {
			h.Pending = append(h.Pending, "new-connection:"+op.Key)
		}
	}
	routes, e := a.Run(ctx, "ip", "route", "show", "default")
	if e != nil {
		return h, e
	}
	h.Evidence["routes"] = string(routes)
	listeners, e := a.Run(ctx, "ss", "-H", "-lntup")
	if e != nil {
		return h, e
	}
	for line := range strings.SplitSeq(string(listeners), "\n") {
		if strings.Contains(line, "ocserv") {
			f := strings.Fields(line)
			if len(f) < 5 {
				return h, ErrIntegrity
			}
			h.Evidence[f[0]+"/"+f[4]] = "listening"
		}
	}
	for _, k := range []string{"readback", "service", "routes", "listeners"} {
		h.Checks[k] = true
	}
	if len(p.Operations) > 0 && p.Operations[0].Control != nil {
		if err := a.checkControl(ctx, p.Operations[0]); err != nil {
			return h, err
		}
	}
	return h, nil
}

// ExecuteResource handles a complete trial or persistence step. Recovery uses the stored Entry.
func ExecuteResource(ctx context.Context, op tuning.Operation, phase Phase) error {
	if phase != Trial && phase != Persist {
		return ErrIntegrity
	}
	a := Adapter{Root: "/", Run: system.Exec}
	if e := system.CheckGuard(ctx, op.Scope.Service); e != nil {
		return e
	}
	en, e := a.Prepare(ctx, op, phase == Persist)
	if e != nil {
		return e
	}
	if e = a.Execute(ctx, en, phase); e != nil {
		return e
	}
	return a.Execute(ctx, en, Verify)
}
