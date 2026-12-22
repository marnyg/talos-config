// Command config-server serves composed Talos machine configs.
//
// It scans talos/machines/<mac>/ directories for meta.yaml (ip, config,
// patches) and optional patch.yaml, then serves composed configs on
// GET /config?mac=<mac> using the Talos machinery strategic-merge
// patcher — the same code path as `talosctl machineconfig patch`.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"google.golang.org/grpc"

	kmsapi "github.com/siderolabs/kms-client/api/kms"

	"github.com/marnyg/talos-config/config-server/deviceflow"
	"github.com/marnyg/talos-config/config-server/ethsig"
	"github.com/marnyg/talos-config/config-server/machines"
	"github.com/marnyg/talos-config/config-server/masterderive"
	"github.com/marnyg/talos-config/config-server/nodeagent"
)

// masterKeyEnv is the dev/testing escape hatch that auto-unseals the
// hub. The "WG" is historical (see masterderive.MasterMessage): the
// value is the same 32-byte master the wallet signature derives, and
// renaming the variable would only invite a mismatch with deployed
// tooling.
const masterKeyEnv = "WG_MASTER_KEY"

// talosRoot returns the talos/ directory of the enclosing git repo.
func talosRoot() (string, error) {
	out, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return "", fmt.Errorf("git rev-parse --show-toplevel: %w", err)
	}
	return filepath.Join(strings.TrimSpace(string(out)), "talos"), nil
}

// serveTimePatches renders the patches that never touch disk: everything
// keyed off the unsealed master. They share one shape — derive, and
// refuse the serve if the derivation says no, because a machine is
// better off retrying than installing a config it cannot use.
func (s *server) serveTimePatches(mac string, m machines.Machine) ([]string, int, string) {
	if s.hub == nil {
		if m.DiskEncryption {
			// Disk keys derive from the master; without the hub there is none.
			log.Printf("refusing config for %s: diskEncryption requires the hub control channel", mac)
			return nil, http.StatusInternalServerError, "internal error"
		}
		return nil, http.StatusOK, ""
	}

	master := s.hub.current()
	if master == nil {
		// Serving a config without the master would strand the machine
		// outside the mesh (no identity, no disk keys) — refuse instead.
		log.Printf("refusing config for %s: hub is sealed", mac)
		return nil, http.StatusServiceUnavailable, "sealed: an admin must unseal the hub at /status"
	}

	var extra []string

	if m.DiskEncryption {
		if s.kmsAdvertise == "" {
			log.Printf("refusing config for %s: diskEncryption set but no --kms-advertise endpoint", mac)
			return nil, http.StatusInternalServerError, "internal error"
		}
		p, err := diskEncryptionPatch(master, m, s.kmsAdvertise)
		if err != nil {
			log.Printf("refusing config for %s: %v", mac, err)
			return nil, http.StatusInternalServerError, "internal error"
		}
		extra = append(extra, p)
	}

	// Identity plane (ADR-0015): the <name>.<zone> certSAN and the
	// agent's document with a boot token in place of a key.
	p, err := s.hub.agentPatch(master, mac, m, time.Now())
	if err != nil {
		log.Printf("error building agent patch for %s: %v", mac, err)
		return nil, http.StatusInternalServerError, "internal error"
	}
	if p != "" {
		extra = append(extra, p)
	}

	return extra, http.StatusOK, ""
}

// server holds the immutable-per-request state.
type server struct {
	root string // talos/ directory

	store        *deviceflow.Store
	sessions     *sessionStore // SIWE sessions for /status
	requireAuth  bool
	clientID     string           // expected OAuth client_id ("" = accept any)
	adminToken   string           // break-glass fallback for approval/login
	adminAddrs   []string         // allowlisted wallet addresses (lowercase 0x)
	hub          *hubManager      // nil = no identity plane (no --iroh-relay): plain config server
	boot         *bootstrapper    // nil unless --auto-bootstrap
	cluster      *clusterWatcher  // kube-api watch (gitops + storage rows); nil unless --auto-bootstrap
	kms          *kmsServer       // nil unless KMS enabled
	kmsAdvertise string           // endpoint machines dial for disk unseal
	relay        *relaySupervisor // nil unless --relay-bin (iroh home relay, ADR-0022)
	git          *gitSync         // nil unless --git-remote (talos/ served from a signed tip, k9h7)
	started      time.Time

	fetchMu sync.Mutex
	fetches map[string]time.Time // MAC -> last successful config serve
}

// recordFetch notes a successful config serve, for /status.
func (s *server) recordFetch(mac string) {
	s.fetchMu.Lock()
	defer s.fetchMu.Unlock()
	if s.fetches == nil {
		s.fetches = map[string]time.Time{}
	}
	s.fetches[mac] = time.Now()
}

func (s *server) lastFetch(mac string) (time.Time, bool) {
	s.fetchMu.Lock()
	defer s.fetchMu.Unlock()
	t, ok := s.fetches[mac]
	return t, ok
}

// composeFor builds the fully-injected config for mac: base config,
// repo patches, and the serve-time injections (mesh identity,
// certSANs, disk encryption). On failure it returns a
// non-200 status with a client-safe message; details go to the log.
func (s *server) composeFor(mac string) ([]byte, int, string) {
	root := resolveRoot(s.root) // one tree for every read below (gitsync.go)
	byMAC, err := machines.Load(filepath.Join(root, "machines"))
	if err != nil {
		log.Printf("error loading machines: %v", err)
		return nil, http.StatusInternalServerError, "internal error"
	}

	m, ok := byMAC[mac]
	if !ok {
		return nil, http.StatusNotFound, fmt.Sprintf("no config for MAC %s", mac)
	}

	extra, status, msg := s.serveTimePatches(mac, m)
	if status != http.StatusOK {
		return nil, status, msg
	}

	body, err := machines.BuildConfig(root, m, extra...)
	if err != nil {
		log.Printf("error building config for %s: %v", mac, err)
		return nil, http.StatusInternalServerError, "internal error"
	}
	return body, http.StatusOK, ""
}

func (s *server) handleConfig(w http.ResponseWriter, r *http.Request) {
	mac := r.URL.Query().Get("mac")
	if mac == "" {
		http.Error(w, "missing mac parameter", http.StatusBadRequest)
		return
	}
	mac = machines.NormalizeMAC(mac)

	token := bearerToken(r)
	if s.requireAuth {
		if err := s.store.Validate(token, mac); err != nil {
			log.Printf("rejected config request for %s: %v", mac, err)
			w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
	}

	body, status, msg := s.composeFor(mac)
	if status != http.StatusOK {
		http.Error(w, msg, status)
		return
	}

	w.Header().Set("Content-Type", "application/x-yaml")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
	if s.requireAuth {
		s.store.Consume(token) // single-use: burn only after a successful serve
	}
	s.recordFetch(mac)
	log.Printf("served config for %s", mac)
}

// handleAdminConfig serves hub-composed configs to admins for `nix run
// .#apply`. No bearer token: it is mounted only behind the hub-http
// facet (hubFacetMux, requireGroup admins), where the caller was
// admitted by its member cert and grants — membership is wallet-rooted
// via enrollment. It does not consume device-flow tokens or record
// fetches — the machine itself is not fetching. Left the nebula
// overlay listener 2026-09-19 (359.8.2.4).
func (s *server) handleAdminConfig(w http.ResponseWriter, r *http.Request) {
	mac := r.URL.Query().Get("mac")
	if mac == "" {
		http.Error(w, "missing mac parameter", http.StatusBadRequest)
		return
	}
	mac = machines.NormalizeMAC(mac)

	body, status, msg := s.composeFor(mac)
	if status != http.StatusOK {
		http.Error(w, msg, status)
		return
	}

	w.Header().Set("Content-Type", "application/x-yaml")
	_, _ = w.Write(body)
	log.Printf("served config for %s to admin peer %s over hub-http", mac, r.RemoteAddr)
}

// mux wires all routes. Shared between main and the HTTP tests so the
// two can never drift.
// runRelayChild runs the iroh home relay child (ADR-0022) beside the hub
// and returns its supervisor. hub nil ⇒ no access hook (access =
// everyone); otherwise the hook is built from the hub's own port and
// the process start time (relayadmit.go). Extracted from main (the
// block had grown hook build + supervisor + signal handler).
func runRelayChild(bin string, relayPort, hubPort int, hub *hubManager, started time.Time, enforce bool) *relaySupervisor {
	// The iroh home relay (Mesh v3, ADR-0022) is a keyless transport
	// component: it starts with the process and runs sealed or not, so
	// the identity plane's remote paths survive a redeploy's seal
	// window.
	//
	// With an identity plane the child consults the hub's access hook
	// on every connect (talos-config-5gz): loopback URL, per-process
	// bearer via the child's environment, admission from the beat
	// cache + blocklist once warm, open while cold (relayadmit.go).
	var (
		hook relayHook
		err  error
	)
	if hub != nil {
		if hook, err = relayHookFor(hub, hubPort, started, enforce); err != nil {
			log.Fatalf("relay: %v", err)
		}
	}
	rs, err := newRelaySupervisor(bin, relayPort, hook)
	if err != nil {
		log.Fatalf("relay: %v", err)
	}
	if err := rs.Start(context.Background()); err != nil {
		// Not fatal: the supervisor keeps retrying, and config/KMS/
		// unseal do not depend on the relay. /status shows it DOWN.
		log.Printf("relay: %v (supervisor keeps retrying)", err)
	}
	// The child must not outlive the hub: on SIGTERM/SIGINT (fly stop,
	// ^C locally) stop it before exiting. Nothing else here needs a
	// graceful shutdown — every other surface is stateless.
	go func() {
		sigc := make(chan os.Signal, 1)
		signal.Notify(sigc, syscall.SIGTERM, syscall.SIGINT)
		sig := <-sigc
		log.Printf("%v: stopping relay child", sig)
		rs.Close()
		os.Exit(0)
	}()
	return rs
}

func (s *server) mux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /config", s.handleConfig)
	mux.HandleFunc("POST /device/code", s.handleDeviceCode)
	mux.HandleFunc("POST /token", s.handleToken)
	mux.HandleFunc("GET /verify", s.handleVerifyPage)
	mux.HandleFunc("POST /verify", s.handleVerifyPost)
	mux.HandleFunc("POST /unseal", s.handleUnseal)
	mux.HandleFunc("GET /mesh/enroll", s.handleMeshEnrollPage)
	mux.HandleFunc("POST /mesh/enroll/challenge", s.handleMeshEnrollChallenge)
	mux.HandleFunc("POST /mesh/enroll", s.handleMeshEnroll)
	mux.HandleFunc("POST /mesh/enroll/device", s.handleMeshEnrollDevice)
	mux.HandleFunc("POST /mesh/enroll/approve", s.handleMeshEnrollApprove)
	mux.HandleFunc("GET /mesh/enroll/config", s.handleMeshEnrollConfig)
	mux.HandleFunc("POST "+nodeagent.EnrollPath, s.handleNodeEnroll)
	mux.HandleFunc("GET /sealed", s.handleSealed)
	mux.HandleFunc("GET "+wellKnownSpeakAsPath, s.handleWellKnownSpeakAs)
	mux.HandleFunc("GET "+wellKnownReachMeAtPath, s.handleWellKnownReachMeAt)
	mux.HandleFunc("GET "+nodeagent.AddrPath, s.handleObservedAddr)
	mux.HandleFunc("POST "+nodeagent.PresentPath, s.handlePresent)
	mux.HandleFunc("GET /status", s.handleStatus)
	mux.HandleFunc("POST /status/login", s.handleStatusLogin)
	mux.HandleFunc("POST /status/logout", s.handleStatusLogout)
	mux.HandleFunc("POST /status/git-ref", s.handleGitRef)
	mux.HandleFunc("POST /git/nudge", s.handleGitNudge)
	if s.relay != nil {
		// iroh relay protocol on the hub's own listener (ADR-0022): the
		// WebSocket upgrade plus the two probes, proxied to the child.
		s.relay.register(mux)
	}
	return mux
}

func main() {
	var (
		port        = flag.Int("port", 8080, "listen port")
		bind        = flag.String("bind", "0.0.0.0", "bind address")
		root        = flag.String("root", "", "talos/ directory (default: <git root>/talos)")
		requireAuth = flag.Bool("require-auth", false, "require OAuth device-flow bearer token on /config")
		clientID    = flag.String("client-id", "talos-pxe", "expected OAuth client_id (empty = accept any)")
		adminAddrs  = flag.String("admin-address", "", "comma-separated wallet addresses allowed to approve machines")
		autoBoot    = flag.Bool("auto-bootstrap", false, "bootstrap the single declared control plane over the identity plane when its etcd waits for it")
		kmsAdv      = flag.String("kms-advertise", "", "KMS endpoint machines dial for disk unseal (e.g. https://host:443); enables the KMS gRPC service (requires --iroh-relay)")
		kmsPort     = flag.Int("kms-port", 8081, "dedicated plaintext-h2 gRPC listen port for the KMS service (0 = only the shared cleartext-h2 port)")
		relayBin    = flag.String("relay-bin", "", "path to the iroh-relay binary; runs it as a child on loopback and proxies /relay, /ping, /generate_204 (empty = no iroh relay)")
		relayPort   = flag.Int("relay-port", 3340, "loopback port the iroh-relay child binds (only reachable through the hub's proxy)")
		relayGate   = flag.String("relay-gate", "observe", "the relay's member gate once warm (talos-config-5gz/e7f0): observe = admit non-members and log each once; enforce = refuse them")
		irohRelay   = flag.String("iroh-relay", "", "public relay URL members dial the hub's iroh endpoint through (e.g. https://host); makes this process a HUB (sealed until an admin wallet signs at /status): the hubkey is bound on iroh, homed on the relay child when --relay-bin is set (needs a -tags iroh build)")
		publicURL   = flag.String("public-url", "", "HTTPS base URL members and nodes reach this hub at (enrollment, /.well-known); default: --iroh-relay, since on fly one hostname carries both the web surface and the relay (ADR-0022, talos-config-53q)")
		irohBind    = flag.String("iroh-bind", "0.0.0.0:0", "UDP socket the hub's iroh endpoint binds (relay-only on fly: nothing reaches it directly)")
		gitRemote   = flag.String("git-remote", "", "git URL to serve talos/ from (the verified tip of --git-ref replaces the tree under --root, which must be a symlink; empty = serve --root as is)")
		gitRef      = flag.String("git-ref", "main", "branch whose signed tip is served (overridable from /status until restart)")
		gitSubdir   = flag.String("git-subdir", "talos", "subdirectory of the repo that is the talos/ tree (empty = repo root)")
		gitPoll     = flag.Duration("git-poll", 3*time.Minute, "how often to ls-remote --git-ref (POST /git/nudge forces a check)")
	)
	flag.Parse()

	if *root == "" {
		r, err := talosRoot()
		if err != nil {
			log.Fatalf("cannot determine talos root (pass --root): %v", err)
		}
		*root = r
	}

	var addrs []string
	for _, a := range strings.Split(*adminAddrs, ",") {
		if strings.TrimSpace(a) == "" {
			continue
		}
		norm, err := ethsig.NormalizeAddress(a)
		if err != nil {
			log.Fatalf("--admin-address: %v", err)
		}
		addrs = append(addrs, norm)
	}

	adminToken := os.Getenv("CONFIG_SERVER_ADMIN_TOKEN")
	if *requireAuth && adminToken == "" && len(addrs) == 0 {
		log.Fatal("--require-auth needs --admin-address and/or CONFIG_SERVER_ADMIN_TOKEN (something must gate machine approval)")
	}

	var hub *hubManager
	var masterEnv string
	if *irohRelay != "" {
		// The hub's iroh endpoint (talos-config-e8d): homed on its own
		// relay child over loopback when there is one, else on the public
		// URL itself; advertised as the public URL either way.
		home := *irohRelay
		if *relayBin != "" {
			home = fmt.Sprintf("http://127.0.0.1:%d", *relayPort)
		}
		var err error
		hub, err = newHubManager(*root, addrs, irohHubTransport(home, *irohRelay, *irohBind))
		if err != nil {
			log.Fatalf("hub: %v", err)
		}
		hub.publicURL = *irohRelay
		if *publicURL != "" {
			hub.publicURL = *publicURL
		}
		hub.relayURL = *irohRelay
		log.Printf("hub identity %s on iroh, advertised at %s", hub.issuer.Fingerprint(), hub.endpoints())

		// Dev/testing escape hatch: the master env auto-unseals — but
		// the unseal itself runs after the server is built.
		masterEnv = os.Getenv(masterKeyEnv)
		if masterEnv == "" {
			if len(addrs) == 0 {
				log.Fatal("a sealed hub needs --admin-address (a wallet must be able to unseal)")
			}
			log.Printf("hub SEALED: an admin must sign %q at /status to unseal", masterderive.MasterMessage)
		}
	}

	s := &server{
		root:         *root,
		store:        deviceflow.NewStore(),
		sessions:     newSessionStore(),
		requireAuth:  *requireAuth,
		clientID:     *clientID,
		adminToken:   adminToken,
		adminAddrs:   addrs,
		hub:          hub,
		kmsAdvertise: *kmsAdv,
		started:      time.Now(),
	}

	if *relayBin != "" {
		var enforce bool
		switch *relayGate {
		case "observe":
		case "enforce":
			enforce = true
		default:
			log.Fatalf("--relay-gate %q: want observe or enforce", *relayGate)
		}
		s.relay = runRelayChild(*relayBin, *relayPort, *port, hub, s.started, enforce)
	}

	if hub != nil {
		// The Issuer actor listens from the start (ADR-0024); Enroll's
		// #mint-device calls land here once the wallet has unsealed.
		go hub.listen(context.Background())
		// /config for admins over the identity plane (hub-http facet,
		// talos-config-359.8.2.4): an admin on the irohup tun reaches
		// http://hub.<zone>/config. Wired here because the handler needs
		// the full server. No-op without a wan endpoint.
		go hub.serveHTTPFacet(context.Background(), s.hubFacetMux())
		if masterEnv != "" {
			master, err := masterderive.MasterFromHex(masterEnv)
			if err != nil {
				log.Fatalf("%s: %v", masterKeyEnv, err)
			}
			if err := hub.unsealWithMaster(master); err != nil {
				log.Fatalf("unsealing from %s: %v", masterKeyEnv, err)
			}
			log.Printf("hub unsealed from %s env (dev mode)", masterKeyEnv)
		}
		// The identity plane has no env escape hatch by design (ADR-0018:
		// the hubkey is per process, nothing durable seeds it).
		log.Printf("hub identity %s SEALED: an admin must sign the speak-as proposal at /status", hub.issuer.Fingerprint())
	}

	if *gitRemote != "" {
		// talos/ from a signed git tip (k9h7). The hub decrypts each new
		// tree with its master; a plain config server (no hub) serves
		// whatever the tree holds.
		var decrypt func(string) error
		if hub != nil {
			decrypt = hub.decryptTree
		}
		gs, err := newGitSync(*root, *gitRemote, *gitRef, *gitSubdir, *gitPoll, decrypt)
		if err != nil {
			log.Fatalf("git: %v", err)
		}
		s.git = gs
		after := func() {
			// The post-swap pass: closes the window where an unseal
			// decrypted the previous tree between Decrypt and Swap.
			if hub != nil {
				if err := hub.decryptTree(*root); err != nil {
					log.Printf("git: decrypting the served tree: %v", err)
				}
				// talos/pins is git-as-truth like the recipe (d0o0): a
				// rotation or a re-pin lands by commit, no redeploy.
				if err := hub.reloadPins(); err != nil {
					log.Printf("git: %v (keeping the previous pins)", err)
				}
			}
		}
		go gs.run(context.Background(), after)
		log.Printf("git: serving %s from %s@%s, polling every %s", *root, *gitRemote, *gitRef, *gitPoll)
	}

	if *kmsAdv != "" {
		if hub == nil {
			log.Fatal("--kms-advertise requires --iroh-relay (disk keys derive from the hub's master)")
		}
		s.kms = newKMSServer(*root, hub)
		log.Printf("kms: serving disk unseal, advertised endpoint %s", *kmsAdv)
		if *kmsPort > 0 {
			// Dedicated listener for fly's gRPC port: fly's proxy
			// (h2_backend) speaks prior-knowledge cleartext h2, which
			// is all the stdlib UnencryptedHTTP2 server accepts — no
			// client on this path uses the h2c Upgrade dialect (gRPC
			// forbids it).
			lis, err := net.Listen("tcp", fmt.Sprintf("%s:%d", *bind, *kmsPort))
			if err != nil {
				log.Fatalf("kms listener: %v", err)
			}
			kmsSrv := &http.Server{Handler: s.handler(), Protocols: cleartextH2Protocols()}
			go func() { log.Fatal(kmsSrv.Serve(lis)) }()
			log.Printf("kms: grpc listening on %s:%d", *bind, *kmsPort)
		}
	}

	byMAC, err := machines.Load(filepath.Join(s.root, "machines"))
	if err != nil {
		if s.git == nil {
			log.Fatalf("loading machines: %v", err)
		}
		// Served from git: a bad baked tree is survivable — every
		// request reloads, /status shows the error, and the next
		// verified tip replaces the tree.
		log.Printf("loading machines from the baked tree: %v (serving continues; a verified tip will replace it)", err)
	}

	if *autoBoot {
		if hub == nil {
			log.Fatal("--auto-bootstrap requires --iroh-relay (it dials nodes over the identity plane)")
		}
		s.boot = newBootstrapper(*root, hub)
		go s.boot.run(context.Background())
		s.cluster = newClusterWatcher(*root, s.boot)
		go s.cluster.run(context.Background())
	}

	addr := fmt.Sprintf("%s:%d", *bind, *port)
	log.Printf("serving configs on %s (auth required: %v)", addr, *requireAuth)
	for mac, m := range byMAC {
		log.Printf("  %s -> %s", mac, m.Config)
	}
	srv := &http.Server{Addr: addr, Handler: s.handler(), Protocols: cleartextH2Protocols()}
	log.Fatal(srv.ListenAndServe())
}

// cleartextH2Protocols enables HTTP/1.1 plus prior-knowledge cleartext
// HTTP/2 (the stdlib replacement for the deprecated x/net h2c handler,
// distinguished by sniffing the client preface). Deliberately NOT the
// h2c Upgrade dialect: fly's h2_backend proxy and every gRPC client
// use prior knowledge only.
func cleartextH2Protocols() *http.Protocols {
	p := new(http.Protocols)
	p.SetHTTP1(true)
	p.SetUnencryptedHTTP2(true)
	return p
}

// handler wraps the mux with the KMS gRPC service (served over
// cleartext h2, see cleartextH2Protocols; gRPC requests are told apart
// by their content type).
func (s *server) handler() http.Handler {
	if s.kms == nil {
		return s.mux()
	}
	grpcSrv := grpc.NewServer()
	kmsapi.RegisterKMSServiceServer(grpcSrv, s.kms)
	mux := s.mux()
	mixed := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor == 2 && strings.HasPrefix(r.Header.Get("Content-Type"), "application/grpc") {
			grpcSrv.ServeHTTP(w, r)
			return
		}
		mux.ServeHTTP(w, r)
	})
	return mixed
}
