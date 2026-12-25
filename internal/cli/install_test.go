package cli

import (
	"bytes"
	"github.com/GentleKingson/ocserv-tuner/internal/installer"
	"os"
	"testing"
)

func TestResumeExternalEdit(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/draft"
	config := dir + "/config"
	if e := os.WriteFile(config, []byte("base"), 0600); e != nil {
		t.Fatal(e)
	}
	d := installer.Draft{Config: config, Version: "1", Account: "secret", Step: 5}
	if e := installer.SaveDraft(path, d); e != nil {
		t.Fatal(e)
	}
	raw, _ := os.ReadFile(path)
	if bytes.Contains(raw, []byte("secret")) {
		t.Fatal("secret persisted")
	}
	if e := os.WriteFile(config, []byte("new"), 0600); e != nil {
		t.Fatal(e)
	}
	if e := installer.SaveDraft(path, d); e == nil {
		t.Fatal("interactive save accepted external edit")
	}
	if _, e := installer.Resume(t.Context(), path); e == nil {
		t.Fatal("changed config")
	}
	if e := os.WriteFile(path, []byte("{}"), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e := installer.Resume(t.Context(), path); e == nil {
		t.Fatal("bad draft")
	}
}
func TestConflictingUpgrade(t *testing.T) {
	for _, args := range [][]string{{"--restore", "--check", "--yes", "--allow-restart"}, {"--restore", "--download-only"}, {"--manage", "--resume"}} {
		if _, e := options(args, os.Stderr); e == nil {
			t.Fatal(args)
		}
	}
}

func TestMaintenanceFlagScope(t *testing.T) {
	for _, cmd := range []string{"uninstall", "install", "upgrade", "migrate", "update"} {
		if validAction(cmd, packageOptions{restore: true, check: true, yes: true}) == nil {
			t.Fatal(cmd)
		}
	}
	if validAction("uninstall", packageOptions{check: true, yes: true}) == nil {
		t.Fatal("uninstall --check must never remove")
	}
	if validAction("uninstall", packageOptions{restore: true, yes: true}) == nil {
		t.Fatal("missing alternate access")
	}
}
