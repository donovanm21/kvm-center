package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Version is injected at build time via -ldflags.
var Version = "dev"

// GitSHA identifies the exact source used by distributable builds.
var GitSHA = "dev"

func main() {
	serverURL := flag.String("server", envOrDefault("KVM_CENTER_SERVER", "https://kvm-center:8190"), "control plane URL (TLS-only since v5.32.0)")
	cmdPort := flag.Int("port", intEnvOrDefault("KVM_CENTER_AGENT_PORT", 8081), "command server port")
	interval := flag.Duration("interval", 15*time.Second, "telemetry interval")
	validationMode := flag.Bool("validation", false, "run fixture-only validation runtime (no native agent workers)")
	validationState := flag.String("validation-state-dir", "", "existing private directory for validation operation state")
	validationPKI := flag.String("validation-pki-dir", "", "existing empty private directory reserved for validation PKI (no credentials generated)")
	validationListen := flag.String("validation-listen", "127.0.0.1:0", "literal loopback validation listener; port 0 allocates a port")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()

	if *showVersion {
		log.Printf("kvm-center-agent %s (%s)", Version, GitSHA)
		os.Exit(0)
	}
	if *validationMode {
		var incompatible string
		flag.Visit(func(f *flag.Flag) {
			if f.Name == "server" || f.Name == "port" || f.Name == "interval" {
				incompatible = f.Name
			}
		})
		if incompatible != "" {
			log.Fatalf("validation: production flag -%s is unsupported", incompatible)
		}
		cfg, err := resolveValidationConfig(*validationState, *validationPKI, *validationListen, os.Getenv)
		if err != nil {
			log.Fatalf("validation: %v", err)
		}
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		defer stop()
		if err := runValidationAgent(ctx, cfg, func(addr string) { log.Printf("validation fixture listening on %s", addr) }); err != nil {
			log.Fatalf("validation: %v", err)
		}
		return
	}
	var validationFlag string
	flag.Visit(func(f *flag.Flag) {
		if strings.HasPrefix(f.Name, "validation-") {
			validationFlag = f.Name
		}
	})
	if validationFlag != "" {
		log.Fatalf("-%s requires -validation; production paths are unchanged", validationFlag)
	}
	log.Printf("kvm-center-agent starting, version=%s", Version)
	applyAgentEnvFile(agentEnvFile, flag.CommandLine, serverURL, cmdPort)

	// The agent reads what virsh and other tools print. They translate it to
	// the language of the host, which systemd passes on to services.
	os.Setenv("LC_ALL", "C")

	cmdAddr := fmt.Sprintf(":%d", *cmdPort)

	// Wire the /self-update handler with where to pull new binaries
	// from + where on disk to replace. Best-effort — os.Executable()
	// can fail on exotic FS setups; we just log and leave
	// self-update disabled in that case.
	if self, err := os.Executable(); err == nil {
		SetSelfUpdateConfig(*serverURL, self)
	} else {
		log.Printf("self-update disabled: os.Executable: %v", err)
	}

	log.Printf("kvm-center agent  server=%s  interval=%s  cmdPort=%d",
		*serverURL, *interval, *cmdPort)

	// Expose the server URL to other agent packages (grants.go needs it
	// to fetch the signer's public key on demand).
	telemetryServerURL = *serverURL
	// Expose the command port so /refresh-telemetry can report it in
	// the on-demand telemetry payload. Tier S #1, v5.32.21.
	agentCommandPort = *cmdPort
	// Rehydrate consumed-grant replay log so a restart doesn't reset
	// single-use enforcement.
	LoadConsumedGrantsLog()

	// Pick the outbound HTTP client based on the server URL scheme;
	// logs the "TLS skip-verify" warning when we flip to https.
	initHTTPClient(*serverURL)

	// Rehydrate the console-token secret from disk so a restart doesn't
	// reject console tokens until the next telemetry tick. Host id set
	// here (matches what CollectTelemetry reports) scopes the token
	// signature to this agent.
	LoadCachedConsoleSecret()
	// Rehydrate the command-auth enforcement flag (C1) so a restarted agent
	// keeps enforcing signatures from boot rather than briefly accepting
	// unsigned commands until the first telemetry reply.
	LoadCachedCommandAuthActive()
	// Must match whatever collector.go's hostname() reports as HostID —
	// the server signs tokens against that exact string.
	SetHostIDForToken(hostname())

	// v5.28.0: open a persistent gRPC stream that pushes per-running-VM
	// CPU/mem samples every ~3 s so the SPA's inventory reflects live
	// numbers without waiting for the 15 s HTTP telemetry tick.
	liveCtx, liveCancel := context.WithCancel(context.Background())
	defer liveCancel()
	go startLiveMetricsStreamer(liveCtx, *serverURL)

	// v5.48 (PR-2a): persistent ops.db at
	// /var/lib/kvm-center/operations.db (override KVM_AGENT_OPS_DB).
	// Replaces the in-memory outcome cache so command outcomes survive
	// agent restarts and the boot reconciler (PR-2d) can resolve any
	// in-flight rows against libvirt reality. Failure is fatal: accepting
	// commands without the existing history could repeat a prior operation.
	opsDBPath := envOrDefault("KVM_AGENT_OPS_DB", DefaultOpsDBPath)
	if store, err := OpenOperationsStore(opsDBPath); err != nil {
		log.Fatalf("ops.db: open %s failed: %v — command listener not started; repair the operation store before restarting", opsDBPath, err)
	} else {
		ops = store
		log.Printf("ops.db: opened %s", opsDBPath)
		// Resolve prior in-flight rows before accepting any new commands.
		// The durable store and cached authentication state must both be
		// initialized before the listener can receive retries.
		bootCtx, bootCancel := context.WithTimeout(liveCtx, 30*time.Second)
		reconcileBoot(bootCtx, store)
		bootCancel()
		go runOpsGC(liveCtx, store)
		go runOpsHeartbeat(liveCtx, store)
	}

	// Before anything asks libvirt.
	if err := keepModularLibvirt(); err != nil {
		log.Printf("libvirt: %v", err)
	}

	// Publish the command listener only after cached authentication and
	// durable operation history are ready and boot reconciliation finishes.
	go StartCommandServer(cmdAddr)

	// v5.29.0: watch VM power-state transitions and fire an immediate
	// telemetry POST when anything flips, so the SPA reflects a VM
	// going running↔shutoff within ~2 s instead of up to 15 s.
	go startLifecycleWatcher(liveCtx, *serverURL, *cmdPort)
	// v5.46.0: refresh /var/lib/kvm-migrator/.ssh/known_hosts from
	// the operator-curated content on the server. Once at startup
	// (after a 30 s warm-up) and again every minute.
	startKnownHostsSync(*serverURL)
	// v5.55.4: read the local kvm-migrator pubkey once so every
	// telemetry payload can carry it, then launch the periodic
	// authorized_keys reconciler so a newly enrolled host gets
	// trusted across the fleet within a minute or two.
	loadMigratorPubkey()
	startMigratorKeysSync(*serverURL)
	// Within a minute of a revocation, this host refuses the revoked one.
	startRevocationSync(*serverURL)
	go keepMigrationPort()
	// v5.56.1: read this host's SSH server pubkeys once so every
	// telemetry payload can carry them. The existing
	// startKnownHostsSync above already polls the server for the
	// reconciled fleet known_hosts blob each minute.
	loadSSHHostKeys()

	// Collect and send telemetry immediately, then on interval.
	sendTelemetry(*serverURL, *cmdPort)

	ticker := time.NewTicker(*interval)
	defer ticker.Stop()

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)

	for {
		select {
		case <-ticker.C:
			sendTelemetry(*serverURL, *cmdPort)
		case s := <-sig:
			log.Printf("agent: received %s, shutting down", s)
			return
		}
	}
}

// httpClient is the shared client used for all outbound posts to the
// kvm-center control plane.
//
// Default trust model (homelab convenience): when the server URL is
// https:// we set InsecureSkipVerify so agents can reach the server's
// auto-generated self-signed cert without per-agent CA provisioning.
// Logged at startup as INSECURE.
//
// Production trust model (opt-in): when KVM_CENTER_AGENT_VERIFY_TLS=1
// the agent verifies the server cert against either the system trust
// store (default) or the PEM bundle at $KVM_CENTER_SERVER_CA. Use this
// in any deployment where the server has a real CA-signed cert (Let's
// Encrypt, internal corporate CA, etc.) — gives you man-in-the-middle
// protection on the telemetry channel.
var httpClient = &http.Client{}
var tlsInsecureWarningShown bool

func initHTTPClient(serverURL string) {
	if !strings.HasPrefix(serverURL, "https://") {
		httpClient = &http.Client{Timeout: 10 * time.Second}
		return
	}
	telemetryClient = newTelemetryClient(agentClientCert)
	tlsCfg := agentServerTLSConfig()
	httpClient = &http.Client{
		Timeout:   10 * time.Second,
		Transport: &http.Transport{TLSClientConfig: tlsCfg},
	}
	if !tlsCfg.InsecureSkipVerify {
		if caPath := os.Getenv("KVM_CENTER_SERVER_CA"); tlsTrustFault != nil {
			log.Printf("⚠ kvm-center-agent: %v: the agent trusts no server until this is corrected and it is restarted", tlsTrustFault)
		} else if caPath != "" {
			log.Printf("kvm-center-agent: TLS verification ENABLED for %s (CA: %s)", serverURL, caPath)
		} else {
			log.Printf("kvm-center-agent: TLS verification ENABLED for %s (system trust store)", serverURL)
		}
	}
	if tlsCfg.InsecureSkipVerify && !tlsInsecureWarningShown {
		log.Printf("⚠ kvm-center-agent: TLS verification DISABLED for %s — trusting any certificate. "+
			"Acceptable for a homelab where the server uses the auto-generated self-signed cert; "+
			"set KVM_CENTER_AGENT_VERIFY_TLS=1 (and KVM_CENTER_SERVER_CA=/path/to/ca.pem if needed) "+
			"to enable verification.", serverURL)
		tlsInsecureWarningShown = true
	}
}

// sendTelemetryMu keeps the reports in order. The ticker and the watcher for
// state changes both send them.
var sendTelemetryMu sync.Mutex

// sendTelemetry logs its failures; only an on-demand refresh needs the error.
func sendTelemetry(serverURL string, agentPort int) error {
	sendTelemetryMu.Lock()
	defer sendTelemetryMu.Unlock()
	payload := CollectTelemetry(agentPort)

	data, err := json.Marshal(payload)
	if err != nil {
		log.Printf("telemetry: marshal error: %v", err)
		return err
	}

	url := serverURL + "/api/telemetry"
	resp, err := postTelemetry(url, data)
	if err != nil {
		log.Printf("telemetry: send failed: %v", err)
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		err := fmt.Errorf("server returned %d: %s", resp.StatusCode, bytes.TrimSpace(msg))
		log.Printf("telemetry: %v", err)
		return err
	}
	// Server ships the console-token secret on every reply so a key
	// rotation propagates within one telemetry tick. Safe to ignore
	// decode errors — we just keep the cached secret unchanged.
	if body, err := io.ReadAll(resp.Body); err == nil {
		ParseTelemetryReply(body)
	}
	return nil
}

func envOrDefault(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func intEnvOrDefault(key string, def int) int {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	n := 0
	for _, c := range v {
		if c < '0' || c > '9' {
			return def
		}
		n = n*10 + int(c-'0')
	}
	return n
}
