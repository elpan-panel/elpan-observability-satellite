// This file is part of Elpan software.
//
// (c) PT Elpan Solusi Digital <https://elpan.io>
//
// For the full copyright and license information, please view the LICENSE file
// that was distributed with this source code.

// Command elpan-satellite is the reachability satellite: it measures every
// Elpan server from the network it runs on and reports to the central
// server. See README.md.
package main

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/elpan-panel/elpan-observability-satellite/platform/linux"
	"github.com/elpan-panel/elpan-observability-satellite/protocol"
	"github.com/elpan-panel/elpan-observability-satellite/satellite"
	"github.com/elpan-panel/elpan-observability-satellite/state"
	"github.com/elpan-panel/elpan-observability-satellite/version"
)

const usage = `elpan-satellite: the Elpan reachability satellite

Usage:
  elpan-satellite run                 the daemon: register, probe, report
  elpan-satellite once [--send]       one round against the current config, as a table
  elpan-satellite id                  device id, pairing code and registration state
  elpan-satellite device-id --rpi     a Raspberry Pi's device id, read from the hardware
  elpan-satellite health              exit 0 when the daemon's /healthz answers 200
  elpan-satellite version

Environment:
  ELPAN_SATELLITE_ENDPOINT   the central server, e.g. https://obs.example.net (required)
  ELPAN_SATELLITE_CA_FILE    a PEM file of extra CAs to trust (a private CA such as a lab's)
  ELPAN_SATELLITE_STATE      the state directory (default /var/lib/elpan-satellite)
  ELPAN_SATELLITE_DEVICE     a device id to use in place of a generated one (a Pi's)
  ELPAN_SATELLITE_KIND       rpi, oci, android or center (default oci)
  ELPAN_SATELLITE_EPHEMERAL  1: run even without a writable state directory
  ELPAN_SATELLITE_HEALTH     the /healthz listener (default 127.0.0.1:9469; off to disable)
  ELPAN_SATELLITE_LOG        debug, info (default) or warn
`

func main() {
	// quic-go warns, through the standard logger, that it cannot enlarge
	// the UDP buffers of the h3 probes' counted sockets. A probe moves a
	// few kilobytes: the buffers do not matter, and the line is noise.
	if os.Getenv("QUIC_GO_DISABLE_RECEIVE_BUFFER_WARNING") == "" {
		os.Setenv("QUIC_GO_DISABLE_RECEIVE_BUFFER_WARNING", "true")
	}
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// env is the configuration from the environment.
type env struct {
	endpoint, caFile, stateDir, device, kind, health string
	ephemeral                                        bool
	logLevel                                         slog.Level
}

func readEnv() (env, error) {
	e := env{
		endpoint:  strings.TrimRight(os.Getenv("ELPAN_SATELLITE_ENDPOINT"), "/"),
		caFile:    os.Getenv("ELPAN_SATELLITE_CA_FILE"),
		stateDir:  os.Getenv("ELPAN_SATELLITE_STATE"),
		device:    strings.TrimSpace(os.Getenv("ELPAN_SATELLITE_DEVICE")),
		kind:      os.Getenv("ELPAN_SATELLITE_KIND"),
		health:    os.Getenv("ELPAN_SATELLITE_HEALTH"),
		ephemeral: os.Getenv("ELPAN_SATELLITE_EPHEMERAL") == "1",
	}
	if e.stateDir == "" {
		e.stateDir = "/var/lib/elpan-satellite"
	}
	if e.kind == "" {
		e.kind = protocol.KindOCI
	}
	switch e.kind {
	case protocol.KindRPi, protocol.KindOCI, protocol.KindAndroid, protocol.KindCenter:
	default:
		return e, fmt.Errorf("ELPAN_SATELLITE_KIND=%q: not rpi, oci, android or center", e.kind)
	}
	if e.health == "" {
		e.health = "127.0.0.1:9469"
	}
	switch strings.ToLower(os.Getenv("ELPAN_SATELLITE_LOG")) {
	case "debug":
		e.logLevel = slog.LevelDebug
	case "warn":
		e.logLevel = slog.LevelWarn
	}
	return e, nil
}

func (e env) roots() (*x509.CertPool, error) {
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	if e.caFile == "" {
		return pool, nil
	}
	pem, err := os.ReadFile(e.caFile)
	if err != nil {
		return nil, fmt.Errorf("ELPAN_SATELLITE_CA_FILE: %w", err)
	}
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("ELPAN_SATELLITE_CA_FILE %s: no certificate in it", e.caFile)
	}
	return pool, nil
}

// store opens the state directory; without a writable one the satellite
// refuses to start (it would be a new device every time), unless
// ephemeral or allowMemory.
func (e env) store(log *slog.Logger, allowMemory bool) (state.Store, error) {
	s, err := state.OpenDir(e.stateDir)
	if err == nil && linux.StateOnAnonymousVolume(e.stateDir) {
		err = fmt.Errorf("state directory %s is an anonymous volume, lost when the container is recreated (the satellite would register as a new device each time)", e.stateDir)
		if e.ephemeral || allowMemory {
			return s, nil
		}
	}
	if err == nil {
		return s, nil
	}
	if e.ephemeral || allowMemory {
		if e.ephemeral {
			log.Warn("no writable state directory; ELPAN_SATELLITE_EPHEMERAL=1, so the identity lives in memory and this is a new device on every start", "err", err)
		}
		return state.NewMemStore(), nil
	}
	return nil, fmt.Errorf("%w\nmount a volume at %s (podman run -v elpan-satellite:%s ...), or set ELPAN_SATELLITE_EPHEMERAL=1 for a one-off test", err, e.stateDir, e.stateDir)
}

func newLogger(w io.Writer, level slog.Level) *slog.Logger {
	return slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: level}))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	cmd, args := args[0], args[1:]
	e, err := readEnv()
	if err != nil {
		fmt.Fprintln(stderr, "elpan-satellite:", err)
		return 2
	}
	log := newLogger(stderr, e.logLevel)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	switch cmd {
	case "run":
		err = cmdRun(ctx, e, log)
	case "once":
		err = cmdOnce(ctx, e, log, args, stdout)
	case "id":
		err = cmdID(e, log, stdout)
	case "device-id":
		err = cmdDeviceID(args, stdout)
	case "health":
		err = cmdHealth(e)
	case "version":
		fmt.Fprintf(stdout, "elpan-satellite %s (%s, %s/%s)\n", version.Version, runtime.Version(), runtime.GOOS, runtime.GOARCH)
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usage)
	default:
		fmt.Fprintf(stderr, "elpan-satellite: unknown command %q\n\n%s", cmd, usage)
		return 2
	}
	if err != nil {
		var ue usageError
		if errors.As(err, &ue) {
			fmt.Fprintf(stderr, "elpan-satellite %s: %v\n", cmd, err)
			return 2
		}
		fmt.Fprintf(stderr, "elpan-satellite %s: %v\n", cmd, err)
		return 1
	}
	return 0
}

type usageError struct{ error }

func agent(e env, log *slog.Logger, endpoint string, allowMemory bool) (*satellite.Agent, error) {
	roots, err := e.roots()
	if err != nil {
		return nil, err
	}
	st, err := e.store(log, allowMemory)
	if err != nil {
		return nil, err
	}
	return satellite.New(satellite.Options{
		Endpoint: endpoint, Kind: e.kind, Version: version.Version, Device: e.device,
		Store: st, Platform: linux.New(), RootCAs: roots, Logger: log,
	})
}

func cmdRun(ctx context.Context, e env, log *slog.Logger) error {
	if e.endpoint == "" {
		return usageError{errors.New("ELPAN_SATELLITE_ENDPOINT is required")}
	}
	if strings.HasPrefix(e.endpoint, "http://") {
		log.Warn("the endpoint is plain http: the credential travels in clear", "endpoint", e.endpoint)
	}
	a, err := agent(e, log, e.endpoint, false)
	if err != nil {
		return err
	}
	if e.health != "off" {
		ln, err := net.Listen("tcp", e.health)
		if err != nil {
			return fmt.Errorf("health listener %s: %w", e.health, err)
		}
		srv := &http.Server{Handler: a.HealthHandler(), ReadHeaderTimeout: 5 * time.Second}
		go func() { _ = srv.Serve(ln) }()
		defer srv.Close()
	}
	return a.Run(ctx)
}

func cmdID(e env, log *slog.Logger, w io.Writer) error {
	endpoint := e.endpoint
	if endpoint == "" {
		endpoint = "(none)"
	}
	a, err := agent(e, log, endpoint, false)
	if err != nil {
		return err
	}
	st := a.Status()
	state := st.State
	if st.ID != "" {
		state = "approved as " + st.ID
	}
	fmt.Fprintf(w, "device:   %s\npairing:  %s\nstate:    %s\nendpoint: %s\n", st.Device, st.Pairing, state, endpoint)
	return nil
}

func cmdDeviceID(args []string, w io.Writer) error {
	fs := flag.NewFlagSet("device-id", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	rpi := fs.Bool("rpi", false, "read a Raspberry Pi's device id from the device tree")
	root := fs.String("root", "/", "")
	if err := fs.Parse(args); err != nil || !*rpi {
		return usageError{errors.New("usage: elpan-satellite device-id --rpi")}
	}
	id, err := (&linux.Platform{Root: *root}).RPiDeviceID()
	if err != nil {
		return err
	}
	fmt.Fprintln(w, id)
	return nil
}

func cmdHealth(e env) error {
	if e.health == "off" {
		return errors.New("ELPAN_SATELLITE_HEALTH=off")
	}
	c := &http.Client{Timeout: 5 * time.Second}
	resp, err := c.Get("http://" + e.health + "/healthz")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("/healthz answered %s", resp.Status)
	}
	return nil
}

func cmdOnce(ctx context.Context, e env, log *slog.Logger, args []string, w io.Writer) error {
	fs := flag.NewFlagSet("once", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	send := fs.Bool("send", false, "report the round to the central server")
	asJSON := fs.Bool("json", false, "print the results as JSON")
	configFile := fs.String("config-file", "", "") // hidden: a config JSON, no central server
	if err := fs.Parse(args); err != nil {
		return usageError{errors.New("usage: elpan-satellite once [--send] [--json]")}
	}
	var a *satellite.Agent
	var err error
	if *configFile != "" {
		if *send {
			return usageError{errors.New("--send needs the central server's config, not --config-file")}
		}
		b, err := os.ReadFile(*configFile)
		if err != nil {
			return err
		}
		var cfg protocol.Config
		if err := json.Unmarshal(b, &cfg); err != nil {
			return fmt.Errorf("%s: %w", *configFile, err)
		}
		endpoint := e.endpoint
		if endpoint == "" {
			endpoint = "file:" + *configFile
		}
		if a, err = agent(e, log, endpoint, true); err != nil {
			return err
		}
		a.SetConfig(&cfg)
	} else {
		if e.endpoint == "" {
			return usageError{errors.New("ELPAN_SATELLITE_ENDPOINT is required")}
		}
		if a, err = agent(e, log, e.endpoint, false); err != nil {
			return err
		}
		if err := a.FetchConfig(ctx); err != nil {
			return fmt.Errorf("no config: %w (is the satellite approved? elpan-satellite id)", err)
		}
	}
	if ok, why := a.ClockSynced(); !ok {
		log.Warn("the clock is not synchronised: certificate checks and timestamps may be wrong (the daemon would wait)", "why", why)
	}
	rd, groups, err := a.Once(ctx, *configFile == "", *send)
	if *asJSON {
		printJSON(w, rd, groups)
	} else {
		printTable(w, rd, groups, *configFile == "")
	}
	if err != nil {
		return err
	}
	if *send {
		fmt.Fprintln(w, "sent (or queued) as", a.Status().ID)
	}
	return nil
}
