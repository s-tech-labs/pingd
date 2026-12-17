// pingd — Dead-simple health check daemon. Define checks in JSON, get alerts on failure.
//
// Copyright (c) 2026 S-Tech Solutions — https://stech-sol.com
// SPDX-License-Identifier: MIT
// https://github.com/s-tech-labs/pingd · https://labs.stech-sol.com/tools/pingd

// Command pingd runs HTTP, TCP and command health checks from a JSON config
// on an interval and runs an alert command when a check fails.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	toolName    = "pingd"
	description = "Dead-simple health check daemon. Define checks in JSON, get alerts on failure."
)

// Version is the release version; the banner and help are built from it.
var Version = "v0.1.1"

const (
	defaultConfigPath = "pingd.json"
	defaultInterval   = 30 * time.Second
	minInterval       = time.Second
)

// Upper bounds so a hung endpoint or command cannot stall a check loop.
var (
	checkTimeout     = 10 * time.Second
	onFailureTimeout = 30 * time.Second
)

type CheckConfig struct {
	Name      string `json:"name"`
	Type      string `json:"type"`
	Target    string `json:"target"`
	Interval  string `json:"interval"`
	OnFailure string `json:"on_failure"`
}

type Config struct {
	Checks []CheckConfig `json:"checks"`
}

// check is a validated CheckConfig.
type check struct {
	CheckConfig
	kind     string
	interval time.Duration
	display  string // target with any URL password redacted
}

// httpClient does not reuse connections, so every check opens a new one.
var httpClient = &http.Client{
	Transport: &http.Transport{
		Proxy:             http.ProxyFromEnvironment,
		DisableKeepAlives: true,
	},
}

// lockedWriter serialises writes from concurrent checks.
type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

// run executes the command line and returns the process exit code.
// Cancelling ctx (SIGINT/SIGTERM) shuts the daemon down.
func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet(toolName, flag.ContinueOnError)
	// run prints help and errors itself, in the house format.
	fs.SetOutput(io.Discard)
	var showVersion bool
	fs.BoolVar(&showVersion, "version", false, "Show version and license")
	fs.BoolVar(&showVersion, "V", false, "Show version and license (shorthand)")
	var configPath string
	fs.StringVar(&configPath, "config", defaultConfigPath, "Path to config file (JSON)")
	fs.StringVar(&configPath, "c", defaultConfigPath, "Path to config file (shorthand)")
	var oneshot bool
	fs.BoolVar(&oneshot, "oneshot", false, "Run all checks once and exit (exit code 1 if any fail)")
	fs.BoolVar(&oneshot, "1", false, "Run all checks once and exit (shorthand)")
	var intervalOverride string
	fs.StringVar(&intervalOverride, "interval", "", "Override the interval of every check (e.g. 15s)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printHelp(stdout)
			return 0
		}
		return usageError(stderr, "%s", flagMessage(err))
	}

	if showVersion {
		printVersion(stdout)
		return 0
	}
	if fs.NArg() > 0 {
		return usageError(stderr, "unexpected argument %q", fs.Arg(0))
	}

	var override time.Duration
	if intervalOverride != "" {
		d, err := parseInterval(intervalOverride)
		if err != nil {
			return usageError(stderr, "--interval: %v", err)
		}
		override = d
	}

	// If no config file and no explicit config flag, generate sample.
	// Lstat, so a dangling symlink counts as existing and is never followed.
	if configPath == defaultConfigPath {
		if _, err := os.Lstat(configPath); errors.Is(err, os.ErrNotExist) {
			return generateSampleConfig(configPath, stdout, stderr)
		}
	}

	cfg, err := loadConfig(configPath)
	if err != nil {
		fmt.Fprintf(stderr, "Error loading config: %v\n", err)
		return 1
	}
	if len(cfg.Checks) == 0 {
		fmt.Fprintln(stderr, "No checks defined in config")
		return 1
	}
	checks, err := validateChecks(cfg, override)
	if err != nil {
		fmt.Fprintf(stderr, "Error in config %s:\n%v\n", configPath, err)
		return 1
	}

	out := &lockedWriter{w: stdout}
	errOut := &lockedWriter{w: stderr}

	if oneshot {
		var wg sync.WaitGroup
		var failed atomic.Bool
		for _, c := range checks {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if !runCheck(ctx, c, out, errOut) {
					failed.Store(true)
				}
			}()
		}
		wg.Wait()
		if failed.Load() || ctx.Err() != nil {
			return 1
		}
		return 0
	}

	var wg sync.WaitGroup
	for _, c := range checks {
		wg.Add(1)
		go func() {
			defer wg.Done()
			runCheckLoop(ctx, c, out, errOut)
		}()
	}
	<-ctx.Done()
	wg.Wait()
	fmt.Fprintln(out, "\npingd: shutting down")
	return 0
}

func printVersion(w io.Writer) {
	fmt.Fprintf(w, "==> S-Tech Labs / %s %s <==\n\n", toolName, Version)
	fmt.Fprintf(w, "  Description:  %s\n", description)
	fmt.Fprintf(w, "  Repo:         https://github.com/s-tech-labs/%s\n", toolName)
	fmt.Fprintln(w, "  License:      MIT")
	fmt.Fprintln(w, "  Copyright:    (c) 2026 S-Tech Solutions — https://stech-sol.com")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "  Part of S-Tech Labs — https://labs.stech-sol.com")
}

// helpText is printed by --help after the "pingd vX.Y.Z — ..." line.
const helpText = `
Usage:
  pingd [options]

Options:
  -c, --config <FILE>         JSON config file (default: pingd.json)
  -1, --oneshot               Run every check once and exit (1 if any fail)
      --interval <DURATION>   Override every check's interval, e.g. 15s
  -h, --help                  Show this help and exit
  -V, --version               Show version and licence and exit

Examples:
  pingd --config pingd.json
  pingd --oneshot
  pingd -c /etc/pingd.json --interval 15s
  pingd -1 -c checks.json && echo 'all healthy'

Notes:
  If the config file is the default pingd.json and it does not exist, a
  sample config is written there and pingd exits.
  Checks: http (2xx response), tcp (connection opens), command (exits 0,
  run without a shell). Each check times out after 10s. An on_failure
  command runs through sh.

Exit status:
  0  Stopped by SIGINT or SIGTERM, every --oneshot check passed, or a sample
     config was written
  1  A --oneshot check failed, or the config could not be loaded
  2  Usage error (bad option or argument)

Manual: https://labs.stech-sol.com/tools/pingd
`

func printHelp(w io.Writer) {
	fmt.Fprintf(w, "%s %s — %s\n", toolName, Version, description)
	_, _ = io.WriteString(w, helpText)
}

// usageError reports a mistake on the command line and returns exit status 2.
func usageError(w io.Writer, format string, a ...any) int {
	fmt.Fprintf(w, "%s: %s\n", toolName, fmt.Sprintf(format, a...))
	fmt.Fprintf(w, "Run '%s --help' for usage.\n", toolName)
	return 2
}

// flagMessage restates an error from the flag package with the option
// spelt the way it is documented ("--long" or "-x").
func flagMessage(err error) string {
	msg := err.Error()
	if name, ok := strings.CutPrefix(msg, "flag provided but not defined: -"); ok {
		return "unknown option " + optionName(name)
	}
	if name, ok := strings.CutPrefix(msg, "flag needs an argument: -"); ok {
		return "option " + optionName(name) + " needs a value"
	}
	if arg, ok := strings.CutPrefix(msg, "bad flag syntax: "); ok {
		return "invalid option " + arg
	}
	// The flag package words a rejected value in one of two ways:
	//   invalid value "x" for flag -name: detail
	//   invalid boolean value "x" for -name: detail
	for _, prefix := range []string{"invalid value ", "invalid boolean value "} {
		rest, ok := strings.CutPrefix(msg, prefix)
		if !ok {
			continue
		}
		value, qerr := strconv.QuotedPrefix(rest)
		if qerr != nil {
			break
		}
		rest, ok = strings.CutPrefix(rest[len(value):], " for ")
		if !ok {
			break
		}
		rest = strings.TrimPrefix(strings.TrimPrefix(rest, "flag "), "-")
		name, detail, ok := strings.Cut(rest, ": ")
		if !ok {
			break
		}
		msg = "invalid value " + value + " for " + optionName(name)
		if detail != "parse error" {
			msg += ": " + detail
		}
		return msg
	}
	return msg
}

func optionName(name string) string {
	if len(name) == 1 {
		return "-" + name
	}
	return "--" + name
}

func sampleConfig() Config {
	return Config{
		Checks: []CheckConfig{
			{Name: "web", Type: "http", Target: "http://localhost:80", Interval: "30s", OnFailure: "echo 'web down'"},
			{Name: "database", Type: "tcp", Target: "localhost:5432", Interval: "30s", OnFailure: "echo 'db down'"},
			{Name: "disk-check", Type: "command", Target: "df -h /", Interval: "60s", OnFailure: "echo 'disk issue'"},
		},
	}
}

func generateSampleConfig(path string, stdout, stderr io.Writer) int {
	data, err := json.MarshalIndent(sampleConfig(), "", "  ")
	if err != nil {
		fmt.Fprintf(stderr, "Error writing sample config: %v\n", err)
		return 1
	}
	data = append(data, '\n')

	// O_EXCL: never overwrite or write through an existing file or symlink.
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		fmt.Fprintf(stderr, "Error writing sample config: %v\n", err)
		return 1
	}
	_, werr := f.Write(data)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		fmt.Fprintf(stderr, "Error writing sample config: %v\n", werr)
		return 1
	}

	fmt.Fprintf(stdout, "pingd: sample config written to %s\n", path)
	fmt.Fprintln(stdout, "Edit the file to configure your checks, then run pingd again.")
	fmt.Fprintln(stdout)
	fmt.Fprintln(stdout, "Usage: pingd [--config <path>] [--oneshot] [--interval <duration>]")
	return 0
}

// loadConfig reads a config file. Unknown fields are rejected so that a
// misspelt key (an "on_failure" alert, say) is not silently ignored.
func loadConfig(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var cfg Config
	if err := dec.Decode(&cfg); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func parseInterval(s string) (time.Duration, error) {
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("invalid interval %q (use e.g. 30s, 5m)", s)
	}
	if d < minInterval {
		return 0, fmt.Errorf("interval %q is shorter than %s", s, minInterval)
	}
	return d, nil
}

// validateChecks checks every entry up front, so a typo fails at start-up
// rather than as a failing check later. A positive override replaces each
// check's interval.
func validateChecks(cfg *Config, override time.Duration) ([]check, error) {
	var checks []check
	var errs []error
	for i, cc := range cfg.Checks {
		label := cc.Name
		if label == "" {
			label = fmt.Sprintf("checks[%d]", i)
		}
		c := check{CheckConfig: cc, kind: strings.ToLower(cc.Type), interval: defaultInterval, display: cc.Target}

		switch c.kind {
		case "http":
			u, err := url.Parse(cc.Target)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				errs = append(errs, fmt.Errorf("  %s: http target must be an http:// or https:// URL, got %q", label, cc.Target))
			} else {
				c.display = u.Redacted()
			}
		case "tcp":
			if _, _, err := net.SplitHostPort(cc.Target); err != nil {
				errs = append(errs, fmt.Errorf("  %s: tcp target must be host:port, got %q", label, cc.Target))
			}
		case "command":
			if len(strings.Fields(cc.Target)) == 0 {
				errs = append(errs, fmt.Errorf("  %s: command target is empty", label))
			}
		default:
			errs = append(errs, fmt.Errorf("  %s: unknown check type %q (want http, tcp or command)", label, cc.Type))
		}

		if cc.Interval != "" {
			d, err := parseInterval(cc.Interval)
			if err != nil {
				errs = append(errs, fmt.Errorf("  %s: %v", label, err))
			}
			c.interval = d
		}
		if override > 0 {
			c.interval = override
		}
		checks = append(checks, c)
	}
	return checks, errors.Join(errs...)
}

func runCheckLoop(ctx context.Context, c check, out, errOut io.Writer) {
	ticker := time.NewTicker(c.interval)
	defer ticker.Stop()
	for {
		runCheck(ctx, c, out, errOut)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// runCheck runs one check, prints the result and, on failure, runs the
// check's on_failure command. It reports whether the check passed. A check
// cut short by shutdown is not reported as a failure.
func runCheck(ctx context.Context, c check, out, errOut io.Writer) bool {
	cctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()

	var err error
	switch c.kind {
	case "http":
		err = checkHTTP(cctx, c.Target)
	case "tcp":
		err = checkTCP(cctx, c.Target)
	case "command":
		err = checkCommand(cctx, c.Target)
	default:
		err = fmt.Errorf("unknown check type: %s", c.Type)
	}
	if ctx.Err() != nil {
		return true
	}

	now := time.Now().Format("2006-01-02 15:04:05")
	if err == nil {
		fmt.Fprintf(out, "[%s] ✔ %s (%s) - OK\n", now, c.Name, c.display)
		return true
	}
	if errors.Is(cctx.Err(), context.DeadlineExceeded) {
		err = fmt.Errorf("timed out after %s", checkTimeout)
	}
	fmt.Fprintf(out, "[%s] ✘ %s (%s) - FAIL: %v\n", now, c.Name, c.display, err)
	if c.OnFailure != "" {
		runOnFailure(ctx, c, out, errOut)
	}
	return false
}

// runOnFailure runs the configured alert command through sh. Nothing from
// the check result is substituted into the command line. The command is
// allowed to finish during shutdown, but never runs longer than
// onFailureTimeout.
func runOnFailure(ctx context.Context, c check, out, errOut io.Writer) {
	octx, cancel := context.WithTimeout(context.WithoutCancel(ctx), onFailureTimeout)
	defer cancel()
	cmd := exec.CommandContext(octx, "sh", "-c", c.OnFailure)
	cmd.Stdout = out
	cmd.Stderr = errOut
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil {
		if errors.Is(octx.Err(), context.DeadlineExceeded) {
			err = fmt.Errorf("timed out after %s", onFailureTimeout)
		}
		fmt.Fprintf(errOut, "pingd: on_failure command for %s failed: %v\n", c.Name, err)
	}
}

func checkHTTP(ctx context.Context, target string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "pingd/"+strings.TrimPrefix(Version, "v"))
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	return fmt.Errorf("HTTP %d", resp.StatusCode)
}

func checkTCP(ctx context.Context, target string) error {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", target)
	if err != nil {
		return err
	}
	return conn.Close()
}

// checkCommand runs the target directly (split on spaces, no shell), so it
// passes when the command exits 0.
func checkCommand(ctx context.Context, target string) error {
	parts := strings.Fields(target)
	if len(parts) == 0 {
		return errors.New("empty command")
	}
	cmd := exec.CommandContext(ctx, parts[0], parts[1:]...)
	cmd.WaitDelay = time.Second
	return cmd.Run()
}
