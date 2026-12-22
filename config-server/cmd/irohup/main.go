//go:build iroh

// Command irohup is the owner's desktop entrypoint to the identity
// plane (Mesh v3 Phase 1, talos-config-359.8.4) — the successor of
// cmd/nebup.
//
// On first run it enrolls: the NodeId is minted here (an Ed25519 key,
// the iroh EndpointId — never derived from anything the hub holds) and
// the wallet signs the enrollment message naming it (enrollmsg.V3).
// The hub answers with the Kit (member cert, beat grant, speak-as),
// persisted in the state dir. Later runs load the Kit and skip the
// ceremony.
//
// Then it is a member: it beats the hub for its invoke grants and the
// name map (config-server/nodeagent, caller-only), and serves TCP
// bridges — each local listener is one (member name, facet) pair;
// every accepted TCP connection becomes one stream on a connection to
// that member, opened with this device's bundle on connect. The
// receiver (the node agent) authorizes once per connection; the bridge
// redials when the connection is gone (the node rebooted).
//
//	irohup                                   # enroll if needed, beat, bridge cp1's apid + kube-api
//	irohup -bridge cp1/apid=127.0.0.1:50000  # explicit bridges (repeatable): <member>/<facet>=<listen>
//	irohup -reenroll                         # discard the Kit, re-sign; keep the key
//	irohup -rekey                            # discard the key too: a new NodeId
//	irohup -paste                            # headless: paste the signature instead
//	irohup -device                           # headless, no loopback: device flow — print user code + approve URL, Owner signs on /status, poll
//	irohup -enroll-only                      # enroll (browser, -paste or -device) and exit
//	irohup -tun ... -forward ssh=127.0.0.1:22 # also SERVE: this device's sshd as the ssh facet (ADR-0038)
//	irohup -tun ... -forward 'tcp=127.0.0.1:*' # also SERVE every TCP port on that host (ADR-0050)
//
// talosctl through the bridge: `talosctl -e 127.0.0.1:50000 -n <node>`
// with the node's hostname in the endpoint's SAN set — see
// day-to-day/notes.md (2026-09-15).
//
// Desktop presentation (Phase 2.0, talos-config-359.9.6, decision fgr):
//
//	sudo irohup -tun -state /var/lib/talos-mesh/laptop.iroh   # utun + 198.18/15 + split DNS
//
// runs the same member as a daemon behind a utun: names under
// mesh.internal that the name map knows resolve to fake IPs, and a TCP
// flow to <fake IP>:<facet port> is one stream to that member. Started
// as root by launchd (darwin) or systemd (linux), it creates the tun,
// assigns 198.18.0.1, routes the /15 in, then drops to -user before
// anything touches the network. DNS: darwin reads the static
// /etc/resolver/mesh.internal → 198.18.0.2 that nix-darwin declares;
// linux gets the zone declared per-link in systemd-resolved by the
// setup itself. See tun.go and fakeip/{utun_darwin,tun_linux}.go.
//
// HTTPS (ADR-0033): a flow to <fake IP>:443 is terminated in the daemon
// with a leaf for the name, signed by a per-device root minted under
// <state>/tls on first run (meshtls), and proxied as plain HTTP over
// the same stream :80 rides, with X-Forwarded-Proto: https. The
// privileged setup tries to put the root in the system trust store
// (darwin: System keychain; linux: p11-kit `trust anchor`, or the
// NixOS security.pki line the log names) — one act, idempotent; where
// that needs a user session (launchd refuses the admin trust write
// without one) the log prints the one command to run by hand. No
// mesh CA exists; http:// works as before beside it.
//
// Serving (ADR-0038): -forward <facet>=<host:port> makes the member a
// receiver of kind device — it advertises the facet in its reach-me-at,
// consents to the Owner for it, and splices each admitted stream to the
// loopback target. The grant is the recipe's (`{facet: ssh, group:
// admins}`); the service's own authentication (sshd's keys) is the
// second gate. Without -forward the member only initiates, as before.
// From another admin device: `ssh <name>.mesh.internal` through its
// tun, or `-bridge <name>/ssh=127.0.0.1:2222` without one.
//
// Any port (ADR-0050): -forward 'tcp=<host>:*' serves the `tcp` facet
// with no port of its own — each stream names one and is spliced to
// <host>:<that port>. The grant is the recipe's (`{facet: tcp, group:
// admins}`), so every admins device reaches every TCP service on
// <host>; with 127.0.0.1 that includes the loopback-only ones, which
// see the connection as local. From another admin device:
// `<name>.mesh.internal:<any port>` through its tun (a port the device
// also forwards by name, :22 above, keeps riding that facet), or
// `-bridge <name>/tcp@8080=127.0.0.1:8080` without one.
//
// Direct remote paths (ADR-0055): with -direct the member asks the hub
// what public address it is seen from and offers it to its peers, so two
// members behind ordinary home NATs talk to each other and the relay
// only introduces them. Where the NAT does not allow it (cellular, many
// offices) the relay carries the path as before.
//
// State (~/.config/talos-mesh/<name>.iroh/, or -state DIR): the same
// layout as a node's /var/lib/p0agent (nodeagent.State): key,
// kit.json, bundle.json, hub.json, mark. The key is the only state;
// the rest is the member's own certs and safe-to-lose caches.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	irohtransport "github.com/marnyg/sap/iroh-transport"
	"github.com/marnyg/sap/protocol/cert"
	"github.com/marnyg/talos-config/config-server/issuer"
	"github.com/marnyg/talos-config/config-server/meshtun"
	"github.com/marnyg/talos-config/config-server/nodeagent"
	"github.com/marnyg/talos-config/config-server/policy"
	"github.com/marnyg/talos-config/config-server/walletsign"
)

func main() {
	log.SetFlags(0)
	var br bridges
	var fw forwards
	var (
		hub      = flag.String("hub", "https://marnyg-talos-config.fly.dev", "hub base URL (HTTPS: enrollment and /.well-known)")
		relay    = flag.String("relay", "", "iroh home relay URL (default: the hub — one hostname on fly, ADR-0022)")
		name     = flag.String("name", "laptop", "device name (the approver may edit this on /status)")
		group    = flag.String("group", "admins", "requested group (admins|media); the approver decides the final value")
		reenroll = flag.Bool("reenroll", false, "discard the Kit and re-sign with the SAME key")
		rekey    = flag.Bool("rekey", false, "discard the key too: a brand-new NodeId")
		paste    = flag.Bool("paste", false, "paste a signature instead of signing in the browser (headless)")
		device   = flag.Bool("device", false, "enroll with the device flow: print a user code + approve URL and poll; the Owner signs on the hub's /status from any browser (headless hosts where -paste's loopback signing page is out of reach)")
		enrollOn = flag.Bool("enroll-only", false, "enroll if needed, then exit (the daemon's handoff: run as its user, sign as yourself)")
		stateDir = flag.String("state", "", "identity-plane state dir (default ~/.config/talos-mesh/<name>.iroh)")
		bindAddr = flag.String("bind", "", "UDP bind address (default all interfaces, ephemeral port)")
		beat     = flag.Duration("beat", nodeagent.DefaultBeat, "renewal beat interval")
		tunMode  = flag.Bool("tun", false, "desktop presentation: utun + 198.18/15 fake IPs + split DNS instead of bridges (root at start; drops to -user)")
		direct   = flag.Bool("direct", false, "offer peers this device's public IPv4 address, learned from the hub, so remote paths can hole-punch instead of staying on the relay (ADR-0055; both ends need it)")
		runAs    = flag.String("user", "_talosmesh", "with -tun: the user to drop to after the privileged setup")
	)
	flag.Var(&br, "bridge", "<member>/<facet>[@<port>]=<host:port> local TCP bridge; repeatable (any facet with a kind; the receiver decides; @<port> for a facet the member forwards as <host>:*)")
	flag.Var(&fw, "forward", "<facet>=<host:port> facet this device SERVES, spliced to a loopback target; repeatable; a port of * serves every TCP port on the host (device facets: "+strings.Join(policy.Facets(policy.KindDevice), ", ")+")")
	flag.Parse()

	// Privileged setup first, before anything else runs: it takes no
	// input but the flags, and everything after it runs as -user
	// (decision fgr). tunUp is nil without -tun.
	var tunUp *tunSetup
	if *tunMode {
		if *stateDir == "" {
			log.Fatal("-tun needs an explicit -state (HOME is root's at start and -user's after the drop)")
		}
		var err error
		if tunUp, err = privilegedSetup(*stateDir, *runAs, strings.ToLower(strings.TrimSpace(*name))); err != nil {
			log.Fatal(err)
		}
	}

	dev := strings.ToLower(strings.TrimSpace(*name))
	if dev == "" {
		log.Fatal("-name must not be empty")
	}
	if *group != "admins" && *group != "media" {
		log.Fatalf("-group must be 'admins' or 'media', got %q", *group)
	}
	if *paste && *device {
		log.Fatal("-paste and -device are two headless enrollments; run one")
	}
	switch {
	case *tunMode && len(br) > 0:
		log.Fatal("-tun and -bridge are two presentations of the same member; run one")
	case !*tunMode && len(br) == 0:
		for _, f := range policy.Facets(policy.KindNode) {
			br = append(br, bridge{Name: "cp1", Facet: f, Listen: fmt.Sprintf("127.0.0.1:%d", policy.FacetPort(f))})
		}
	}
	for _, b := range br {
		if policy.KindOf(b.Facet) == "" {
			log.Fatalf("-bridge %s/%s: %q is not a facet of any kind", b.Name, b.Facet, b.Facet)
		}
	}
	if *relay == "" {
		*relay = *hub
	}
	irohtransport.SetLogLevel(os.Getenv("P0_LOG")) // trace|debug|info|warn

	dir, err := statePath(dev, *stateDir)
	if err != nil {
		log.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		log.Fatal(err)
	}
	state := nodeagent.State{Dir: dir}
	if *rekey {
		_ = os.Remove(filepath.Join(dir, nodeagent.KeyFile))
	}
	if *rekey || *reenroll {
		_ = os.Remove(filepath.Join(dir, nodeagent.KitFile))
		_ = os.Remove(filepath.Join(dir, nodeagent.BundleFile))
	}

	priv, minted, err := state.Key()
	if err != nil {
		log.Fatal(err)
	}
	node := cert.NewEdSigner(priv).ActorID()
	if minted {
		log.Printf("minted NodeId %s (%s)", node, filepath.Join(dir, nodeagent.KeyFile))
	}
	if _, ok, err := state.Kit(); err != nil {
		log.Fatalf("%s: %v (rerun with -reenroll)", filepath.Join(dir, nodeagent.KitFile), err)
	} else if !ok {
		if *tunMode {
			// Enrollment is a user-session act (browser + wallet); the
			// daemon has neither. Enroll as the service user once, headless.
			log.Fatalf("not enrolled: run `sudo -u %s irohup -name %s -state %s -enroll-only` once (sign in the browser, or add -paste or -device), then start the daemon", *runAs, dev, dir)
		}
		base := strings.TrimRight(*hub, "/")
		var err error
		if *device {
			err = enrollDevice(base, dev, *group, node, state)
		} else {
			err = enroll(base, dev, *group, node, state, *paste)
		}
		if err != nil {
			log.Fatal(err)
		}
	} else if *enrollOn {
		log.Printf("already enrolled (%s)", filepath.Join(dir, nodeagent.KitFile))
	}
	if *enrollOn {
		return
	}

	logger := log.New(os.Stderr, "", log.Ltime)
	// Kind device: with -forward the member serves (advertises, consents,
	// accepts); without it Forward is empty and nothing is advertised —
	// a caller-only member, read as a node by presentations (zone.KindOf).
	a, err := nodeagent.Start(nodeagent.Options{
		Config: nodeagent.Config{Hub: *hub, Relay: *relay}, State: state,
		Kind: policy.KindDevice, Forward: fw, Direct: *direct,
		BindAddr: *bindAddr, Log: logger, BeatEvery: *beat,
	})
	if err != nil {
		log.Fatalf("start: %v", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	go func() {
		if err := a.Run(ctx); err != nil && ctx.Err() == nil {
			logger.Printf("fatal: %v", err)
			stop()
		}
	}()
	pool := meshtun.NewPool(a, logger)
	var wg sync.WaitGroup
	for _, b := range br {
		wg.Add(1)
		go func() { defer wg.Done(); b.serve(ctx, pool, logger) }()
	}
	exit := 0
	if tunUp != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := serveTun(ctx, tunUp, a, pool, dir, dev, logger); err != nil && ctx.Err() == nil {
				// The utun or its route is gone and we cannot re-add:
				// exit non-zero so launchd/systemd restarts us as root.
				logger.Printf("fatal: %v", err)
				exit = 1
				stop()
			}
		}()
	}
	<-ctx.Done()
	wg.Wait()
	_ = a.Close()
	logger.Printf("stopped")
	os.Exit(exit)
}

// statePath: <name>.iroh/ under ~/.config/talos-mesh/, or the explicit
// state dir.
func statePath(name, explicit string) (string, error) {
	if explicit != "" {
		return explicit, nil
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("resolving config dir: %w", err)
	}
	return filepath.Join(dir, "talos-mesh", name+".iroh"), nil
}

// enroll runs the wallet-signed enrollment and persists the Kit in
// state.
func enroll(hub, name, group string, node cert.ActorID, state nodeagent.State, paste bool) error {
	body, err := walletsign.MeshEnroll(hub+"/mesh/enroll", name, group, string(node), "irohup", paste)
	if err != nil {
		return err
	}
	kit, err := issuer.DecodeKit(body)
	if err != nil {
		return fmt.Errorf("enrollment: kit: %w (%s)", err, strings.TrimSpace(firstLine(body)))
	}
	if err := nodeagent.CheckKit(kit, node); err != nil {
		return err
	}
	return persistKit(kit, state)
}

// enrollDevice runs ONE device flow (nodeagent.EnrollDevice, the
// gateway pod's path) and persists the Kit: the hub prints a user code
// and an approve URL here, the Owner signs on /status from any browser,
// and the poll redeems. For the headless host where -paste's loopback
// signing page is out of reach. A denied or expired flow is fatal with
// its reason — a human is at this terminal; they rerun.
func enrollDevice(hub, name, group string, node cert.ActorID, state nodeagent.State) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	kit, err := nodeagent.EnrollDevice(ctx, nil, hub, node, name, group, func(f nodeagent.DeviceFlow) {
		log.Printf("ENROLL: open %s and approve user code %s — %s to act (NodeId %s)", f.ApproveURL, f.UserCode, (time.Duration(f.ExpiresIn) * time.Second).String(), node)
		if f.QRPNG != "" {
			log.Printf("ENROLL: the hub also sent a QR of that URL (not rendered in the terminal)")
		}
	})
	if err != nil {
		return fmt.Errorf("device flow: %w", err)
	}
	return persistKit(kit, state) // EnrollDevice already ran CheckKit against node
}

// persistKit is the enrollment tail both paths share: write the Kit
// and say what was granted.
func persistKit(kit issuer.Kit, state nodeagent.State) error {
	if err := state.SaveKit(kit); err != nil {
		return err
	}
	log.Printf("enrolled %q groups %v until %s (issuer %s) — kit at %s",
		kit.Member.Cav.Name, kit.Member.Cav.Groups, time.Unix(kit.Member.Exp, 0).UTC().Format(time.RFC3339), kit.Member.Iss,
		filepath.Join(state.Dir, nodeagent.KitFile))
	return nil
}

func firstLine(b []byte) string {
	s, _, _ := strings.Cut(string(b), "\n")
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return s
}

// serve runs one bridge for the life of ctx: each accepted TCP
// connection is one forward stream on the pool's connection to the
// member.
func (b bridge) serve(ctx context.Context, pool *meshtun.Pool, logger *log.Logger) {
	ln, err := net.Listen("tcp", b.Listen)
	if err != nil {
		logger.Printf("bridge %s/%s: listen: %v", b.Name, b.facet(), err)
		return
	}
	go func() { <-ctx.Done(); _ = ln.Close() }()
	logger.Printf("bridge %s/%s on %s", b.Name, b.facet(), b.Listen)
	for {
		tcp, err := ln.Accept()
		if err != nil {
			return
		}
		go func() {
			defer tcp.Close()
			raw, err := pool.OpenRoute(ctx, nodeagent.Route{Member: b.Name, Facet: b.Facet, Port: b.Port})
			if err != nil {
				logger.Printf("bridge %s/%s: %v", b.Name, b.facet(), err)
				return
			}
			t0 := time.Now()
			in, out := meshtun.Pipe(raw, tcp.(*net.TCPConn), nil)
			logger.Printf("bridge %s/%s: stream done: %dB in, %dB out, %s", b.Name, b.facet(), in, out, time.Since(t0).Round(time.Millisecond))
		}()
	}
}
