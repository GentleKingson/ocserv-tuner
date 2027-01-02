package installer

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"

	"github.com/GentleKingson/ocserv-tuner/internal/report"
	"github.com/GentleKingson/ocserv-tuner/internal/system"
	"github.com/GentleKingson/ocserv-tuner/internal/transaction"
	units "github.com/GentleKingson/ocserv-tuner/packaging/systemd"
)

const Binary = "/usr/local/sbin/ocserv-tuner"
const repo = "GentleKingson/ocserv-tuner"

var TrustedKey string
var versionRE = regexp.MustCompile("^v(0|[1-9][0-9]*)[.](0|[1-9][0-9]*)[.](0|[1-9][0-9]*)$")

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

func ctl(ctx context.Context, args ...string) error {
	_, e := system.Exec(ctx, "systemctl", args...)
	return e
}

func checksum(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }

func save(path string, data []byte, mode os.FileMode) error {
	f, e := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if e != nil {
		return e
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if _, e = f.Write(data); e != nil {
		f.Close()
		return e
	}
	if e = f.Chmod(mode); e != nil {
		f.Close()
		return e
	}
	if e = f.Sync(); e != nil {
		f.Close()
		return e
	}
	if e = f.Close(); e != nil {
		return e
	}
	return os.Rename(tmp, path)
}

func VerifyUpdate(pub ed25519.PublicKey, sums, sig []byte, asset string, r io.Reader) error {
	if len(pub) != ed25519.PublicKeySize || !ed25519.Verify(pub, sums, sig) {
		return fmt.Errorf("untrusted manifest")
	}
	if !regexp.MustCompile("^ocserv-tuner-v[0-9]+[.][0-9]+[.][0-9]+-linux-(amd64|arm64)[.]tar[.]gz$").MatchString(asset) {
		return fmt.Errorf("wrong platform")
	}
	h, e := digest(asset, bytes.NewReader(sums))
	if e != nil {
		return e
	}
	b, e := io.ReadAll(io.LimitReader(r, maxAsset+1))
	if e != nil {
		return e
	}
	if len(b) > maxAsset || checksum(b) != h {
		return fmt.Errorf("invalid archive digest")
	}
	return nil
}
func newer(tag, current string) bool {
	if !versionRE.MatchString(tag) || !versionRE.MatchString(current) {
		return false
	}
	x, y := strings.Split(tag[1:], "."), strings.Split(current[1:], ".")
	for i := range x {
		a, e := strconv.ParseUint(x[i], 10, 32)
		b, f := strconv.ParseUint(y[i], 10, 32)
		if e != nil || f != nil {
			return false
		}
		if a != b {
			return a > b
		}
	}
	return false
}
func extract(raw []byte, tag string) ([]byte, error) {
	z, e := gzip.NewReader(bytes.NewReader(raw))
	if e != nil {
		return nil, e
	}
	defer z.Close()
	t := tar.NewReader(z)
	var exe []byte
	schema := false
	for {
		h, e := t.Next()
		if e == io.EOF {
			break
		}
		if e != nil {
			return nil, e
		}
		if h.Typeflag != tar.TypeReg || h.Size > 64<<20 {
			return nil, fmt.Errorf("unsafe archive")
		}
		b, e := io.ReadAll(t)
		if e != nil {
			return nil, e
		}
		switch h.Name {
		case "ocserv-tuner":
			if exe != nil {
				return nil, fmt.Errorf("duplicate executable")
			}
			exe = b
		case "SCHEMA":
			schema = string(b) == "1 "+tag+" linux "+runtime.GOARCH+"\n"
		}
	}
	if !schema || len(exe) == 0 {
		return nil, fmt.Errorf("incompatible history or protocol")
	}
	return exe, nil
}
func standalone(ctx context.Context) error {
	path, e := os.Executable()
	if e != nil || path != Binary {
		return fmt.Errorf("manage this copy with its original installer")
	}
	if _, e = system.Exec(ctx, "dpkg-query", "-S", Binary); e == nil {
		return fmt.Errorf("use package manager")
	}
	return nil
}
func Update(ctx context.Context, tag string, check bool) (string, error) {
	der, e := base64.StdEncoding.DecodeString(TrustedKey)
	if e != nil {
		return "", e
	}
	key, e := x509.ParsePKIXPublicKey(der)
	pub, ok := key.(ed25519.PublicKey)
	if e != nil || !ok {
		return "", fmt.Errorf("no trusted Ed25519 release key configured")
	}
	if tag == "" {
		tag, e = latest(ctx, repo)
		if e != nil {
			return "", e
		}
	}
	if !versionRE.MatchString(tag) {
		return "", fmt.Errorf("invalid version")
	}
	name, e := AssetName(tag, runtime.GOOS, runtime.GOARCH)
	if e != nil {
		return "", e
	}
	sums, e := download(ctx, repo, tag, "SHA256SUMS", 1<<20)
	if e != nil {
		return "", e
	}
	sig, e := download(ctx, repo, tag, "SHA256SUMS.sig", 64)
	if e != nil || !ed25519.Verify(pub, sums, sig) {
		return "", fmt.Errorf("release signature invalid")
	}
	raw, e := download(ctx, repo, tag, name, maxAsset)
	if e != nil {
		return "", e
	}
	if e = VerifyUpdate(pub, sums, sig, name, bytes.NewReader(raw)); e != nil {
		return "", e
	}
	next, e := extract(raw, tag)
	if e != nil {
		return "", e
	}
	if check {
		return tag, nil
	}
	if !newer(tag, report.Version) {
		return "", fmt.Errorf("not a newer stable release")
	}
	return tag, Maintenance(func() error {
		if e := standalone(ctx); e != nil {
			return e
		}
		old, e := transaction.Capture(Binary)
		if e != nil {
			return e
		}
		if e = save(Binary+".previous", old.Data, 0755); e != nil {
			return e
		}
		return transaction.Replace(Binary, old, next)
	})
}
func canRemove(queue, dependency bool) error {
	if queue || dependency {
		return fmt.Errorf("service still requires executable, use --retain-components or restore first")
	}
	return nil
}
func ownedGuard(raw string) bool {
	var lines []string
	for line := range strings.SplitSeq(raw, "\n") {
		if strings.TrimSpace(line) != "" {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, "\n") == "[Unit]\nAfter=ocserv-tuner-recovery.service\n[Service]\nExecStartPre=/usr/local/sbin/ocserv-tuner recover --startup-check ocserv.service"
}
func restoreOptions(allow bool) (transaction.Adapter, transaction.Options) {
	return transaction.Adapter{Root: "/", Run: system.Exec, AllowRestart: allow}, transaction.Options{Authorized: true, AlternateAccess: true, AllowRestart: allow}
}
func Uninstall(ctx context.Context, restore bool) error {
	return UninstallWithRestart(ctx, restore, false)
}
func UninstallWithRestart(ctx context.Context, restore, allow bool) error {
	if e := standalone(ctx); e != nil {
		return e
	}
	if restore {
		s, e := transaction.Open(transaction.DefaultRoot)
		if e != nil {
			return e
		}
		p, e := s.RestorePlan(ctx, "baseline", false)
		if e != nil {
			return e
		}
		if len(p.Operations) > 0 {
			a, o := restoreOptions(allow)
			s.Runtime = a.Runtime()
			id, e := s.Apply(ctx, p, o)
			if e != nil {
				return e
			}
			return fmt.Errorf("restore %s awaiting confirmation, verify access and confirm before retrying uninstall", id)
		}
	}
	return Maintenance(func() error {
		_, e := os.Stat(transaction.DefaultRoot + "/queue.json")
		if !os.IsNotExist(e) {
			return canRemove(true, false)
		}
		dir := "/etc/systemd/system/"
		owned := map[string]bool{}
		entries, e := units.Files.ReadDir(".")
		if e != nil {
			return e
		}
		for _, f := range entries {
			path := dir + f.Name()
			raw, e := os.ReadFile(path)
			if os.IsNotExist(e) {
				continue
			}
			if e != nil {
				return e
			}
			original, e := units.Files.ReadFile(f.Name())
			if e != nil || !bytes.Equal(raw, original) {
				return canRemove(false, true)
			}
			owned[path] = true
		}
		guard := dir + "ocserv.service.d/80-ocserv-tuner-guard.conf"
		if b, e := os.ReadFile(guard); e == nil && ownedGuard(string(b)) {
			owned[guard] = true
		}
		e = filepath.WalkDir(dir, func(p string, f os.DirEntry, e error) error {
			if e != nil {
				return e
			}
			if owned[p] || !f.Type().IsRegular() {
				return nil
			}
			b, e := os.ReadFile(p)
			if e != nil {
				return e
			}
			return canRemove(false, bytes.Contains(b, []byte(Binary+" ")))
		})
		if e != nil {
			return e
		}
		for p := range owned {
			if strings.HasSuffix(p, ".service") && !strings.Contains(p, "@") {
				if e = ctl(ctx, "disable", filepath.Base(p)); e != nil {
					return e
				}
			}
			if e = os.Remove(p); e != nil {
				return e
			}
		}
		if e = ctl(ctx, "daemon-reload"); e != nil {
			return e
		}
		return os.Remove(Binary)
	})
}
