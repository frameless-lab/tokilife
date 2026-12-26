package main

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestFormatVersionLine(t *testing.T) {
	origVersion, origCommit, origBuildTime := version, commit, buildTime
	t.Cleanup(func() {
		version, commit, buildTime = origVersion, origCommit, origBuildTime
	})

	version, commit, buildTime = "dev", "none", ""
	if got := formatVersionLine(); got != "tokilife dev" {
		t.Fatalf("default formatVersionLine() = %q, want %q", got, "tokilife dev")
	}

	version, commit, buildTime = "1.2.0", "abc1234", "2026-12-25T00:00:00Z"
	want := "tokilife 1.2.0 (commit=abc1234, built=2026-12-25T00:00:00Z)"
	if got := formatVersionLine(); got != want {
		t.Fatalf("full formatVersionLine() = %q, want %q", got, want)
	}

	version, commit, buildTime = "", "none", ""
	if got := formatVersionLine(); got != "tokilife dev" {
		t.Fatalf("empty formatVersionLine() = %q, want %q", got, "tokilife dev")
	}
}

func TestCLIVersionFlags(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "tokilife-version-test.exe")
	build := exec.Command("go", "build", "-mod=readonly", "-ldflags=-X main.version=1.2.0-test", "-o", bin, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build failed: %v\n%s", err, out)
	}

	for _, arg := range []string{"version", "--version", "-v"} {
		out, err := exec.Command(bin, arg).CombinedOutput()
		if err != nil {
			t.Fatalf("tokilife %s failed: %v\n%s", arg, err, out)
		}
		got := strings.TrimSpace(string(out))
		if got != "tokilife 1.2.0-test" {
			t.Fatalf("tokilife %s output = %q, want %q", arg, got, "tokilife 1.2.0-test")
		}
	}
}
