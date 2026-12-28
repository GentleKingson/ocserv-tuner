package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestMeasurementBlock(t *testing.T) {
	dir := t.TempDir()
	driver, out := filepath.Join(dir, "driver"), filepath.Join(dir, "out")
	if err := os.WriteFile(driver, []byte("#!/bin/bash\necho \"$1 $2 $ECHO_PHASE_MS\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if b, err := exec.Command("bash", "../autotune-pairs.sh", out, "1", "40", driver, "--blocks").CombinedOutput(); err != nil {
		t.Fatal(err, string(b))
	}
	read := func(path string) string {
		b, err := os.ReadFile(filepath.Join(out, path))
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(b))
	}
	order := read("order")
	if strings.Contains(order, "\n") || !strings.HasPrefix(order, "1 40 ") {
		t.Fatal(order)
	}
	modes := strings.Fields(order)[2:]
	slices.Sort(modes)
	if strings.Join(modes, " ") != "observe off on prepare" {
		t.Fatal(order)
	}
	phase := strings.TrimPrefix(read("phases"), "1 ")
	if v, err := strconv.Atoi(phase); err != nil || v < 0 || v >= 200 {
		t.Fatal(phase)
	}
	for _, mode := range modes {
		if got := read("1-" + mode + ".log"); got != mode+" 40 "+phase {
			t.Fatal(got)
		}
	}
}

func TestDiagnosticRates(t *testing.T) {
	dir := t.TempDir()
	driver, out := filepath.Join(dir, "driver"), filepath.Join(dir, "rates")
	if err := os.WriteFile(driver, []byte("#!/bin/bash\necho \"$ALGO $STREAMS $CAP $LOWAT $*\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if b, err := exec.Command("bash", "../autotune-rates.sh", out, driver, "cubic", "12", "1800001").CombinedOutput(); err != nil {
		t.Fatal(err, string(b))
	}
	for pct, cap := range map[string]string{"0": "0", "98": "1764008", "95": "1710008", "90": "1620008"} {
		b, err := os.ReadFile(filepath.Join(out, pct+".log"))
		if err != nil || string(b) != "cubic 12 "+cap+" 0 on 65\n" {
			t.Fatalf("%s%%: %s (%v)", pct, b, err)
		}
	}
}

func TestNetemLimit(t *testing.T) {
	// Exercise the real shell entry point without privileges or network writes.
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	mock := `#!/bin/bash
printf '%s ' "$@" >> "$LINK_TEST_LOG"
printf '\n' >> "$LINK_TEST_LOG"
if [[ $4 == readlink ]]; then printf 'net:[test]\n'; fi
exit 0
`
	if err := os.WriteFile(filepath.Join(dir, "ip"), []byte(mock), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("LINK_TEST_LOG", log)
	for _, tc := range []struct {
		name, args, limit string
	}{
		{"legacy", "rx eth0 2000 80 0 1", "1015"},
		{"one_optional", "rx eth0 2000 80 0 1 1000", "1021"},
		{"explicit_cache", "rx eth0 2000 80 0 1 1000 200", "221"},
		{"no_cache", "rx eth0 2000 80 0 1 1000 0", "21"},
		{"quarter_bdp", "rx eth0 2000 80 0 1 1500 quarter:81123", "19"},
		{"one_bdp_exact", "rx eth0 2000 80 0 1 1500 one:78000", "28"},
		{"three_bdp_round_once", "rx eth0 2000 80 0 1 1500 three:81123", "56"},
		{"zero_rtt", "rx eth0 2000 80 0 1 1500 one:0", ""},
		{"bdp_too_large", "rx eth0 1000000 80 0 1 1500 three:999999999", ""},
		{"zero_delay", "rx eth0 256 0 0 1 1500 0", "1"},
		{"round_up", "rx eth0 256 1 20 999999999 1500 0", "2"},
		{"max_link", "rx eth0 1000000 500 0 1", "42668"},
		{"small_packets", "rx eth0 1000000 500 0 1 512 0", "122072"},
		{"max_packet", "rx eth0 1000000 500 0 1 65535 0", "955"},
		{"packet_cap", "rx eth0 1000000 500 0 1 1 0", ""},
		{"memory_cap", "rx eth0 1000000 500 0 1 64 0", ""},
		{"cache_cap", "rx eth0 256 0 0 1 1500 1000000", ""},
		{"cache_memory", "rx eth0 256 0 0 1 65535 5000", ""},
		{"too_many_args", "rx eth0 2000 80 0 1 1500 10 1", ""},
		{"too_few_args", "rx eth0 2000 80 0", ""},
		{"zero_packet", "rx eth0 2000 80 0 1 0", ""},
		{"large_packet", "rx eth0 2000 80 0 1 65536", ""},
		{"negative_cache", "rx eth0 2000 80 0 1 1500 -1", ""},
		{"octal_packet", "rx eth0 2000 80 0 1 0100", ""},
		{"octal_cache", "rx eth0 2000 80 0 1 1500 010", ""},
		{"huge_integer", "rx eth0 2000 80 0 1 1500 999999999999999999999", ""},
		{"arithmetic_injection", "rx eth0 2000 80 0 1 1+1", ""},
		{"rate_outside_range", "rx eth0 1000001 500 0 1", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(log, nil, 0600); err != nil {
				t.Fatal(err)
			}
			args := append([]string{"../autotune-link.sh"}, strings.Fields(tc.args)...)
			output, err := exec.Command("bash", args...).CombinedOutput()
			calls, readErr := os.ReadFile(log)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if tc.limit == "" {
				if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 2 || len(calls) != 0 {
					t.Fatalf("err=%v, output=%s, calls=%s", err, output, calls)
				}
				return
			}
			if err != nil || !strings.Contains(string(calls), "root netem limit "+tc.limit+" delay ") || strings.Contains(string(calls), " del ") {
				t.Fatalf("err=%v, output=%s, calls=%s", err, output, calls)
			}
		})
	}
}
