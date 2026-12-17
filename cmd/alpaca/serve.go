package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/charmbracelet/lipgloss"
	"github.com/justin06lee/alpaca/internal/client"
	"github.com/justin06lee/alpaca/internal/config"
	"github.com/justin06lee/alpaca/internal/connect"
	"github.com/justin06lee/alpaca/internal/discovery"
	"github.com/justin06lee/alpaca/internal/engine"
	"github.com/justin06lee/alpaca/internal/models"
	"github.com/justin06lee/alpaca/internal/netx"
	"github.com/justin06lee/alpaca/internal/ollama"
	"github.com/justin06lee/alpaca/internal/portmap"
	"github.com/justin06lee/alpaca/internal/search"
	"github.com/justin06lee/alpaca/internal/server"
)

// maxLANHints caps how many addresses go into a connect string. The list is
// already ranked best-first, and a machine with several interfaces plus IPv6
// would otherwise produce a token too long to copy comfortably.
const maxLANHints = 4

func runServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), strings.TrimLeft(`
alpaca serve — publish the models on this machine as a networked API

  --port N          port to listen on (default 8080; 0 picks a free one)
  --bind ADDR       address to bind (default: all interfaces, IPv4 and IPv6)
  --ctx N           context window per model, in tokens (default 8192, or
                    less if the model's own is smaller)
  --keep-alive DUR  how long an idle model stays loaded (default 5m; -1s
                    keeps it loaded until serve stops)
  --set KEY=VALUE   a llama.cpp setting while serve runs, like --set
                    n-gpu-layers=all (repeatable; alpaca config lists them)
  --ollama URL      serve an Ollama daemon's models instead of running them
                    with alpaca's own engine
  --name NAME       friendly name shown to clients (default: this hostname)
  --model NAME      default model: listed first, so new chats start on it
                    (persisted; pass --model "" to clear)
  --public HOST:PORT  advertise this internet-reachable address, for when you
                    have forwarded a port on the router yourself
  --search KIND     web search for the model: on by itself once installed
                    (alpaca install search); "searxng" with --search-url
                    uses a SearXNG you run; "none" turns it off
  --search-url URL  that SearXNG instance, e.g. http://localhost:8888
  --search-results N  hits per query (default 5)
  --search-rounds N   how many searches the model may run per reply (default 3)
  --no-mdns         do not announce on the local network
  --no-portmap      do not ask the router to forward a port
  --rotate-key      issue a new API key, invalidating every existing client
  --rotate-cert     issue a new TLS certificate, invalidating every existing client
  --quiet           do not print the connect string
  --verbose         log every request

`, "\n"))
	}

	port := fs.Int("port", 8080, "")
	// The empty default is deliberate: it binds every interface on both stacks.
	// "0.0.0.0" — the obvious-looking spelling — is IPv4-only, which quietly
	// contradicted the ULA hints, mDNS AAAA records, and IPv6 public endpoint
	// this command goes on to advertise.
	bind := fs.String("bind", "", "")
	ollamaURL := fs.String("ollama", "", "")
	ctxSize := fs.Int("ctx", 0, "")
	keepAlive := fs.Duration("keep-alive", 0, "")
	sets := setFlag{}
	fs.Var(sets, "set", "")
	name := fs.String("name", "", "")
	// The empty default means "leave the persisted choice alone", so clearing
	// needs an explicit --model "" — detected via fs.Visit below.
	model := fs.String("model", "", "")
	publicAddr := fs.String("public", "", "")
	searchKind := fs.String("search", "", "")
	searchURL := fs.String("search-url", "", "")
	searchResults := fs.Int("search-results", 5, "")
	searchRounds := fs.Int("search-rounds", 3, "")
	noMDNS := fs.Bool("no-mdns", false, "")
	noPortmap := fs.Bool("no-portmap", false, "")
	rotateKey := fs.Bool("rotate-key", false, "")
	rotateCert := fs.Bool("rotate-cert", false, "")
	quiet := fs.Bool("quiet", false, "")
	verbose := fs.Bool("verbose", false, "")

	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if err := validatePort(*port); err != nil {
		return err
	}
	if err := validatePublic(*publicAddr); err != nil {
		return err
	}

	logLevel := slog.LevelInfo
	if *verbose {
		logLevel = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: logLevel}))

	// --- identity ---------------------------------------------------------

	identity, fresh, err := config.LoadServer()
	if err != nil {
		return err
	}
	if *name != "" && *name != identity.Name {
		identity.Name = *name
		if err := identity.Save(); err != nil {
			return err
		}
	}
	// The default model persists like the name does, so the flag only needs
	// passing once. An explicitly empty --model "" clears it.
	modelSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "model" {
			modelSet = true
		}
	})
	if modelSet && *model != identity.Model {
		identity.Model = *model
		if err := identity.Save(); err != nil {
			return err
		}
	}
	if *rotateKey {
		if err := identity.RotateKey(); err != nil {
			return err
		}
		fmt.Fprintln(os.Stderr, "issued a new API key — every previously linked client must re-link")
	}

	// --- models -----------------------------------------------------------

	backend, backendVersion, closeBackend, err := serveBackend(*ollamaURL, *ctxSize, *keepAlive, sets, fs, log)
	if err != nil {
		return err
	}
	defer closeBackend()

	modelCtx, cancelModels := context.WithTimeout(context.Background(), 10*time.Second)
	models, err := backend.Models(modelCtx)
	cancelModels()
	if err != nil {
		return fmt.Errorf("could not list models: %w", err)
	}
	warnNoModels(models, *ollamaURL != "")

	// --- search -----------------------------------------------------------

	var given []string
	fs.Visit(func(f *flag.Flag) { given = append(given, f.Name) })
	if warning := ignoredSearchFlags(*searchKind, given); warning != "" {
		fmt.Fprintln(os.Stderr, warning)
	}

	own := &ownSearch{}
	defer own.close()
	searchProvider, searchNote, err := buildSearch(*searchKind, *searchURL, own)
	if err != nil {
		return err
	}
	var installSearch searchInstaller
	if strings.TrimSpace(*searchKind) == "" {
		installSearch = own.install
	}

	// --- tls --------------------------------------------------------------

	certDir, err := config.Subdir("certs")
	if err != nil {
		return err
	}

	hosts := certHosts(*publicAddr)
	var tlsIdentity *netx.Identity
	if *rotateCert {
		tlsIdentity, err = netx.CreateIdentity(certDir, hosts)
		if err == nil {
			fmt.Fprintln(os.Stderr, "issued a new TLS certificate — every previously linked client must re-link")
		}
	} else {
		tlsIdentity, err = netx.LoadOrCreateIdentity(certDir, hosts)
	}
	if err != nil {
		return err
	}
	// The persisted certificate keeps the SANs it was minted with while the
	// machine's addresses drift underneath it. Regenerating automatically would
	// revoke every pinned client, so the honest move is to say so: alpaca's own
	// client pins the fingerprint and does not care, but curl and browsers do.
	if missing := tlsIdentity.MissingSANs(hosts); len(missing) > 0 {
		log.Warn("the TLS certificate does not name this machine's current addresses; "+
			"alpaca clients are unaffected, but curl or a browser would see a name mismatch",
			"uncovered", strings.Join(missing, ", "),
			"fix", "--rotate-cert reissues it (every linked client must then re-link)")
	}

	// --- listen -----------------------------------------------------------

	listenAddr := net.JoinHostPort(*bind, strconv.Itoa(*port))
	listener, err := net.Listen("tcp", listenAddr)
	if err != nil {
		if addrInUse(err) {
			return fmt.Errorf("port %d is already in use — stop whatever is using it, "+
				"or pick another with --port", *port)
		}
		return fmt.Errorf("listen on %s: %w", listenAddr, err)
	}
	// Everything from here on advertises the port actually held. With --port 0
	// the system picks one, and the flag's value would announce port 0 in the
	// LAN hints, the mDNS record, the port forward, and the banner.
	boundPort := listenerPort(listener, *port)

	sniffer := netx.Sniff(listener)
	defer sniffer.Close()

	gateway := server.New(server.Options{
		Backend:         backend,
		APIKey:          identity.APIKey,
		ID:              identity.ID,
		Name:            identity.Name,
		DefaultModel:    identity.Model,
		Version:         buildVersion(),
		Logger:          log,
		Search:          searchProvider,
		SearchInstaller: installSearch,
		SearchResults:   *searchResults,
		SearchRounds:    *searchRounds,
	})

	plainSrv := gateway.NewHTTPServer()
	tlsSrv := gateway.NewHTTPServer()
	serveErr := make(chan error, 2)
	go func() {
		if err := plainSrv.Serve(sniffer.Plain()); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr <- err
		}
	}()
	go func() {
		secure := tls.NewListener(sniffer.TLS(), tlsIdentity.ServerTLSConfig())
		if err := tlsSrv.Serve(secure); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr <- err
		}
	}()

	// --- reachability -----------------------------------------------------

	portStr := strconv.Itoa(boundPort)
	// Only addresses on networks alpaca can treat as private become plain-HTTP
	// hints. Globally routable ones are held back for the TLS route below.
	trustedEndpoints := netx.TrustedHostPorts(portStr)
	globalEndpoints := netx.GlobalHostPorts(portStr)

	var advertisement *discovery.Advertisement
	if !*noMDNS {
		advertisement, err = discovery.Advertise(identity.ID, identity.Name, boundPort, tlsIdentity.Fingerprint)
		if err != nil {
			log.Warn("could not announce on the local network", "error", err)
		}
		defer advertisement.Close()
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()

	var mapping *portmap.Mapping
	var mapErr error
	var maintainDone chan struct{}
	public := *publicAddr
	publicKind := "manually configured"

	if public == "" && !*noPortmap {
		mapCtx, cancelMap := context.WithTimeout(ctx, 12*time.Second)
		mapping, mapErr = portmap.Map(mapCtx, boundPort)
		cancelMap()
		if mapping != nil {
			if mapping.Reachable() {
				public = mapping.Endpoint()
				publicKind = mapping.Method + " port forward"
				maintainDone = make(chan struct{})
				go func() {
					mapping.Maintain(ctx, log)
					close(maintainDone)
				}()
			} else {
				// The forward exists but the address behind it is not routable
				// from the internet, so advertising it would only mislead.
				mapErr = fmt.Errorf("router reported the non-routable address %s (carrier-grade NAT)",
					mapping.ExternalIP)
				mapping.Release()
				mapping = nil
			}
		}
	}

	// A globally routable IPv6 address is the last resort for reaching this
	// machine from elsewhere, and needs no port forwarding at all — many home
	// networks have one already. Router firewalls often block inbound v6, so it
	// is offered rather than promised, and always over TLS.
	if public == "" && len(globalEndpoints) > 0 {
		public = globalEndpoints[0]
		publicKind = "direct ipv6 — may need a firewall rule"
	}

	// --- connect string ---------------------------------------------------

	bundle := connect.Bundle{
		ID:          identity.ID,
		Name:        identity.Name,
		Key:         identity.APIKey,
		Fingerprint: tlsIdentity.Fingerprint,
		LAN:         trimHints(trustedEndpoints),
		Public:      public,
	}
	connectString, err := bundle.Encode()
	if err != nil {
		return err
	}

	// The banner leads with the same model /v1/models will list first, so
	// what it announces is what a fresh client actually gets.
	server.PromoteDefault(models, identity.Model)
	printBanner(bannerInfo{
		identity:      identity,
		fresh:         fresh,
		port:          boundPort,
		models:        len(models),
		firstModel:    firstModelName(models),
		backend:       backend.Name() + " " + backendVersion,
		trusted:       trustedEndpoints,
		public:        public,
		publicKind:    publicKind,
		mapErr:        mapErr,
		fingerprint:   tlsIdentity.Fingerprint,
		connectString: connectString,
		quiet:         *quiet,
		mdns:          advertisement != nil,
		search:        searchNote,
	})

	// --- run --------------------------------------------------------------

	// A listener dying and ctrl-c leave by the same door. Returning straight
	// from the first skipped the wait below, so the process exited with the
	// router's port forward still open.
	var stopped error
	select {
	case err := <-serveErr:
		stopped = fmt.Errorf("server stopped: %w", err)
		// Maintain releases the forward when the context ends, which nothing
		// else is going to do on this path.
		stop()
	case <-ctx.Done():
		fmt.Fprintln(os.Stderr, "\nshutting down…")
	}

	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelShutdown()
	_ = plainSrv.Shutdown(shutdownCtx)
	_ = tlsSrv.Shutdown(shutdownCtx)
	// Wait for Maintain to release the port forward: exiting first would leave
	// the hole in the router open until the lease expires on its own.
	if !waitForRelease(maintainDone, 6*time.Second) {
		log.Warn("gave up waiting for the router to release the port forward")
	}
	return stopped
}

// serveBackend picks what runs the models: an Ollama daemon when --ollama is
// given, and alpaca's own engine otherwise. The flags that only mean
// something to the engine are refused alongside --ollama rather than quietly
// ignored.
func serveBackend(ollamaURL string, ctxSize int, keepAlive time.Duration, sets setFlag, fs *flag.FlagSet, log *slog.Logger) (server.Backend, string, func(), error) {
	if ollamaURL != "" {
		var engineOnly []string
		fs.Visit(func(f *flag.Flag) {
			if f.Name == "ctx" || f.Name == "keep-alive" || f.Name == "set" {
				engineOnly = append(engineOnly, "--"+f.Name)
			}
		})
		if len(engineOnly) > 0 {
			return nil, "", nil, fmt.Errorf("%s only apply to alpaca's own engine; Ollama sets these itself", strings.Join(engineOnly, " and "))
		}
		daemon, err := ollama.New(ollamaURL)
		if err != nil {
			return nil, "", nil, err
		}
		probeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		version, err := daemon.Version(probeCtx)
		cancel()
		if err != nil {
			return nil, "", nil, client.UnreachableOllama(daemon.BaseURL(), err)
		}
		return daemon, version, func() {}, nil
	}

	binary, _, err := engine.Locate()
	if err != nil {
		return nil, "", nil, err
	}
	store, err := models.OpenDefault()
	if err != nil {
		return nil, "", nil, err
	}
	opts := engineOptions(binary, store, log, sets)
	if ctxSize < 0 {
		return nil, "", nil, fmt.Errorf("--ctx must be positive")
	}
	if ctxSize > 0 {
		opts.Context = ctxSize
	}
	if keepAlive != 0 {
		opts.KeepAlive = keepAlive
		if keepAlive > 0 && keepAlive < time.Second {
			opts.KeepAlive = time.Second
		}
	}
	mgr := engine.New(opts)
	version, err := mgr.Version(context.Background())
	if err != nil {
		return nil, "", nil, fmt.Errorf("the engine at %s does not run: %w", binary, err)
	}
	return mgr, version, mgr.Close, nil
}

// waitForRelease blocks until done closes, and reports false if limit passes
// first. A nil channel means there is no port forward to wait for.
func waitForRelease(done <-chan struct{}, limit time.Duration) bool {
	if done == nil {
		return true
	}
	select {
	case <-done:
		return true
	case <-time.After(limit):
		return false
	}
}

// wsaeaddrinuse is Winsock's "address in use". Windows reports that rather
// than the errno, and package syscall has no name for it.
const wsaeaddrinuse = syscall.Errno(10048)

// addrInUse reports whether a listen failed because the port is taken.
//
// It asks the error rather than reading it: the wording is the system's
// strerror text and is not the same everywhere. On unix the chain unwraps to
// EADDRINUSE. On Windows syscall.EADDRINUSE is a constant Go invented, which
// the system never returns, so the Winsock code is checked by value instead.
// The substring test stays as a fallback for an error that reaches here
// already flattened to text.
func addrInUse(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, syscall.EADDRINUSE) || errors.Is(err, wsaeaddrinuse) {
		return true
	}
	return strings.Contains(err.Error(), "address already in use")
}

// listenerPort reports the TCP port a listener holds, which is not the one
// asked for when that was 0. The requested port is the fallback for a listener
// that is not TCP.
func listenerPort(ln net.Listener, requested int) int {
	if addr, ok := ln.Addr().(*net.TCPAddr); ok && addr.Port != 0 {
		return addr.Port
	}
	return requested
}

// validatePort checks --port before anything has been started. Out of range,
// it was only caught by net.Listen, after ollama had been probed and the
// identity loaded or minted, as "listen tcp: address 70000: invalid port".
func validatePort(port int) error {
	if port < 0 || port > 65535 {
		return fmt.Errorf("--port wants a number from 0 to 65535 (0 picks a free port), got %d", port)
	}
	return nil
}

// validatePublic checks --public before anything has been started.
//
// The address goes into the certificate's SANs and the connect string. A
// malformed one was dropped from the first without a word and refused by the
// second, but only once the port was bound, mDNS was announcing, and the
// router had been asked for a forward. Empty means the flag was not given.
func validatePublic(addr string) error {
	if addr == "" {
		return nil
	}
	malformed := fmt.Errorf("--public wants HOST:PORT, e.g. home.example.com:8080 (got %q)", addr)

	host, port, err := net.SplitHostPort(addr)
	if err != nil || host == "" {
		return malformed
	}
	// The same characters the connect string refuses in a host, so nothing
	// passes here only to be turned away later.
	if strings.ContainsAny(host, `/?#@\`) || strings.ContainsFunc(addr, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) {
		return malformed
	}
	if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
		return fmt.Errorf("--public wants HOST:PORT with a port from 1 to 65535, "+
			"e.g. home.example.com:8080 (got %q)", addr)
	}
	return nil
}

// certHosts collects the names and addresses to put in the certificate's SANs.
//
// alpaca's own client pins the fingerprint and ignores these, but anything else
// aimed at the gateway — curl, a browser, another OpenAI-compatible tool — does
// check them.
func certHosts(publicAddr string) []string {
	hosts := []string{"localhost", "127.0.0.1", "::1"}
	if hostname, err := os.Hostname(); err == nil && hostname != "" {
		hosts = append(hosts, hostname)
		if !strings.HasSuffix(hostname, ".local") {
			hosts = append(hosts, hostname+".local")
		}
	}
	for _, ip := range netx.AllIPs() {
		hosts = append(hosts, ip.String())
	}
	if publicAddr != "" {
		if host, _, err := net.SplitHostPort(publicAddr); err == nil {
			hosts = append(hosts, host)
		}
	}
	return hosts
}

func trimHints(endpoints []string) []string {
	if len(endpoints) > maxLANHints {
		return endpoints[:maxLANHints]
	}
	return endpoints
}

func firstModelName(models []ollama.Model) string {
	if len(models) == 0 {
		return ""
	}
	return models[0].Name
}

// ---------------------------------------------------------------------------
// Banner
// ---------------------------------------------------------------------------

type bannerInfo struct {
	identity      *config.Server
	fresh         bool
	port          int
	models        int
	firstModel    string
	backend       string
	trusted       []string
	public        string
	publicKind    string
	mapErr        error
	fingerprint   string
	connectString string
	quiet         bool
	mdns          bool
	search        string
}

// freshIdentityNote is shown when any part of the identity was minted on this
// start. That is a first run, but also a server.json that had lost its id or
// its key and had only that part replaced, so it does not say "first run".
const freshIdentityNote = "(new identity — saved and reused from now on)"

func printBanner(info bannerInfo) {
	// The chat interface's terracotta palette, so `serve` and `chat` read as
	// two faces of one program. lipgloss degrades the hex values to the
	// nearest 256-colour entries on terminals without truecolor.
	var (
		title  = lipgloss.NewStyle().Foreground(lipgloss.Color("#E0A177")).Bold(true)
		ok     = lipgloss.NewStyle().Foreground(lipgloss.Color("#D9A283"))
		bad    = lipgloss.NewStyle().Foreground(lipgloss.Color("#6F6459"))
		key    = lipgloss.NewStyle().Foreground(lipgloss.Color("#E4BA9B")).Bold(true)
		muted  = lipgloss.NewStyle().Foreground(lipgloss.Color("#6F6459"))
		accent = lipgloss.NewStyle().Foreground(lipgloss.Color("#E0A177")).Bold(true)
	)

	out := os.Stdout
	fmt.Fprintln(out)

	summary := fmt.Sprintf("serving %d model", info.models)
	if info.models != 1 {
		summary += "s"
	}
	if info.firstModel != "" {
		summary = fmt.Sprintf("serving %s", info.firstModel)
		if info.models > 1 {
			summary += fmt.Sprintf(" and %d more", info.models-1)
		}
	}
	fmt.Fprintf(out, "  %s  %s %s\n", title.Render("alpaca"), summary,
		muted.Render(fmt.Sprintf("· %s · port %d", info.backend, info.port)))
	fmt.Fprintln(out)

	// Routes, laid out as a table whose columns fit the widest entry — IPv6
	// literals are long enough to wreck any fixed width.
	type row struct{ label, endpoint, note string }
	var rows []row

	for _, endpoint := range info.trusted {
		host, _, err := net.SplitHostPort(endpoint)
		if err != nil {
			continue
		}
		reach := netx.ClassifyIP(net.ParseIP(host))
		rows = append(rows, row{reach.Label(), endpoint, reach.Note()})
	}
	if info.public != "" {
		rows = append(rows, row{"internet", info.public, info.publicKind + " · tls"})
	}

	labelWidth, endpointWidth := 0, 0
	for _, r := range rows {
		labelWidth = max(labelWidth, len(r.label))
		endpointWidth = max(endpointWidth, len(r.endpoint))
	}

	fmt.Fprintln(out, muted.Render("  reachable at"))
	for _, r := range rows {
		fmt.Fprintf(out, "    %s %-*s  %-*s  %s\n",
			ok.Render("✓"), labelWidth, r.label, endpointWidth, r.endpoint, muted.Render(r.note))
	}

	if info.public == "" && info.mapErr != nil {
		fmt.Fprintf(out, "    %s %-*s  %s\n",
			bad.Render("✗"), labelWidth, "internet", muted.Render(shortenError(info.mapErr)))
		fmt.Fprintf(out, "      %s\n",
			muted.Render("LAN and tailnet still work. For access from anywhere else, enable"))
		fmt.Fprintf(out, "      %s\n",
			muted.Render("UPnP/NAT-PMP on the router, or forward a port and pass --public HOST:PORT."))
	}
	if !info.mdns {
		fmt.Fprintf(out, "    %s %-*s  %s\n", bad.Render("✗"), labelWidth, "discovery",
			muted.Render("mdns announcements disabled"))
	}
	fmt.Fprintln(out)

	mark := bad.Render("✗")
	if strings.HasPrefix(info.search, "on ") {
		mark = ok.Render("✓")
	}
	fmt.Fprintf(out, "  %s %s %s\n", muted.Render("web search"), mark, muted.Render(info.search))
	fmt.Fprintln(out)

	// The connect string.
	if !info.quiet {
		fmt.Fprintln(out, muted.Render("  run this on every other machine"))
		fmt.Fprintln(out)
		fmt.Fprintf(out, "    %s %s\n", accent.Render("alpaca link"), info.connectString)
		fmt.Fprintln(out)
		fmt.Fprintln(out, muted.Render("  that string contains the API key — treat it like a password"))
		fmt.Fprintln(out)
	}

	fmt.Fprintf(out, "  %s %s\n", muted.Render("api key    "), key.Render(info.identity.APIKey))
	fmt.Fprintf(out, "  %s %s\n", muted.Render("cert sha256"), muted.Render(info.fingerprint[:32]+"…"))
	if info.fresh {
		fmt.Fprintln(out)
		fmt.Fprintln(out, muted.Render("  "+freshIdentityNote))
	}

	fmt.Fprintln(out)
	fmt.Fprintln(out, muted.Render("  ctrl-c to stop"))
	fmt.Fprintln(out)
}

// shortenError keeps the banner readable when port mapping fails with a long
// joined error from both protocols.
func shortenError(err error) string {
	text := err.Error()
	if idx := strings.IndexByte(text, '\n'); idx > 0 {
		text = text[:idx] + " …"
	}
	if len(text) > 90 {
		// Back up to the start of a character: a router's error text is not
		// always ASCII, and half of one prints as garbage.
		cut := 90
		for cut > 0 && !utf8.RuneStart(text[cut]) {
			cut--
		}
		text = text[:cut] + "…"
	}
	return "unavailable: " + text
}

// ignoredSearchFlags returns a warning when search was tuned but never turned
// on, or "" when there is nothing to say. given is the flags that were passed.
//
// --search-url on its own reads like enough to enable search, and it is not:
// without --search the server starts with search off and the other flags are
// dropped. That is worth a line, not a refusal to start.
func ignoredSearchFlags(kind string, given []string) string {
	if strings.TrimSpace(kind) != "" {
		return ""
	}
	var ignored []string
	for _, name := range given {
		switch name {
		case "search-url":
			ignored = append(ignored, "--"+name)
		}
	}
	switch len(ignored) {
	case 0:
		return ""
	case 1:
		return "warning: " + ignored[0] + " has no effect without --search searxng"
	default:
		return "warning: " + strings.Join(ignored[:len(ignored)-1], ", ") + " and " +
			ignored[len(ignored)-1] + " have no effect without --search searxng"
	}
}

// buildSearch wires up the search provider named on the command line.
//
// The instance is pinged rather than queried: that confirms it is up using one
// local request, without sending anything to an upstream engine just to check.
func buildSearch(kind, instanceURL string, own *ownSearch) (search.Provider, string, error) {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "":
		if p := own.current(); p != nil {
			return p, "on · alpaca's own SearXNG, started on the first search", nil
		}
		return nil, "off — `alpaca install search` (or /install search in a chat) turns it on", nil

	case "none", "off":
		return nil, "off", nil

	case "searxng":
		if instanceURL == "" {
			instanceURL = "http://localhost:8888"
		}
		provider, err := search.NewSearXNG(instanceURL)
		if err != nil {
			return nil, "", err
		}

		note := "on · " + provider.Name()
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		err = provider.Ping(ctx)
		cancel()
		if err != nil {
			// Not fatal: the instance may still be starting. The model simply
			// gets a clear failure back if it tries to search.
			fmt.Fprintf(os.Stderr, "warning: %v\n", err)
			note = "on · " + provider.Name() + " (not responding yet)"
		}

		// Repeat queries within a conversation are common, and every one saved
		// is one fewer round trip out of the network.
		return search.NewCached(provider, 10*time.Minute, 128), note, nil

	default:
		return nil, "", fmt.Errorf("unknown search provider %q (supported: searxng)", kind)
	}
}
