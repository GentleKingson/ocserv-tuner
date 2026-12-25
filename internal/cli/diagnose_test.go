package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GentleKingson/ocserv-tuner/internal/system"
)

func TestPassiveDiagnosis(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"ip", "ss", "tc", "systemctl", "ping", "curl", "occtl", "sysctl"} {
		if e := os.WriteFile(filepath.Join(root, name), []byte("#!/bin/sh\n/bin/echo called >"+root+"/called\n"), 0700); e != nil {
			t.Fatal(e)
		}
	}
	t.Setenv("PATH", root)
	base := []string{"diagnose", "--quick", "--json", "--replay", "../system/testdata/limited.json"}
	code, out, err := invoke(t, base...)
	if code != 0 || !json.Valid([]byte(out)) || !strings.Contains(out, "OCS-001") {
		t.Fatal(code, out, err)
	}
	if c, _, _ := invoke(t, append(base, "--fail-on", "high")...); c != 11 {
		t.Fatal(c)
	}
	if c, s, _ := invoke(t, append(base, "--redact")...); c != 0 || strings.Contains(s, "example.org") || strings.Contains(s, "192.0.2.1") {
		t.Fatal(c, s)
	}
	if c, s, _ := invoke(t, append(base, "--module", "host")...); c != 0 || strings.Contains(s, "OCS-001") {
		t.Fatal(c, s)
	}
	if _, e := os.Stat(filepath.Join(root, "called")); !os.IsNotExist(e) {
		t.Fatal("external command")
	}
}

func TestDiagnosticOutput(t *testing.T) {
	replay := "../system/testdata/limited.json"
	for _, args := range [][]string{{"diagnose", "--watch", "-2s"}, {"diagnose", "--module", "xx"}, {"diagnose", "--fail-on", "foo"}, {"diagnose", "--quick", "--watch", "1s"}, {"status", "--bogus"}} {
		if c, _, _ := invoke(t, args...); c != 2 {
			t.Fatal(args, c)
		}
	}
	code, s, _ := invoke(t, "diagnose", "--lang", "zh-CN", "--format", "markdown", "--replay", replay, "--check", "dtls")
	if code != 0 || !strings.Contains(s, "DTLS") || !strings.Contains(s, "#") || strings.Contains(s, "example.org") {
		t.Fatal(code, s)
	}
	if c, s, _ := invoke(t, "status", "--replay", replay); c != 0 || !strings.Contains(s, "Debian 13") {
		t.Fatal(s)
	}
}

func TestMenu(t *testing.T) {
	var out bytes.Buffer
	cmd, check, err := menu(strings.NewReader("3\n10\n"), &out, true)
	if err != nil || cmd != "diagnose" || check != "dtls" || !strings.Contains(out.String(), "12") {
		t.Fatal(cmd, check, out.String())
	}
}

func TestReportEdges(t *testing.T) {
	for _, args := range [][]string{{"diagnose", "--bad", "--json"}, {"diagnose", "--format", "json", "--watch", "-1s"}, {"--json", "version"}} {
		_, s, _ := invoke(t, args...)
		if !json.Valid([]byte(s)) {
			t.Errorf("%v: %s", args, s)
		}
	}
	if c, _, _ := invoke(t, "diagnose", "--watch", "0s"); c != Invalid {
		t.Errorf("zero duration: %d", c)
	}
	if c, out, _ := invoke(t, "status", "--lang", "zh-CN", "--replay", "../system/testdata/limited.json"); c != 0 || strings.Contains(out, "连接 0") || !strings.Contains(out, "未知") {
		t.Error(out)
	}
}

func TestFilteredGrade(t *testing.T) {
	b, err := os.ReadFile("../system/testdata/limited.json")
	if err != nil {
		t.Fatal(err)
	}
	var s system.Snapshot
	if err = json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	s.Deltas["cpu.total"] = system.Valid("cpu", uint64(100))
	s.Deltas["cpu.steal"] = system.Valid("cpu", uint64(60))
	b, err = json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "replay")
	if err = os.WriteFile(p, b, 0600); err != nil {
		t.Fatal(err)
	}
	c, out, _ := invoke(t, "diagnose", "--module", "ocserv", "--json", "--replay", p)
	if c != 0 || strings.Contains(out, "\"host\":\"A\"") {
		t.Fatal(c, "excluded module marked healthy")
	}
}

func TestReplayOwnOutput(t *testing.T) {
	c, s, _ := invoke(t, "status", "--json", "--replay", "../system/testdata/limited.json")
	if c != 0 {
		t.Fatal(s)
	}
	p := filepath.Join(t.TempDir(), "report.json")
	if err := os.WriteFile(p, []byte(s), 0600); err != nil {
		t.Fatal(err)
	}
	c, out, err := invoke(t, "diagnose", "--json", "--replay", p)
	if c != 0 || !strings.Contains(out, "OCS-001") {
		t.Fatal(c, out, err)
	}
}
