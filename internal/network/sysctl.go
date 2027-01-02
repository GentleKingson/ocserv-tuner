package network

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/GentleKingson/ocserv-tuner/internal/system"
)

const Managed = "90-ocserv-tuner.conf"

type Definition struct {
	Path     string `json:"path"`
	Value    string `json:"value"`
	Source   string `json:"source"` // Empty only when the key has no boot definition.
	Resolved string `json:"resolved,omitempty"`
}

func ResolveSysctl(root, key string) (Definition, error) {
	d := Definition{Path: filepath.Join(root, "etc/sysctl.d", Managed)}
	files := map[string]string{}
	for _, dir := range []string{"etc/sysctl.d", "run/sysctl.d", "usr/local/lib/sysctl.d", "usr/lib/sysctl.d", "lib/sysctl.d"} {
		names, e := os.ReadDir(filepath.Join(root, dir))
		if errors.Is(e, os.ErrNotExist) {
			continue
		}
		if e != nil {
			return d, e
		}
		for _, item := range names {
			if strings.HasSuffix(item.Name(), ".conf") && files[item.Name()] == "" {
				files[item.Name()] = filepath.Join(root, dir, item.Name())
			}
		}
	}
	var names []string
	for name := range files {
		names = append(names, name)
	}
	slices.Sort(names)
	legacy := filepath.Join(root, "etc/sysctl.conf")
	if _, e := os.Stat(legacy); e == nil {
		files["~legacy"] = legacy
		names = append(names, "~legacy")
	} else if !errors.Is(e, os.ErrNotExist) {
		return d, e
	}
	for _, name := range names {
		path := files[name]
		target, e := filepath.EvalSymlinks(path)
		if e != nil {
			return d, e
		}
		if target == os.DevNull {
			if name == Managed {
				return d, fmt.Errorf("managed sysctl file masked")
			}
			continue
		}
		st, e := os.Stat(target)
		if e != nil {
			return d, e
		}
		if !st.Mode().IsRegular() {
			return d, fmt.Errorf("unsupported sysctl file")
		}
		raw, e := system.Read(path)
		if e != nil {
			return d, e
		}
		if name == Managed && (path != d.Path || !strings.HasPrefix(raw, "# managed by ocserv-tuner\n") && raw != "# managed by ocserv-tuner") {
			return d, fmt.Errorf("managed path already occupied")
		}
		for line := range strings.SplitSeq(raw, "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
				continue
			}
			k, v, ok := strings.Cut(line, "=")
			if !ok {
				parts := strings.Fields(line)
				k = parts[0]
				v = strings.Join(parts[1:], " ")
			}
			k = strings.ReplaceAll(strings.TrimPrefix(strings.TrimSpace(k), "-"), "/", ".")
			match, e := filepath.Match(k, key)
			if e != nil {
				return d, e
			}
			if !match {
				continue
			}
			if name > Managed {
				return d, fmt.Errorf("%s shadowed by %s", key, path)
			}
			d.Value = strings.Join(strings.Fields(v), " ")
			d.Source = path
			d.Resolved = target
		}
	}
	return d, nil
}
