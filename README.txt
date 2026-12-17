pingd 0.1.1
Dead-simple health check daemon. Define checks in JSON, get alerts on failure.

A minimal health-check daemon configured with a JSON file. Supports HTTP
(checks for 2xx status), TCP (checks connection), and command-based (checks
exit code) checks. Runs each check on a configurable interval and executes a
command on failure. Includes a --oneshot mode for single-run checks. No
containers, no config server, no dashboard — scp the binary and a config file
and you have monitoring in 2 minutes.

  Version:   0.1.1
  Language:  Go
  Platform:  Linux x86-64 (static binary)
  Licence:   MIT
  Manual:    https://labs.stech-sol.com/tools/pingd
  Source:    https://github.com/s-tech-labs/pingd

FEATURES
  - HTTP (2xx), TCP (dial), and command (exit code) check types
  - Configurable check intervals per endpoint
  - On-failure command execution
  - JSON config file with sample generation
  - Signal handling for graceful shutdown

INSTALL
  curl -LO https://labs.stech-sol.com/downloads/pingd/0.1.1/pingd_linux_amd64
  chmod +x pingd_linux_amd64
  sudo mv pingd_linux_amd64 /usr/local/bin/pingd

  Check the download against the published SHA-256 checksums:
    curl -LO https://labs.stech-sol.com/downloads/pingd/0.1.1/pingd_0.1.1_checksums.txt
    sha256sum --check --ignore-missing pingd_0.1.1_checksums.txt

USAGE
  pingd v0.1.1 — Dead-simple health check daemon. Define checks in JSON, get alerts on failure.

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

REQUIREMENTS
  - None for the binary. Building needs Go 1.24.4 or newer; no third-party
    modules.
  - Dependencies: stdlib only — net/http, net, os/exec, encoding/json, time

BUILD FROM SOURCE
  git clone https://github.com/s-tech-labs/pingd.git
  cd pingd
  CGO_ENABLED=0 go build -trimpath -o pingd .
  ./pingd --version

TEST
  go test ./...

LICENCE
  MIT. Copyright (c) 2026 S-Tech Solutions. See LICENSE.

---
Part of S-Tech Labs (https://labs.stech-sol.com), the open source side of
S-Tech Solutions (https://stech-sol.com). For work bigger than a small tool,
Corporate IO (https://corporate-io.com) is S-Tech's custom software house.
