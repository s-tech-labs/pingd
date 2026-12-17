// Tests for pingd: command line, help and version output, config validation, the sample config, oneshot and daemon runs, and check timeouts.
//
// Copyright (c) 2026 S-Tech Solutions — https://stech-sol.com
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// syncBuffer is a bytes.Buffer that is safe to read while run writes to it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// runCLI runs the tool in-process, exactly as the binary would with args.
func runCLI(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut syncBuffer
	code = run(context.Background(), args, &out, &errOut)
	return code, out.String(), errOut.String()
}

// writeConfig writes a pingd.json with the given checks and returns its path.
func writeConfig(t *testing.T, checks ...CheckConfig) string {
	t.Helper()
	data, err := json.MarshalIndent(Config{Checks: checks}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return writeRaw(t, string(data))
}

func writeRaw(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "pingd.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func assertContains(t *testing.T, got string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(got, want) {
			t.Errorf("output does not contain %q:\n%s", want, got)
		}
	}
}

func waitFor(t *testing.T, buf *syncBuffer, want string, n int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for strings.Count(buf.String(), want) < n {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %d x %q, output so far:\n%s", n, want, buf.String())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// healthServer answers /healthz with 200 and anything else with 503.
func healthServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			_, _ = w.Write([]byte("ok"))
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// listener returns the address of a TCP port that accepts connections.
func listener(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	return ln.Addr().String()
}

// closedPort returns an address that refuses connections.
func closedPort(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	return addr
}

// wantBanner is the exact output of pingd --version.
const wantBanner = `==> S-Tech Labs / pingd v0.1.1 <==

  Description:  Dead-simple health check daemon. Define checks in JSON, get alerts on failure.
  Repo:         https://github.com/s-tech-labs/pingd
  License:      MIT
  Copyright:    (c) 2026 S-Tech Solutions — https://stech-sol.com

  Part of S-Tech Labs — https://labs.stech-sol.com
`

// pingd --version (or -V) prints the licence banner and exits 0.
func TestVersionFlags(t *testing.T) {
	if Version != "v0.1.1" {
		t.Fatalf("Version = %q, want v0.1.1", Version)
	}
	for _, flag := range []string{"--version", "-V"} {
		code, out, errOut := runCLI(t, flag)
		if code != 0 || errOut != "" {
			t.Fatalf("%s: exit code = %d, stderr = %q; want 0 and no stderr", flag, code, errOut)
		}
		if out != wantBanner {
			t.Errorf("%s printed:\n%s\nwant:\n%s", flag, out, wantBanner)
		}
	}
}

// pingd --help (or -h) lists every option with its short form, the examples
// from the website and the exit codes, in the house layout.
func TestHelpFlags(t *testing.T) {
	for _, flag := range []string{"--help", "-h"} {
		code, out, errOut := runCLI(t, flag)
		if code != 0 || errOut != "" {
			t.Fatalf("%s: exit code = %d, stderr = %q; want 0 and no stderr", flag, code, errOut)
		}
		first := "pingd v0.1.1 — Dead-simple health check daemon. Define checks in JSON, get alerts on failure.\n\n"
		if !strings.HasPrefix(out, first) {
			t.Errorf("%s: help does not start with %q:\n%s", flag, first, out)
		}
		for _, want := range []string{
			"\nUsage:\n  ",
			"\nOptions:\n",
			"\n  -V, --version ",
			"\n  -c, --config ",
			"\n  -1, --oneshot ",
			"\n      --interval ",
			"\n  -h, --help ",
			"\nExamples:\n",
			"\n  pingd --config pingd.json\n",
			"\n  pingd --oneshot\n",
			"\nExit status:\n",
			"\n  2  Usage error (bad option or argument)\n",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("%s: help does not contain %q:\n%s", flag, want, out)
			}
		}
		last := 0
		for _, section := range []string{"\nUsage:\n", "\nOptions:\n", "\nExamples:\n", "\nExit status:\n", "\nManual: "} {
			i := strings.Index(out, section)
			if i < last {
				t.Errorf("%s: section %q is missing or out of order", flag, strings.TrimSpace(section))
			}
			last = i
		}
		if !strings.HasSuffix(out, "\n\nManual: https://labs.stech-sol.com/tools/pingd\n") {
			t.Errorf("%s: help does not end with the Manual line:\n%s", flag, out)
		}
	}
}

// Mistakes on the command line print "pingd: <message>" and a hint on
// stderr, nothing on stdout, and exit 2.
func TestUsageErrors(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--nope"}, "unknown option --nope"},
		{[]string{"-x"}, "unknown option -x"},
		{[]string{"-c"}, "option -c needs a value"},
		{[]string{"--interval"}, "option --interval needs a value"},
		{[]string{"--oneshot=maybe"}, `invalid value "maybe" for --oneshot`},
		{[]string{"extra"}, `unexpected argument "extra"`},
		{[]string{"--interval", "fast"}, `--interval: invalid interval "fast"`},
		{[]string{"--interval", "100ms"}, `--interval: interval "100ms" is shorter than 1s`},
	} {
		code, out, errOut := runCLI(t, tc.args...)
		if code != 2 {
			t.Errorf("%q: exit code = %d, want 2", tc.args, code)
		}
		if out != "" {
			t.Errorf("%q: unexpected stdout %q", tc.args, out)
		}
		want := "pingd: " + tc.want
		if !strings.HasPrefix(errOut, want) || !strings.HasSuffix(errOut, "\nRun 'pingd --help' for usage.\n") {
			t.Errorf("%q: stderr = %q, want %q and the --help hint", tc.args, errOut, want)
		}
	}
}

// flagMessage words the flag package's errors with the documented spelling.
func TestFlagMessage(t *testing.T) {
	for in, want := range map[string]string{
		"flag provided but not defined: -nope":                 "unknown option --nope",
		"flag provided but not defined: -n":                    "unknown option -n",
		"flag needs an argument: -x":                           "option -x needs a value",
		"bad flag syntax: ---x":                                "invalid option ---x",
		`invalid value "x" for flag -count: parse error`:       `invalid value "x" for --count`,
		`invalid value "9e99" for flag -n: value out of range`: `invalid value "9e99" for -n: value out of range`,
		`invalid boolean value "2" for -q: parse error`:        `invalid value "2" for -q`,
		`invalid value "a: for flag -b" for flag -c: bad`:      `invalid value "a: for flag -b" for -c: bad`,
		"something else":                                       "something else",
	} {
		if got := flagMessage(errors.New(in)); got != want {
			t.Errorf("flagMessage(%q) = %q, want %q", in, got, want)
		}
	}
}

// Running pingd with no pingd.json in the current directory writes a sample.
func TestSampleConfigIsWritten(t *testing.T) {
	t.Chdir(t.TempDir())
	code, out, errOut := runCLI(t, "--oneshot")
	if code != 0 {
		t.Fatalf("exit code = %d, stderr: %s", code, errOut)
	}
	assertContains(t, out, "sample config written to pingd.json")

	info, err := os.Stat("pingd.json")
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("sample config mode = %o, want 600", perm)
	}
	cfg, err := loadConfig("pingd.json")
	if err != nil {
		t.Fatalf("sample config does not load: %v", err)
	}
	checks, err := validateChecks(cfg, 0)
	if err != nil || len(checks) != 3 {
		t.Fatalf("sample config is not valid: %d checks, %v", len(checks), err)
	}
	kinds := []string{checks[0].kind, checks[1].kind, checks[2].kind}
	if strings.Join(kinds, ",") != "http,tcp,command" {
		t.Errorf("sample check types = %v", kinds)
	}
}

func TestSampleConfigNeverFollowsSymlink(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	victim := filepath.Join(dir, "victim")
	if err := os.Symlink(victim, "pingd.json"); err != nil {
		t.Skipf("symlinks not supported: %v", err)
	}
	code, _, errOut := runCLI(t, "-1")
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	assertContains(t, errOut, "Error loading config")
	if _, err := os.Lstat(victim); !os.IsNotExist(err) {
		t.Errorf("symlink target was created")
	}
}

// pingd --config pingd.json --oneshot runs every check once.
func TestOneshotAllPassing(t *testing.T) {
	srv := healthServer(t)
	path := writeConfig(t,
		CheckConfig{Name: "web", Type: "http", Target: srv.URL + "/healthz"},
		CheckConfig{Name: "db", Type: "tcp", Target: listener(t)},
		CheckConfig{Name: "true", Type: "command", Target: "true"},
	)
	for _, args := range [][]string{{"--config", path, "--oneshot"}, {"-c", path, "-1"}} {
		code, out, errOut := runCLI(t, args...)
		if code != 0 {
			t.Fatalf("%v: exit code = %d, stderr: %s", args, code, errOut)
		}
		assertContains(t, out, "✔ web ("+srv.URL+"/healthz) - OK", "✔ db (", "✔ true (true) - OK")
		if strings.Contains(out, "FAIL") {
			t.Errorf("%v: unexpected failure:\n%s", args, out)
		}
	}
}

func TestOneshotFailuresRunOnFailure(t *testing.T) {
	srv := healthServer(t)
	path := writeConfig(t,
		CheckConfig{Name: "web", Type: "HTTP", Target: srv.URL + "/down", OnFailure: "echo ALERT web"},
		CheckConfig{Name: "db", Type: "tcp", Target: closedPort(t), OnFailure: "echo ALERT db"},
		CheckConfig{Name: "false", Type: "command", Target: "false", OnFailure: "echo ALERT false >&2"},
		CheckConfig{Name: "ok", Type: "command", Target: "true", OnFailure: "echo ALERT ok"},
	)
	code, out, errOut := runCLI(t, "-c", path, "--oneshot")
	if code != 1 {
		t.Fatalf("exit code = %d, want 1 when a check fails", code)
	}
	assertContains(t, out,
		"✘ web ("+srv.URL+"/down) - FAIL: HTTP 503", "ALERT web",
		"✘ db (", "refused", "ALERT db",
		"✘ false (false) - FAIL: exit status 1",
		"✔ ok (true) - OK",
	)
	assertContains(t, errOut, "ALERT false")
	if strings.Contains(out, "ALERT ok") {
		t.Errorf("on_failure ran for a passing check")
	}
}

func TestCommandCheckDoesNotUseAShell(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "pwned")
	path := writeConfig(t, CheckConfig{Name: "c", Type: "command", Target: "true $(touch " + marker + ")"})
	if code, _, errOut := runCLI(t, "-c", path, "-1"); code != 0 {
		t.Fatalf("exit code = %d, stderr: %s", code, errOut)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Errorf("command target was run through a shell")
	}
}

func TestCommandCheckTimeout(t *testing.T) {
	old := checkTimeout
	checkTimeout = 200 * time.Millisecond
	defer func() { checkTimeout = old }()

	path := writeConfig(t, CheckConfig{Name: "slow", Type: "command", Target: "sleep 5"})
	start := time.Now()
	code, out, _ := runCLI(t, "-c", path, "-1")
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	assertContains(t, out, "✘ slow (sleep 5) - FAIL: timed out after 200ms")
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Errorf("check took %v", elapsed)
	}
}

func TestOnFailureTimeout(t *testing.T) {
	old := onFailureTimeout
	onFailureTimeout = 200 * time.Millisecond
	defer func() { onFailureTimeout = old }()

	path := writeConfig(t, CheckConfig{Name: "f", Type: "command", Target: "false", OnFailure: "sleep 5"})
	start := time.Now()
	code, _, errOut := runCLI(t, "-c", path, "-1")
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	assertContains(t, errOut, "on_failure command for f failed: timed out after 200ms")
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Errorf("on_failure took %v", elapsed)
	}
}

func TestPasswordsInURLsAreNotPrinted(t *testing.T) {
	srv := healthServer(t)
	target := strings.Replace(srv.URL, "http://", "http://monitor:s3cret@", 1) + "/healthz"
	path := writeConfig(t, CheckConfig{Name: "web", Type: "http", Target: target})
	_, out, _ := runCLI(t, "-c", path, "-1")
	assertContains(t, out, "monitor:xxxxx@")
	if strings.Contains(out, "s3cret") {
		t.Errorf("password printed:\n%s", out)
	}
}

// Without --oneshot pingd runs until SIGINT/SIGTERM (ctx cancelled here).
func TestDaemonRunsOnIntervalAndShutsDownPromptly(t *testing.T) {
	path := writeConfig(t,
		CheckConfig{Name: "fast", Type: "command", Target: "true", Interval: "1h"},
		CheckConfig{Name: "hung", Type: "command", Target: "sleep 30", OnFailure: "echo ALERT"},
	)
	ctx, cancel := context.WithCancel(context.Background())
	var out, errOut syncBuffer
	codeCh := make(chan int, 1)
	// --interval overrides the 1h interval in the file.
	go func() { codeCh <- run(ctx, []string{"--config", path, "--interval", "1s"}, &out, &errOut) }()

	waitFor(t, &out, "✔ fast (true) - OK", 2)
	cancel()
	select {
	case code := <-codeCh:
		if code != 0 {
			t.Errorf("exit code = %d, want 0", code)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("pingd did not shut down promptly")
	}
	assertContains(t, out.String(), "pingd: shutting down")
	if strings.Contains(out.String(), "FAIL") || strings.Contains(out.String(), "ALERT") {
		t.Errorf("shutdown was reported as a failure:\n%s", out.String())
	}
}

func TestInvalidConfigIsRejectedAtStartup(t *testing.T) {
	tests := map[string]struct {
		check CheckConfig
		want  string
	}{
		"unknown type":   {CheckConfig{Name: "x", Type: "ping", Target: "a"}, `unknown check type "ping"`},
		"http no scheme": {CheckConfig{Name: "x", Type: "http", Target: "localhost:80"}, "http target must be"},
		"http file url":  {CheckConfig{Name: "x", Type: "http", Target: "file:///etc/passwd"}, "http target must be"},
		"tcp no port":    {CheckConfig{Name: "x", Type: "tcp", Target: "localhost"}, "tcp target must be host:port"},
		"empty command":  {CheckConfig{Name: "x", Type: "command", Target: "  "}, "command target is empty"},
		"bad interval":   {CheckConfig{Name: "x", Type: "command", Target: "true", Interval: "soon"}, `invalid interval "soon"`},
		"zero interval":  {CheckConfig{Name: "x", Type: "command", Target: "true", Interval: "0s"}, "shorter than 1s"},
		"negative":       {CheckConfig{Name: "x", Type: "command", Target: "true", Interval: "-5s"}, "shorter than 1s"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			code, _, errOut := runCLI(t, "-c", writeConfig(t, tt.check), "-1")
			if code != 1 {
				t.Fatalf("exit code = %d, want 1", code)
			}
			assertContains(t, errOut, tt.want)
		})
	}
}

func TestConfigFileErrors(t *testing.T) {
	tests := map[string]struct {
		content string
		want    string
	}{
		"invalid JSON":  {`{"checks": [`, "Error loading config"},
		"unknown field": {`{"checks":[{"name":"x","type":"command","target":"true","on_faliure":"echo"}]}`, `unknown field "on_faliure"`},
		"no checks":     {`{"checks": []}`, "No checks defined"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			code, _, errOut := runCLI(t, "--config", writeRaw(t, tt.content), "--oneshot")
			if code != 1 {
				t.Fatalf("exit code = %d, want 1", code)
			}
			assertContains(t, errOut, tt.want)
		})
	}

	code, _, errOut := runCLI(t, "-c", filepath.Join(t.TempDir(), "missing.json"))
	if code != 1 {
		t.Fatalf("missing file: exit code = %d, want 1", code)
	}
	assertContains(t, errOut, "Error loading config")
}

func TestIntervalOverrideIsValidated(t *testing.T) {
	path := writeConfig(t, CheckConfig{Name: "x", Type: "command", Target: "true"})
	for _, bad := range []string{"fast", "0s", "100ms"} {
		code, _, errOut := runCLI(t, "-c", path, "--interval", bad)
		if code != 2 {
			t.Errorf("--interval %s: exit code = %d, want 2", bad, code)
		}
		assertContains(t, errOut, "--interval")
	}
}

func TestDefaultInterval(t *testing.T) {
	cfg := &Config{Checks: []CheckConfig{{Name: "x", Type: "tcp", Target: "localhost:22"}}}
	checks, err := validateChecks(cfg, 0)
	if err != nil {
		t.Fatal(err)
	}
	if checks[0].interval != 30*time.Second {
		t.Errorf("default interval = %v, want 30s", checks[0].interval)
	}
}
