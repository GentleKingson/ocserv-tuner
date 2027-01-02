package ocserv

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/GentleKingson/ocserv-tuner/internal/system"
)

type Unit struct {
	Service   string
	Args      []string
	ExecStart string
	Active    bool
	PID       int
}

type Options struct {
	Root, Config, Service string
	Units                 []Unit
}

var argRE = regexp.MustCompile(`(?:^|\s)(?:-c\s+|--config[= ]+)(?:"([^"]+)"|([^ ;}]+))`)

func configArg(args []string) string {
	for n, a := range args {
		if (a == "-c" || a == "--config") && n+1 < len(args) {
			return args[n+1]
		}
		if v, ok := strings.CutPrefix(a, "--config="); ok {
			return v
		}
	}
	return ""
}

func units(ctx context.Context, service string) []Unit {
	var names []string
	if service != "" {
		names = []string{service}
	} else {
		b, e := system.Exec(ctx, "systemctl", "list-units", "--all", "--plain", "--no-legend", "ocserv*.service")
		if e == nil {
			for line := range strings.SplitSeq(string(b), "\n") {
				if f := strings.Fields(line); len(f) > 0 {
					names = append(names, f[0])
				}
			}
		}
	}
	var list []Unit
	seen := map[int]bool{}
	for _, name := range names {
		b, e := system.Exec(ctx, "systemctl", "show", "-p", "LoadState,ActiveState,MainPID,ExecStart,EnvironmentFiles", "--", name)
		if e != nil {
			continue
		}
		u := Unit{Service: name}
		loadState := ""
		for line := range strings.SplitSeq(string(b), "\n") {
			key, v, _ := strings.Cut(line, "=")
			switch key {
			case "LoadState":
				loadState = v
			case "ActiveState":
				u.Active = v == "active"
			case "MainPID":
				pid, err := strconv.Atoi(v)
				if err == nil && pid > 0 {
					u.PID = pid
					seen[pid] = true
					args, e := system.Read(fmt.Sprintf("/proc/%d/cmdline", pid))
					if e == nil {
						u.Args = strings.Split(args, "\x00")
					}
				}
			case "ExecStart":
				if u.ExecStart != "" {
					u.ExecStart = v + "\n" + u.ExecStart
				} else {
					u.ExecStart = v
				}
			case "EnvironmentFiles":
				for _, p := range strings.Fields(v) {
					if filepath.IsAbs(p) {
						env, e := system.Read(p)
						if e == nil {
							for l := range strings.SplitSeq(env, "\n") {
								if k, value, ok := strings.Cut(l, "="); ok && (k == "CONFIG" || k == "OCSERV_CONFIG") {
									u.ExecStart += " -c " + strings.Trim(value, "'\"")
								}
							}
						}
					}
				}
			}
		}
		if service == "" && loadState == "not-found" {
			continue
		}
		list = append(list, u)
	}
	if service != "" {
		return list
	}
	procs, e := os.ReadDir("/proc")
	if e != nil {
		return list
	}
	for _, entry := range procs {
		pid, e := strconv.Atoi(entry.Name())
		if e != nil || seen[pid] {
			continue
		}
		name, e := system.Read("/proc/" + entry.Name() + "/comm")
		if e != nil || name != "ocserv" {
			continue
		}
		cmd, e := system.Read("/proc/" + entry.Name() + "/cmdline")
		if e != nil {
			continue
		}
		args := strings.Split(cmd, "\x00")
		if filepath.Base(args[0]) == "ocserv" {
			list = append(list, Unit{Args: args, Active: true, PID: pid})
		}
	}
	return list
}

func TunerUnit(name string) bool {
	return name == system.RecoveryUnit || name == "ocserv-tuner-qdisc.service" || strings.HasPrefix(name, "ocserv-tuner-rollback@") || strings.HasPrefix(name, "ocserv-tuner-rollback-")
}

type Control struct {
	PID        int    `json:"pid"`
	StartTicks uint64 `json:"start_ticks"`
	Config     string `json:"config"`
	Resolved   string `json:"resolved"`
}

// ReadControl binds the default socket to one process lifetime and config.
// ocserv-main can erase its argv, so also inspect the unit's ExecStart.
func ReadControl(ctx context.Context, root string, run system.Command) (Control, error) {
	var c Control
	raw, err := run(ctx, "systemctl", "show", "-p", "LoadState,ActiveState,MainPID,ExecStart,EnvironmentFiles", "--", "ocserv.service")
	if err != nil {
		return c, err
	}
	active := false
	for line := range strings.SplitSeq(string(raw), "\n") {
		key, value, _ := strings.Cut(line, "=")
		switch key {
		case "ActiveState":
			active = value == "active"
		case "MainPID":
			c.PID, err = strconv.Atoi(value)
			if err != nil {
				return c, err
			}
		case "ExecStart":
			for _, m := range argRE.FindAllStringSubmatch(value, -1) {
				if c.Config != "" && c.Config != m[1]+m[2] {
					return c, fmt.Errorf("ambiguous ocserv.service configuration")
				}
				c.Config = m[1] + m[2]
			}
		}
	}
	if !active || c.PID <= 0 {
		return c, fmt.Errorf("ocserv.service has no active MainPID")
	}
	raw, err = run(ctx, "occtl", "--json", "show", "status")
	if err != nil {
		return c, err
	}
	var status struct {
		PID int `json:"Server PID"`
	}
	if err := json.Unmarshal(raw, &status); err != nil {
		return c, err
	}
	if status.PID != c.PID {
		return c, fmt.Errorf("default occtl socket does not identify ocserv.service MainPID")
	}
	proc := filepath.Join(root, "proc", strconv.Itoa(c.PID))
	exe, err := os.Readlink(filepath.Join(proc, "exe"))
	if err != nil {
		return c, err
	}
	if !isOcservBinary(exe) {
		return c, fmt.Errorf("unexpected ocserv.service executable")
	}
	cmd, err := system.Read(filepath.Join(proc, "cmdline"))
	if err != nil {
		return c, err
	}
	if config := configArg(strings.Split(cmd, "\x00")); config != "" {
		if c.Config != "" && c.Config != config {
			return c, fmt.Errorf("ocserv process and unit configurations differ")
		}
		c.Config = config
	}
	if !filepath.IsAbs(c.Config) {
		return c, fmt.Errorf("cannot identify ocserv.service configuration")
	}
	c.Resolved, err = filepath.EvalSymlinks(filepath.Join(root, c.Config))
	if err != nil {
		return c, err
	}
	stat, err := system.Read(filepath.Join(proc, "stat"))
	if err != nil {
		return c, err
	}
	// Field 22 is starttime. The parenthesized comm can contain spaces and ')'.
	end := strings.LastIndexByte(stat, ')')
	fields := strings.Fields(stat[end+1:])
	if end < 0 || len(fields) < 20 {
		return c, fmt.Errorf("missing ocserv process start time")
	}
	c.StartTicks, err = strconv.ParseUint(fields[19], 10, 64)
	return c, err
}

// CheckStopped is only for local repair. A failed occtl query cannot prove
// the daemon is gone: check the manager, running processes and kernel sockets.
func CheckStopped(ctx context.Context, root string, run system.Command, old Control) error {
	raw, err := run(ctx, "systemctl", "show", "-p", "LoadState,ActiveState,SubState,MainPID,ControlPID", "--", "ocserv.service")
	if err != nil {
		return err
	}
	fields := strings.Fields(string(raw))
	for _, want := range []string{"LoadState=loaded", "ActiveState=inactive", "SubState=dead", "MainPID=0", "ControlPID=0"} {
		if len(fields) != 5 || !slices.Contains(fields, want) {
			return fmt.Errorf("cannot verify ocserv.service is stopped")
		}
	}
	proc := filepath.Join(root, "proc")
	processes, err := os.ReadDir(proc)
	if err != nil {
		return err
	}
	for _, entry := range processes {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		if pid == old.PID {
			return fmt.Errorf("original ocserv PID still present")
		}
		name, err := system.Read(filepath.Join(proc, entry.Name(), "comm"))
		if os.IsNotExist(err) {
			continue // Process exited after ReadDir.
		}
		if err != nil {
			return err
		}
		if isOcservBinary(name) {
			return fmt.Errorf("another ocserv process is present")
		}
	}
	sockets, err := system.Read(filepath.Join(proc, "net/unix"))
	if err != nil {
		return err
	}
	if !strings.HasPrefix(sockets, "Num ") || strings.Contains(sockets, "/run/occtl.socket") {
		return fmt.Errorf("cannot verify default occtl socket is unused")
	}
	return nil
}

func isOcservBinary(cmd string) bool {
	cmd = strings.TrimLeft(strings.TrimSpace(cmd), "-@+!:")
	cmd = strings.Trim(cmd, `"'`)
	if cmd == "" {
		return false
	}
	base := filepath.Base(cmd)
	return base == "ocserv" || base == "ocserv-main"
}

func execStartIsOcserv(execStart string) (known, match bool) {
	for line := range strings.SplitSeq(execStart, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if _, afterPath, ok := strings.Cut(line, "path="); ok {
			p, rest, _ := strings.Cut(afterPath, ";")
			p = strings.TrimSpace(p)
			if p != "" {
				known = true
				if isOcservBinary(p) {
					return true, true
				}
				if filepath.Base(p) == "env" {
					if _, afterArgv, ok := strings.Cut(rest, "argv[]="); ok {
						argv, _, _ := strings.Cut(afterArgv, ";")
						fields := strings.Fields(argv)
						for i := 1; i < len(fields); i++ {
							f := fields[i]
							if f == "--" {
								if i+1 < len(fields) && isOcservBinary(fields[i+1]) {
									return true, true
								}
								break
							}
							if strings.HasPrefix(f, "-") || strings.Contains(f, "=") {
								continue
							}
							if isOcservBinary(f) {
								return true, true
							}
							break
						}
					}
				}
			}
			continue
		}
		if f := strings.Fields(line); len(f) > 0 && f[0] != "-c" {
			known = true
			if isOcservBinary(f[0]) {
				return true, true
			}
		}
	}
	return known, false
}

func ocservUnit(u Unit) bool {
	known := false
	if len(u.Args) > 0 {
		if arg0 := strings.TrimSpace(u.Args[0]); arg0 != "" {
			known = true
			if isOcservBinary(arg0) {
				return true
			}
		}
	}
	if execKnown, match := execStartIsOcserv(u.ExecStart); execKnown {
		known = true
		if match {
			return true
		}
	}
	return !known
}

func Discover(ctx context.Context, o Options) ([]system.Instance, error) {
	if o.Root == "" {
		o.Root = "/"
	}
	live := o.Root == "/" && o.Units == nil
	var installed, pkgPath string
	if live {
		o.Units = units(ctx, "")
		if o.Service != "" && !slices.ContainsFunc(o.Units, func(u Unit) bool { return u.Service == o.Service }) {
			o.Units = append(o.Units, units(ctx, o.Service)...)
		}
		if b, e := system.Exec(ctx, "dpkg-query", "-W", "-f=${Status} ${Version}", "ocserv"); e == nil {
			if v, ok := strings.CutPrefix(string(b), "install ok installed "); ok {
				installed = v
			}
		}
		if b, e := system.Exec(ctx, "dpkg-query", "-L", "ocserv"); e == nil {
			for p := range strings.SplitSeq(string(b), "\n") {
				if strings.HasSuffix(p, "/ocserv.conf") && strings.HasPrefix(p, "/etc/") {
					pkgPath = p
					break
				}
			}
		}
	}
	if TunerUnit(o.Service) {
		return nil, fmt.Errorf("not an ocserv instance")
	}
	o.Units = slices.DeleteFunc(slices.Clone(o.Units), func(u Unit) bool {
		return TunerUnit(u.Service) || (u.Service != o.Service && !ocservUnit(u))
	})
	var fallback string
	for _, p := range []string{pkgPath, "/etc/ocserv/ocserv.conf", "/usr/local/etc/ocserv/ocserv.conf", "/opt/ocserv/etc/ocserv.conf"} {
		if p != "" {
			if _, e := os.Stat(filepath.Join(o.Root, p)); !os.IsNotExist(e) {
				fallback = p
				break
			}
		}
	}
	if len(o.Units) == 0 {
		found := fallback != "" || installed != "" || o.Config != "" || o.Service != ""
		if live {
			if _, err := exec.LookPath("ocserv"); err == nil {
				found = true
			}
		}
		if !found {
			return []system.Instance{}, ctx.Err()
		}
		o.Units = []Unit{{Service: o.Service}}
	}
	result := []system.Instance{}
	for _, unit := range o.Units {
		if o.Service != "" && unit.Service != o.Service {
			continue
		}
		i := system.Instance{Service: unit.Service, Active: unit.Active, Installed: installed, Running: "unknown", Settings: map[string]string{}, Checks: map[string]system.Measurement[bool]{}}
		add := func(p string) {
			if p != "" && !slices.Contains(i.Candidates, p) {
				i.Candidates = append(i.Candidates, p)
			}
		}
		add(o.Config)
		add(configArg(unit.Args))
		for _, m := range argRE.FindAllStringSubmatch(unit.ExecStart, -1) {
			add(m[1] + m[2])
		}
		if len(i.Candidates) == 0 {
			add(fallback)
		}
		if len(i.Candidates) > 0 {
			i.Config = i.Candidates[0]
		}
		if i.Config != "" {
			path := filepath.Join(o.Root, i.Config)
			raw, e := system.Read(path)
			if e != nil {
				i.Checks["config"] = system.Missing[bool]("config", e)
			} else {
				i.Checks["config"] = system.Valid("config", true)
				settings(raw, i.Settings)
				for _, key := range []string{"config-per-user", "config-per-group"} {
					if dir := i.Settings[key]; dir != "" {
						files, err := os.ReadDir(filepath.Join(o.Root, dir))
						if err != nil {
							i.Checks[key] = system.Missing[bool](key, err)
							continue
						}
						for _, file := range files {
							if file.Type().IsRegular() {
								data, err := system.Read(filepath.Join(o.Root, dir, file.Name()))
								if err != nil {
									i.Checks[key] = system.Missing[bool](key, fmt.Errorf("override unreadable"))
									continue
								}
								options := map[string]string{}
								settings(data, options)
								for k := range options {
									i.Checks["override."+k] = system.Valid(key, true)
								}
							}
						}
					}
				}
			}
		}
		if live && unit.Active && len(i.Candidates) <= 1 {
			observe(ctx, &i, len(o.Units) == 1, unit.PID)
		}
		result = append(result, i)
	}
	return result, ctx.Err()
}

func settings(raw string, values map[string]string) {
	for line := range strings.SplitSeq(raw, "\n") {
		line, _, _ = strings.Cut(line, "#")
		if strings.HasPrefix(strings.TrimSpace(line), "[") {
			break
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		switch k {
		case "tcp-port", "udp-port", "dpd", "mobile-dpd", "keepalive", "mtu", "output-buffer", "no-udp", "try-mtu-discovery", "switch-to-tcp-timeout", "max-clients", "max-same-clients", "tx-data-per-sec", "rx-data-per-sec", "occtl-socket-file", "config-per-user", "config-per-group":
			values[k] = strings.Trim(strings.TrimSpace(v), "\"")
		}
	}
}

func observe(parent context.Context, i *system.Instance, single bool, pid int) {
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	if i.Service != "" {
		b, e := system.Exec(ctx, "journalctl", "-u", i.Service, "-n", "50", "--no-pager", "-o", "cat")
		if e != nil {
			i.Checks["journal"] = system.Missing[bool]("journal", e)
		} else {
			i.Checks["recent_dtls_error"] = system.Valid("journal", strings.Contains(strings.ToLower(string(b)), "dtls handshake failed"))
		}
	}
	listeners, listenErr := system.Exec(ctx, "ss", "-Hlnptu")
	for _, proto := range []string{"tcp", "udp"} {
		key := proto + "_listening"
		if listenErr != nil {
			i.Checks[key] = system.Missing[bool]("ss", listenErr)
			continue
		}
		i.Checks[key] = listening(string(listeners), proto, i.Settings[proto+"-port"], pid)
	}
	if port, err := strconv.ParseUint(i.Settings["tcp-port"], 10, 16); err == nil && port != 0 && system.Unit(i.Service) {
		raw, err := system.Exec(ctx, "ss", "-HtinpO", "--cgroup", "state", "established", "sport", "=", ":"+strconv.Itoa(int(port)))
		i.Checks["outer_tcp_all_bbr"] = outerBBR(string(raw), i.Service, err)
	}
	args := []string{"--json"}
	if socket := i.Settings["occtl-socket-file"]; socket != "" {
		args = append(args, "--socket-file", socket)
	} else if !single {
		i.Checks["occtl"] = system.Missing[bool]("ambiguous socket", nil)
		return
	}
	args = append(args, "show")
	status, err := system.Exec(ctx, "occtl", append(args, "status")...)
	if err == nil {
		var v map[string]json.RawMessage
		if e := json.Unmarshal(status, &v); e == nil {
			for k, b := range v {
				if strings.EqualFold(k, "version") || strings.EqualFold(k, "server version") {
					var ver string
					if json.Unmarshal(b, &ver) == nil {
						i.Running = ver
					}
				}
			}
		}
	}
	if err != nil {
		i.Checks["occtl_status"] = system.Missing[bool]("occtl", err)
	}
	body, e := system.Exec(ctx, "occtl", append(args, "users")...)
	if e == nil {
		i.Connections, e = ParseUsers(body)
	}
	if e != nil {
		i.Checks["occtl"] = system.Missing[bool]("occtl", e)
		return
	}
	i.Checks["occtl"] = system.Valid("occtl", true)
	for n := range i.Connections {
		if ctx.Err() != nil {
			break
		}
		c := &i.Connections[n]
		id := strconv.Itoa(c.PID)
		if c.Protocol == "unknown" {
			if b, e := system.Exec(ctx, "occtl", append(args, "id", id)...); e == nil {
				if detail, e := ParseUsers(b); e == nil && len(detail) == 1 && detail[0].PID == c.PID {
					c.Protocol = detail[0].Protocol
				}
			}
		}
		raw, e := system.Read("/proc/" + id + "/status")
		if e != nil {
			c.RSS = system.Missing[uint64]("VmRSS", e)
			continue
		}
		for line := range strings.SplitSeq(raw, "\n") {
			if strings.HasPrefix(line, "VmRSS:") {
				f := strings.Fields(line)
				if len(f) >= 2 {
					v, e := strconv.ParseUint(f[1], 10, 64)
					if e == nil {
						c.RSS = system.Valid("VmRSS", v)
					}
				}
			}
		}
	}
}

// ss -O puts the congestion algorithm immediately after the cgroup. DTLS
// also has a TCP control socket, so this check does not infer the data path.
func outerBBR(raw, service string, err error) system.Measurement[bool] {
	unknown := system.Missing[bool]("ss", err)
	if err != nil {
		return unknown
	}
	result := unknown
	for line := range strings.SplitSeq(raw, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 7 || !strings.Contains(fields[4], `("ocserv-worker",pid=`) || !strings.HasPrefix(fields[5], "cgroup:/") || filepath.Base(fields[5]) != service {
			continue
		}
		switch fields[6] {
		case "bbr":
			result = system.Valid("ss", true)
		case "cubic", "reno":
			return system.Valid("ss", false)
		default:
			return unknown
		}
	}
	return result
}

// A port match without process visibility is insufficient for per-instance attribution.
func listening(raw, proto, port string, pid int) system.Measurement[bool] {
	unknown := system.Missing[bool]("ss", nil)
	if pid <= 0 || port == "" || port == "0" {
		return unknown
	}
	hidden := false
	for line := range strings.SplitSeq(raw, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 6 || fields[0] != proto || !strings.HasSuffix(fields[4], ":"+port) {
			continue
		}
		if strings.Contains(line, "pid="+strconv.Itoa(pid)+",") {
			return system.Valid("ss", true)
		}
		if !strings.Contains(line, "pid=") {
			hidden = true
		}
	}
	if hidden {
		return unknown
	}
	return system.Valid("ss", false)
}
