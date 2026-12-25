package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func invoke(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, err bytes.Buffer
	c := Run(t.Context(), args, strings.NewReader(""), &out, &err)
	return c, out.String(), err.String()
}

func TestVersionJSON(t *testing.T) {
	code, out, _ := invoke(t, "version", "--json", "--lang", "zh-CN")
	var e struct {
		Schema           int `json:"schema_version"`
		Command          string
		Warnings, Errors []string
	}
	if code != 0 || json.Unmarshal([]byte(out), &e) != nil || strings.Contains(out, "\x1b") || e.Command != "version" || e.Schema != 1 || e.Errors == nil || e.Warnings == nil {
		t.Fatal(code, out)
	}
	if c, _, err := invoke(t, "version", "--bad"); c != 2 || err == "" {
		t.Fatal(c, err)
	}
	if c, s, _ := invoke(t); c != 0 || !strings.Contains(s, "version") {
		t.Fatal(c, s)
	}
}

func TestLanguage(t *testing.T) {
	t.Setenv("LC_ALL", "zh_CN.UTF-8")
	if _, s, _ := invoke(t, "--help"); !strings.Contains(s, "用法") {
		t.Fatal(s)
	}
	if _, s, _ := invoke(t, "--help", "--lang", "en"); !strings.Contains(s, "Usage") {
		t.Fatal(s)
	}
}

func TestNotTerminal(t *testing.T) {
	f, e := os.Open(os.DevNull)
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()
	var out, err bytes.Buffer
	if Run(t.Context(), nil, f, &out, &err) != 0 || !strings.Contains(out.String(), "version") {
		t.Fatal(out.String(), err.String())
	}
}

func TestCommonFlagsFirst(t *testing.T) {
	code, s, _ := invoke(t, "--lang", "zh-CN", "diagnose", "--quick", "--replay", "../system/testdata/limited.json")
	if code != 0 || !strings.Contains(s, "发现问题") {
		t.Fatal(code, s)
	}
}
