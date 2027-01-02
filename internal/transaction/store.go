package transaction

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/GentleKingson/ocserv-tuner/internal/tuning"
)

const DefaultRoot = "/var/lib/ocserv-tuner"

type ID string

func NewID(prefix string) ID { return ID(prefix + "-" + strings.ToLower(rand.Text())) }

func validID(id ID) bool {
	return len(id) > 0 && len(id) < 100 && strings.Trim(string(id), "abcdefghijklmnopqrstuvwxyz0123456789-") == ""
}

type Store struct {
	Runtime      *Runtime
	Root         string
	lockPath     string
	syncStateDir func(string) error
}

func mkdir(dir string) error {
	st, e := os.Lstat(dir)
	if errors.Is(e, os.ErrNotExist) {
		if e = os.Mkdir(dir, 0700); e == nil {
			return syncDir(filepath.Dir(dir))
		}
		if !errors.Is(e, os.ErrExist) {
			return e
		}
		st, e = os.Lstat(dir)
	}
	if e != nil {
		return e
	}
	if !st.IsDir() || st.Mode().Perm() != 0700 {
		return fmt.Errorf("expected private directory %s", dir)
	}
	return nil
}

func Open(root string) (*Store, error) {
	root = filepath.Clean(root)
	if !filepath.IsAbs(root) {
		return nil, fmt.Errorf("absolute root required")
	}
	if e := mkdir(root); e != nil {
		return nil, e
	}
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	for _, d := range []string{"transactions", "snapshots", "history", "reports", "baseline", "packages"} {
		if e := mkdir(filepath.Join(root, d)); e != nil {
			return nil, e
		}
	}
	lock := root
	if root == DefaultRoot {
		lock = "/run/ocserv-tuner"
		if e := mkdir(lock); e != nil {
			return nil, e
		}
	}
	return &Store{Root: root, lockPath: filepath.Join(lock, "tuner.lock"), syncStateDir: syncDir}, nil
}

type diskRecord struct {
	Schema int
	Digest string
	Data   json.RawMessage
}

func save(path string, item any) error {
	return saveSynced(path, item, syncDir)
}

func saveSynced(path string, item any, syncParent func(string) error) error {
	raw, e := json.Marshal(item)
	if e != nil {
		return e
	}
	b, e := json.Marshal(diskRecord{1, fmt.Sprintf("%x", sha256.Sum256(raw)), raw})
	if e != nil {
		return e
	}
	old, e := Capture(path)
	if e != nil {
		return e
	}
	if old.Exists && (old.Path != path || old.Mode.Perm() != 0600) {
		return fmt.Errorf("unsafe state path %s", path)
	}
	return replace(path, old, b, writeAll, syncParent)
}

var ErrIntegrity = errors.New("invalid state checksum or schema")

func load(path string, item any) error {
	img, e := Capture(path)
	if e != nil {
		return e
	}
	if !img.Exists {
		return os.ErrNotExist
	}
	var r diskRecord
	if img.Path != path || img.Mode.Perm() != 0600 || json.Unmarshal(img.Data, &r) != nil || r.Schema != 1 || r.Digest != fmt.Sprintf("%x", sha256.Sum256(r.Data)) {
		return ErrIntegrity
	}
	d := json.NewDecoder(bytes.NewReader(r.Data))
	d.DisallowUnknownFields()
	return d.Decode(item)
}

type Snapshot struct {
	ID                ID
	Created           time.Time
	Manual, Protected bool
	Operations        []tuning.Operation
	Images            map[string]FileImage
}

func (s *Store) snapPath(id ID) string {
	if id == "baseline" {
		return filepath.Join(s.Root, "baseline", "original.json")
	}
	return filepath.Join(s.Root, "snapshots", string(id)+".json")
}

func (s *Store) SaveSnapshot(x Snapshot) error {
	if !validID(x.ID) {
		return ErrIntegrity
	}
	return save(s.snapPath(x.ID), x)
}

func (s *Store) LoadSnapshot(id ID) (Snapshot, error) {
	var x Snapshot
	if !validID(id) {
		return x, ErrIntegrity
	}
	if e := load(s.snapPath(id), &x); e != nil {
		return x, e
	}
	if x.ID != id {
		return x, ErrIntegrity
	}
	return x, nil
}

func (s *Store) ListSnapshots() ([]ID, error) {
	items, e := os.ReadDir(filepath.Join(s.Root, "snapshots"))
	if e != nil {
		return nil, e
	}
	var ids []ID
	for _, item := range items {
		if id, ok := strings.CutSuffix(item.Name(), ".json"); ok {
			ids = append(ids, ID(id))
		}
	}
	return ids, nil
}

func (s *Store) baseline(ops []tuning.Operation) error {
	b, e := s.LoadSnapshot("baseline")
	if errors.Is(e, os.ErrNotExist) {
		b = Snapshot{ID: "baseline", Created: time.Now().UTC(), Protected: true}
	} else if e != nil {
		return e
	}
	for _, op := range ops {
		// Trial journals retain the tunnel image. Keeping a transient interface in
		// the host baseline would block future snapshots after disconnect.
		if op.Kind == "qdisc" && op.Scope.Identity != "" {
			continue
		}
		if !slices.ContainsFunc(b.Operations, func(old tuning.Operation) bool { return old.Identity() == op.Identity() }) {
			b.Operations = append(b.Operations, op)
		}
	}
	return s.SaveSnapshot(b)
}

func (s *Store) Prune(now time.Time) error {
	ids, e := s.ListSnapshots()
	if e != nil {
		return e
	}
	var auto []Snapshot
	for _, id := range ids {
		x, e := s.LoadSnapshot(id)
		if e != nil {
			return e
		}
		if !x.Manual && !x.Protected {
			auto = append(auto, x)
		}
	}
	slices.SortFunc(auto, func(a, b Snapshot) int { return b.Created.Compare(a.Created) })
	for _, x := range auto[min(len(auto), 20):] {
		if e = os.Remove(s.snapPath(x.ID)); e != nil {
			return e
		}
	}
	if e = syncDir(filepath.Join(s.Root, "snapshots")); e != nil {
		return e
	}
	for sub, days := range map[string]int{"history": 90, "reports": 30} {
		dir := filepath.Join(s.Root, sub)
		items, e := os.ReadDir(dir)
		if e != nil {
			return e
		}
		for _, item := range items {
			if !strings.HasSuffix(item.Name(), ".json") || !item.Type().IsRegular() {
				continue
			}
			st, e := item.Info()
			if e != nil {
				return e
			}
			if st.ModTime().Before(now.AddDate(0, 0, -days)) {
				if e = os.Remove(filepath.Join(dir, item.Name())); e != nil {
					return e
				}
			}
		}
		if e = syncDir(dir); e != nil {
			return e
		}
	}
	return nil
}
