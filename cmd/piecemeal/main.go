// Command piecemeal is a BitTorrent client with a native REST API, a
// qBittorrent-compatible WebAPI and an embedded web UI.
//
// Usage:
//
//	piecemeal                 run the daemon, configured by PIECEMEAL_* variables
//	piecemeal hash-password   read a password on stdin, print its argon2id hash
//	piecemeal openapi         print the native API's OpenAPI document
//	piecemeal healthcheck     check /healthz of the piecemeal on PIECEMEAL_ADDR, for container healthchecks
//	piecemeal backup FILE     copy the database in PIECEMEAL_DATA_DIR to FILE; works while piecemeal runs
//	piecemeal restore FILE    replace the database with a backup; piecemeal must be stopped
//	piecemeal import transmission|qbittorrent DIR [--map FROM=TO]... [--trust-data] [--dry-run]
//	                          import another client's torrents; piecemeal must be stopped
//	piecemeal version         print the version
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"golang.org/x/term"

	"github.com/sebdanielsson/piecemeal/internal/api"
	"github.com/sebdanielsson/piecemeal/internal/auth"
	"github.com/sebdanielsson/piecemeal/internal/config"
	"github.com/sebdanielsson/piecemeal/internal/engine"
	"github.com/sebdanielsson/piecemeal/internal/fetch"
	"github.com/sebdanielsson/piecemeal/internal/logbuf"
	"github.com/sebdanielsson/piecemeal/internal/metrics"
	"github.com/sebdanielsson/piecemeal/internal/natpmp"
	"github.com/sebdanielsson/piecemeal/internal/netbind"
	"github.com/sebdanielsson/piecemeal/internal/qbit"
	"github.com/sebdanielsson/piecemeal/internal/rss"
	"github.com/sebdanielsson/piecemeal/internal/settings"
	"github.com/sebdanielsson/piecemeal/internal/store"
	"github.com/sebdanielsson/piecemeal/internal/watch"
	"github.com/sebdanielsson/piecemeal/internal/webui"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	os.Exit(realMain())
}

func realMain() int {
	cmd := ""
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	switch cmd {
	case "":
	case "version", "-version", "--version":
		fmt.Println(version)
		return 0
	case "hash-password":
		if err := hashPassword(os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	case "openapi":
		if err := writeOpenAPI(os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	case "healthcheck":
		if err := healthcheck(os.Getenv("PIECEMEAL_ADDR")); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	case "import":
		if err := importTorrents(context.Background(), os.Args[2:], os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	case "backup", "restore":
		if len(os.Args) != 3 {
			fmt.Fprintf(os.Stderr, "usage: piecemeal %s FILE\n", cmd)
			return 2
		}
		if err := backupOrRestore(context.Background(), cmd, os.Args[2], os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q; see the package documentation\n", cmd)
		return 2
	}

	cfg, err := config.FromOS()
	if err != nil {
		fmt.Fprintln(os.Stderr, "configuration:", err)
		return 2
	}
	logs := logbuf.New(2000)
	log := newLogger(cfg, logs)
	slog.SetDefault(log)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, cfg, log, logs); err != nil {
		log.Error("piecemeal stopped", "error", err)
		return 1
	}
	return 0
}

func newLogger(cfg config.Config, logs *logbuf.Buffer) *slog.Logger {
	var level slog.Level
	_ = level.UnmarshalText([]byte(cfg.LogLevel))
	opts := &slog.HandlerOptions{Level: level}
	var h slog.Handler = slog.NewJSONHandler(os.Stderr, opts)
	if cfg.LogFormat == "text" {
		h = slog.NewTextHandler(os.Stderr, opts)
	}
	return slog.New(logs.Handler(h))
}

func run(ctx context.Context, cfg config.Config, log *slog.Logger, logs *logbuf.Buffer) error {
	log.Info("piecemeal starting", "version", version, "addr", cfg.Addr, "dataDir", cfg.DataDir, "downloadDir", cfg.DownloadDir)
	for _, d := range []string{cfg.DataDir, cfg.DownloadDir, cfg.WatchDir} {
		if d == "" {
			continue
		}
		if err := os.MkdirAll(d, 0o750); err != nil {
			return err
		}
	}
	if err := engine.CheckRoots(cfg.AllowedRoots, cfg.DataDir, cfg.QBittorrentWebUIDir); err != nil {
		return err
	}
	unlock, err := store.LockDataDir(cfg.DataDir)
	if err != nil {
		return err
	}
	defer unlock()
	st, err := store.Open(ctx, cfg.DataDir)
	if err != nil {
		return err
	}
	defer func() {
		if err := st.Close(); err != nil {
			log.Error("closing database", "error", err)
		}
	}()

	sm, err := settings.Load(ctx, st, settings.Defaults(cfg.DownloadDir), os.Environ())
	if err != nil {
		return err
	}

	// With NAT-PMP, map the port first so the client starts listening on
	// it, then follow the gateway when it moves the mapping.
	var eng atomic.Pointer[engine.Engine]
	var mapper *natpmp.Mapper
	bind, err := netbind.New(cfg.BindInterface)
	if err != nil {
		return fmt.Errorf("PIECEMEAL_BIND_INTERFACE: %w", err)
	}
	if bind != nil {
		// Bound sockets can't be made on an interface that doesn't exist;
		// a restart policy brings piecemeal back once it does.
		if bind.State().Index == 0 {
			return fmt.Errorf("PIECEMEAL_BIND_INTERFACE: there is no network interface %q", bind.Name())
		}
		// Every name lookup goes through it too, SSO's and those for
		// hosts on PIECEMEAL_FETCH_ALLOWED_NETWORKS included, so no
		// tracker's name leaves another way. Only a name server on
		// loopback is asked directly.
		net.DefaultResolver = bind.Resolver()
	}
	ecfg := engine.Config{
		DataDir: cfg.DataDir, AllowedRoots: cfg.AllowedRoots, Mmap: cfg.Mmap, DisableIPv6: cfg.DisableIPv6,
		ListenHost: cfg.ListenHost, Bind: bind,
	}
	if cfg.NATPMPGateway != nil {
		mapper = natpmp.New(cfg.NATPMPGateway, log.With("component", "natpmp"))
		first := make(chan int, 1)
		mapper.OnPort = func(port int) {
			if e := eng.Load(); e != nil {
				if err := e.SetPort(port); err != nil {
					log.Error("moving to the forwarded port", "port", port, "error", err)
				}
				return
			}
			select {
			case first <- port:
			default:
			}
		}
		go mapper.Run(ctx)
		ecfg.PortForwarded = true
		select {
		case ecfg.InitialPort = <-first:
		case <-time.After(30 * time.Second):
			log.Warn("no NAT-PMP mapping yet; starting on a random port until there is one")
		case <-ctx.Done():
			return nil
		}
	}

	e, err := engine.New(ctx, ecfg, st, sm, log.With("component", "engine"))
	if err != nil {
		return err
	}
	eng.Store(e)
	defer func() {
		if err := e.Close(); err != nil {
			log.Error("closing engine", "error", err)
		}
	}()
	if mapper != nil {
		if p := mapper.Status().Port; p != 0 && p != e.Port() {
			if err := e.SetPort(p); err != nil {
				log.Error("moving to the forwarded port", "port", p, "error", err)
			}
		}
	}

	if cfg.WatchDir != "" {
		w := &watch.Watcher{
			Dir: cfg.WatchDir, Interval: 5 * time.Second, Settle: 3 * time.Second, Adder: e,
			Log: log.With("component", "watch"),
		}
		go w.Run(ctx)
	}

	authSvc, err := auth.New(ctx, auth.Config{
		AdminUsername: cfg.AdminUsername, AdminPasswordHash: cfg.AdminPasswordHash, LocalLogin: cfg.LocalLogin,
		SecureCookies: cfg.SecureCookies, TrustedProxies: cfg.TrustedProxies,
	}, st, log.With("component", "auth"))
	if err != nil {
		return err
	}
	go pruneSessions(ctx, authSvc, log)
	var oidcLogin *auth.OIDC
	if o := cfg.OIDC; o.Issuer != "" {
		oidcLogin = auth.NewOIDC(auth.OIDCConfig{
			Issuer: o.Issuer, ClientID: o.ClientID, ClientSecret: o.ClientSecret, RedirectURL: o.RedirectURL,
			Name: o.Name, GroupsClaim: o.GroupsClaim, Scopes: o.Scopes, AllowedGroups: o.AllowedGroups, AdminGroups: o.AdminGroups,
		}, authSvc)
		log.Info("OIDC sign-in enabled", "issuer", o.Issuer, "redirect", o.RedirectURL)
	}

	// One fetcher for torrent URLs and feeds, so both send the download
	// cookies.
	fetcher := fetch.New(cfg.FetchAllowedNetworks, bind)
	fetcher.SetProxy(fetchProxy(sm.Get()))
	sm.Subscribe(func(old, cur settings.Settings) {
		if p := fetchProxy(cur); !reflect.DeepEqual(p, fetchProxy(old)) {
			fetcher.SetProxy(p)
		}
	})
	feeds, err := rss.New(ctx, rss.Deps{Store: st, Settings: sm, Fetcher: fetcher, Engine: e, Log: log.With("component", "rss")})
	if err != nil {
		return err
	}
	go feeds.Run(ctx)

	mux, nativeAPI := routes(routeDeps{
		cfg: cfg, engine: e, settings: sm, auth: authSvc, oidc: oidcLogin, store: st, fetcher: fetcher, rss: feeds,
		logs: logs, mapper: mapper, log: log,
	})

	srv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           hostCheck(cfg.AllowedHosts, mux),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		// No ReadTimeout or WriteTimeout: either would cut the event stream
		// (net/http cancels the request context at the read deadline). Huma
		// bounds request bodies itself.
	}
	srv.RegisterOnShutdown(nativeAPI.Close)
	errc := make(chan error, 1)
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errc <- fmt.Errorf("http server: %w", err)
		}
		close(errc)
	}()
	log.Info("piecemeal ready", "addr", cfg.Addr, "peerPort", e.Port())

	select {
	case <-ctx.Done():
		log.Info("shutting down")
	case err := <-errc:
		return err
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Warn("http shutdown", "error", err)
	}
	return nil
}

// fetchProxy is the proxy for torrent files and feeds.
func fetchProxy(s settings.Settings) fetch.Proxy {
	return fetch.Proxy{Server: s.ProxyServer(), TorrentFiles: s.ProxyTorrentFiles, Feeds: s.ProxyRSS}
}

type routeDeps struct {
	cfg      config.Config
	engine   *engine.Engine
	settings *settings.Manager
	auth     *auth.Service
	oidc     *auth.OIDC
	store    *store.Store
	fetcher  *fetch.Fetcher
	rss      *rss.Manager
	logs     *logbuf.Buffer
	mapper   *natpmp.Mapper
	log      *slog.Logger
}

// routes builds the HTTP handler: health checks, metrics, the native and
// qBittorrent APIs, and the web UI.
func routes(d routeDeps) (*http.ServeMux, *api.API) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok\n")
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		if d.mapper != nil && !d.mapper.Ready() {
			http.Error(w, "waiting for a NAT-PMP port mapping\n", http.StatusServiceUnavailable)
			return
		}
		if name, up := d.engine.BoundInterface(); !up {
			http.Error(w, "network interface "+name+" is down: nothing goes out\n", http.StatusServiceUnavailable)
			return
		}
		_, _ = io.WriteString(w, "ok\n")
	})
	if d.cfg.Metrics != "off" {
		reg := prometheus.NewRegistry()
		reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}), metrics.NewCollector(d.engine))
		h := promhttp.HandlerFor(reg, promhttp.HandlerOpts{})
		if d.cfg.Metrics == "auth" {
			h = requireAuth(d.auth, h)
		}
		mux.Handle("GET /metrics", h)
	}
	fetcher := d.fetcher
	if fetcher == nil {
		fetcher = fetch.New(d.cfg.FetchAllowedNetworks, nil)
	}
	nativeAPI := api.New(mux, api.Deps{
		Version: version, StartedAt: time.Now(), Engine: d.engine, Settings: d.settings, Auth: d.auth,
		Fetcher: fetcher, Logs: d.logs, NATPMP: d.mapper, OIDC: d.oidc, RSS: d.rss, Store: d.store, Log: d.log.With("component", "api"),
		System: api.SystemInfo{
			DataDir: d.cfg.DataDir, DownloadDir: d.cfg.DownloadDir, WatchDir: d.cfg.WatchDir, AllowedRoots: d.cfg.AllowedRoots,
		},
	})
	q := qbit.New(qbit.Deps{
		Engine: d.engine, Settings: d.settings, Auth: d.auth, Fetcher: fetcher, Store: d.store, RSS: d.rss, Logs: d.logs,
		Log: d.log.With("component", "qbit"), HTTPPort: httpPort(d.cfg.Addr), AltWebUI: d.cfg.QBittorrentWebUIDir != "",
		AllowedHosts: d.cfg.AllowedHosts,
	})
	// Method-specific patterns, so they and the web UI's "GET /" don't
	// conflict; the qBittorrent API answers 405 itself for the wrong one.
	mux.Handle("GET "+qbit.Prefix, q)
	mux.Handle("POST "+qbit.Prefix, q)
	if dir := d.cfg.QBittorrentWebUIDir; dir != "" {
		// An alternative qBittorrent web UI calls the API relative to where
		// it is served.
		const at = "/qbittorrent"
		mux.Handle("GET "+at+qbit.Prefix, http.StripPrefix(at, q))
		mux.Handle("POST "+at+qbit.Prefix, http.StripPrefix(at, q))
		mux.Handle("GET "+at+"/", http.StripPrefix(at, webui.Alternative(dir)))
		d.log.Info("serving a qBittorrent web UI", "path", at+"/", "dir", dir)
	}
	mux.Handle("GET /", webui.Handler())
	return mux, nativeAPI
}

// httpPort is the port of a listen address such as ":8080", or 8080.
func httpPort(addr string) int {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return 8080
	}
	p, err := strconv.Atoi(port)
	if err != nil {
		return 8080
	}
	return p
}

// requireAuth lets through sessions and API keys with the full or read-only
// scope.
func requireAuth(a *auth.Service, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, err := a.Authenticate(r, auth.CookieWeb)
		if err != nil || p.Scope == auth.ScopeQBittorrent {
			w.Header().Set("WWW-Authenticate", `Bearer realm="piecemeal"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func pruneSessions(ctx context.Context, a *auth.Service, log *slog.Logger) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		if err := a.PruneSessions(ctx); err != nil && ctx.Err() == nil {
			log.Warn("pruning sessions", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func hashPassword(in *os.File, out io.Writer) error {
	var pw string
	if term.IsTerminal(int(in.Fd())) {
		fmt.Fprint(os.Stderr, "Password: ")
		b, err := term.ReadPassword(int(in.Fd()))
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return err
		}
		pw = string(b)
	} else {
		line, err := bufio.NewReader(in).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		pw = strings.TrimRight(line, "\r\n")
	}
	if pw == "" {
		return errors.New("empty password")
	}
	h, err := auth.HashPassword(pw)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, h)
	return err
}

// backupOrRestore runs the backup and restore commands on the data
// directory of the configuration in the environment.
func backupOrRestore(ctx context.Context, cmd, file string, out io.Writer) error {
	cfg, err := config.FromOS()
	if err != nil {
		return fmt.Errorf("configuration: %w", err)
	}
	if cmd == "backup" {
		if err := store.BackupFile(ctx, cfg.DataDir, file); err != nil {
			return err
		}
		_, err := fmt.Fprintf(out, "backed up %s to %s\n", cfg.DataDir, file)
		return err
	}
	replaced, err := store.Restore(ctx, cfg.DataDir, file)
	if err != nil {
		return err
	}
	if replaced != "" {
		_, _ = fmt.Fprintf(out, "kept the database it replaced as %s\n", replaced)
	}
	_, err = fmt.Fprintf(out, "restored %s into %s\n", file, cfg.DataDir)
	return err
}

// healthcheck asks the local piecemeal listening on addr (":8080" when
// empty) for /healthz. Images built on distroless have no curl or wget.
func healthcheck(addr string) error {
	if addr == "" {
		addr = ":8080"
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("PIECEMEAL_ADDR %q: %w", addr, err)
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get("http://" + net.JoinHostPort(host, port) + "/healthz") //nolint:gosec // the local server's own address
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("/healthz: %s", resp.Status)
	}
	return nil
}

func writeOpenAPI(w io.Writer) error {
	a := api.New(http.NewServeMux(), api.Deps{Version: "dev"})
	b, err := json.MarshalIndent(a.OpenAPI(), "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "%s\n", b)
	return err
}
