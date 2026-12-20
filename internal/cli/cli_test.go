package cli

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

func runCLI(args ...string) (int, string, string) {
	var out, errBuf bytes.Buffer
	code := Run(args, &out, &errBuf)
	return code, out.String(), errBuf.String()
}

func TestVersionAndHelp(t *testing.T) {
	code, out, _ := runCLI("version")
	if code != 0 || !strings.Contains(out, "GoogleNotCN") {
		t.Fatalf("version: code=%d out=%q", code, out)
	}
	code, out, _ = runCLI("--help")
	if code != 0 || !strings.Contains(out, "--regions=JP/Osaka") || !strings.Contains(out, "/opt/GoogleNotCN") {
		t.Fatalf("help: code=%d out=%q", code, out)
	}
	for _, want := range []string{"public IPv4", "IPv6 follows", "default route", "default both", "--devices=N", "default 5"} {
		if !strings.Contains(out, want) {
			t.Errorf("help missing %q", want)
		}
	}
	if strings.Contains(out, "daemon") || strings.Contains(out, "probe") {
		t.Fatalf("help must not advertise removed daemon/probe commands: %q", out)
	}
}

func TestUsageErrors(t *testing.T) {
	cases := [][]string{
		{},
		{"nope"},
		{"daemon"},
		{"probe"},
		{"run", "--regions=JP/Osaka", "--fast"},
		{"run", "--once", "--actions=-1"},
		{"run", "--once", "--devices=0"},
		{"run", "--once", "--devices=9"},
		{"run", "--once", "--devices=-1"},
		{"run", "--ip-version=ipv5"},
		{"run", "--regions=JP/Osaka,US/Fremont"},
		{"run", "--regions=JP/Osaka", "--region=US/Fremont"},
		{"run", "--regions=JP/Osaka", "extra"},
		{"sync", "--ip-version=bad"},
		{"regions", "--bogus"},
	}
	for _, args := range cases {
		code, _, errOut := runCLI(args...)
		if code != 2 {
			t.Errorf("args %v: code=%d stderr=%q, want usage exit 2", args, code, errOut)
		}
		if errOut == "" {
			t.Errorf("args %v: empty stderr", args)
		}
	}
}

func TestRegionsHelpDoesNotTouchData(t *testing.T) {
	code, out, errOut := runCLI("regions", "--help")
	if code != 0 || !strings.Contains(out+errOut, "ip-version") {
		// flag.ContinueOnError prints usage to stderr before returning ErrHelp.
		t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
	}
}

func TestResolveFamiliesAndStateDir(t *testing.T) {
	fs, _, err := resolveFamilies("both", "")
	if err != nil || len(fs) != 2 {
		t.Fatalf("both: %v %v", fs, err)
	}
	v4, _, err := resolveFamilies("ipv4", "")
	if err != nil || len(v4) != 1 || v4[0] != "ipv4" {
		t.Fatalf("ipv4: %v %v", v4, err)
	}
	if _, _, err := resolveFamilies("both", "no-such-interface-xyz"); err == nil {
		t.Fatal("missing interface should fail")
	}
	dir := filepath.Join(t.TempDir(), "state")
	if got := resolveStateDir(dir); got != dir {
		t.Fatalf("state dir = %q", got)
	}
}
