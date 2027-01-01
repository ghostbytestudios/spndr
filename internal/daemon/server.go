package daemon

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/ghostbytestudios/spndr/internal/core"
	"github.com/ghostbytestudios/spndr/internal/httpx"
	"github.com/ghostbytestudios/spndr/internal/keystore"
	"github.com/ghostbytestudios/spndr/internal/store"
	"github.com/ghostbytestudios/spndr/internal/ui"
)

const closeLimit = 4 * time.Second

type Switchyard interface {
	Start()
	Close(ctx context.Context) error
	Control() http.Handler
	Public() http.Handler
}

type Runtime struct {
	Home       string
	Port       func() int
	Store      *store.Store
	Keys       keystore.Store
	Pricing    func() *core.Pricing
	Config     func() core.Config
	SaveConfig func(change func(*core.Config)) error
	Tokens     *RunTokens
	Publish    func(event any)
	Log        func(level, message string)
}

type Options struct {
	Home       string
	Port       *int
	Host       string
	Keys       keystore.Store
	Upstreams  map[core.Provider]string
	Client     *http.Client
	Now        func() time.Time
	LogStderr  bool
	Timeouts   Timeouts
	Nonce      string
	Switchyard func(Runtime) (Switchyard, error)
}

type Daemon struct {
	Nonce string

	home              string
	port              int
	adminToken        string
	store             *store.Store
	keys              keystore.Store
	logger            *Logger
	events            *EventHub
	approvals         *ApprovalQueue
	proxy             *proxy
	server            *http.Server
	startedAt         time.Time
	overrides         map[core.Provider]string
	basePricing       *core.Pricing
	prices            atomic.Pointer[core.Pricing]
	configMu          sync.Mutex
	current           atomic.Pointer[core.Config]
	switchyard        Switchyard
	switchyardProblem string
	closing           atomic.Bool
	closeOnce         sync.Once
	served            chan struct{}
}

func New(options Options) (*Daemon, error) {
	if options.Host != "" && options.Host != core.DefaultHost {
		return nil, core.Errorf("host", "Spndr only binds to 127.0.0.1.")
	}
	home := options.Home
	admin, err := EnsureAdminToken(home)
	if err != nil {
		return nil, err
	}
	config, err := core.EnsureConfig(home)
	if err != nil {
		return nil, err
	}
	pricing, err := core.LoadPricing(home)
	if err != nil {
		return nil, err
	}
	keys := options.Keys
	if keys == nil {
		if keys, err = keystore.New(home); err != nil {
			return nil, err
		}
	}
	port := config.Port
	if options.Port != nil {
		port = *options.Port
	}
	listener, err := net.Listen("tcp4", net.JoinHostPort(core.DefaultHost, strconv.Itoa(port)))
	if err != nil {
		if errors.Is(err, syscall.EADDRINUSE) || addressInUse(err) {
			return nil, core.Errorf("port_in_use", "Port %d is already in use on 127.0.0.1.", port)
		}
		return nil, err
	}
	d, err := build(options, listener, admin, config, pricing, keys)
	if err != nil {
		listener.Close()
		return nil, err
	}
	return d, nil
}

func build(options Options, listener net.Listener, admin string, config core.Config, pricing *core.Pricing, keys keystore.Store) (*Daemon, error) {
	address, ok := listener.Addr().(*net.TCPAddr)
	if !ok || !address.IP.Equal(net.IPv4(127, 0, 0, 1)) {
		return nil, core.Errorf("host", "Spndr refused to bind to anything except 127.0.0.1.")
	}
	logger, err := NewLogger(options.Home, options.LogStderr)
	if err != nil {
		return nil, err
	}
	overrides, err := resolveOverrides(options.Upstreams, logger)
	if err != nil {
		logger.Close()
		return nil, err
	}
	data, err := store.Open(options.Home)
	if err != nil {
		logger.Close()
		return nil, err
	}
	if err := data.DiscardReservations(); err != nil {
		data.Close()
		logger.Close()
		return nil, err
	}
	nonce := strings.TrimSpace(options.Nonce)
	if nonce == "" {
		nonce = hex.EncodeToString(core.RandomBytes(16))
	}
	d := &Daemon{
		Nonce: nonce, home: options.Home, port: address.Port, adminToken: admin, store: data, keys: keys,
		logger: logger, events: NewEventHub(), approvals: NewApprovalQueue(), startedAt: time.Now(),
		overrides: overrides, basePricing: pricing, served: make(chan struct{}),
		switchyardProblem: "Switchyard is not in this build of Spndr.",
	}
	d.apply(config)
	if os.Getenv("SPNDR_KEYSTORE") == "memory" {
		logger.Warnf("SPNDR_KEYSTORE=memory is a test backend. Provider keys are stored in plaintext in the Spndr home directory.")
	}
	now := options.Now
	if now == nil {
		now = time.Now
	}
	client := options.Client
	if client == nil {
		client = &http.Client{Transport: newTransport()}
	}
	noRedirects := *client
	noRedirects.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	runs := NewRunTokens()
	d.proxy = &proxy{
		store: data, keys: keys, pricing: d.pricing, upstream: d.upstream, logger: logger, events: d.events,
		approvals: d.approvals, runs: runs, client: &noRedirects, timeouts: options.Timeouts.withDefaults(), now: now,
		inflight: map[*exchange]struct{}{},
	}
	if options.Switchyard != nil {
		service, err := options.Switchyard(Runtime{
			Home: options.Home, Port: d.Port, Store: data, Keys: keys, Pricing: d.pricing, Config: d.config,
			SaveConfig: d.saveConfig, Tokens: runs, Publish: d.events.Publish, Log: logger.Log,
		})
		if err != nil {
			d.switchyardProblem = "Switchyard could not start: " + core.Redact(err.Error())
			logger.Errorf("%s", d.switchyardProblem)
		} else {
			d.switchyard = service
		}
	}
	if waiting, err := ensurePairingCode(options.Home, time.Now()); err != nil {
		logger.Errorf("the pairing code was not stored: %s", err)
	} else if waiting {
		logger.Infof("A pairing code is waiting in the Spndr home directory. It expires in 10 minutes.")
	}
	d.server = &http.Server{
		Handler:           http.HandlerFunc(d.handle),
		ReadHeaderTimeout: 20 * time.Second,
		IdleTimeout:       time.Minute,
		MaxHeaderBytes:    64 * 1024,
		ErrorLog:          log.New(logger, "", 0),
	}
	go func() {
		defer close(d.served)
		if err := d.server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Errorf("the HTTP server stopped: %s", err)
		}
	}()
	logger.Infof("listening on %s", d.URL())
	if d.switchyard != nil {
		d.switchyard.Start()
	}
	return d, nil
}

func (d *Daemon) Port() int    { return d.port }
func (d *Daemon) Home() string { return d.home }
func (d *Daemon) Host() string { return core.DefaultHost }
func (d *Daemon) URL() string  { return fmt.Sprintf("http://127.0.0.1:%d", d.port) }

func (d *Daemon) pricing() *core.Pricing { return d.prices.Load() }
func (d *Daemon) config() core.Config    { return *d.current.Load() }

func (d *Daemon) apply(config core.Config) {
	d.current.Store(&config)
	d.prices.Store(d.basePricing.WithCustom(config.Custom))
}

func (d *Daemon) saveConfig(change func(*core.Config)) error {
	d.configMu.Lock()
	defer d.configMu.Unlock()
	next := d.config()
	change(&next)
	if err := core.WriteConfig(d.home, next); err != nil {
		return err
	}
	d.apply(next)
	return nil
}

func (d *Daemon) upstream(provider core.Provider) string {
	if override := d.overrides[provider]; override != "" {
		return override
	}
	if provider == core.Custom {
		if custom := d.config().Custom; custom != nil {
			return custom.Root()
		}
		return ""
	}
	return core.Info(provider).BaseURL
}

func resolveOverrides(given map[core.Provider]string, logger *Logger) (map[core.Provider]string, error) {
	out := map[core.Provider]string{}
	for _, info := range core.Providers {
		chosen := given[info.ID]
		if chosen == "" {
			chosen = strings.TrimSpace(os.Getenv("SPNDR_UPSTREAM_" + strings.ToUpper(string(info.ID))))
		}
		if chosen == "" || chosen == info.BaseURL {
			continue
		}
		parsed, err := url.Parse(chosen)
		if err != nil || parsed.Host == "" && parsed.Scheme == "" {
			return nil, core.Errorf("upstream", "Upstream URL for %s is not a valid URL.", info.ID)
		}
		if parsed.Scheme != "http" && parsed.Scheme != "https" {
			return nil, core.Errorf("upstream", "Upstream URL for %s must be http or https.", info.ID)
		}
		logger.Warnf("Upstream override for %s sends that provider's key to %s. This is a test hook.", info.ID, chosen)
		out[info.ID] = strings.TrimRight(chosen, "/")
	}
	return out, nil
}

func (d *Daemon) handle(w http.ResponseWriter, r *http.Request) {
	if d.closing.Load() {
		httpx.Fail(w, http.StatusServiceUnavailable, "shutting_down", "Spndr is shutting down.")
		return
	}
	if !loopbackHost(r.Host) {
		httpx.Fail(w, http.StatusForbidden, "forbidden_host", "Spndr only accepts requests addressed to 127.0.0.1 or localhost.")
		return
	}
	path := cleanPath(r.URL.EscapedPath())
	if ui.Serve(w, r) {
		return
	}
	if r.Method == http.MethodGet && (path == "/health" || path == "/health/") {
		httpx.JSON(w, http.StatusOK, d.health(false))
		return
	}
	if path == apiPrefix || strings.HasPrefix(path, apiPrefix+"/") {
		d.serveAPI(w, r, path)
		return
	}
	if strings.HasPrefix(path, "/switchyard/api/") {
		if d.switchyard == nil {
			httpx.Fail(w, http.StatusServiceUnavailable, "switchyard_unavailable", d.switchyardProblem)
			return
		}
		d.switchyard.Public().ServeHTTP(w, r)
		return
	}
	route, ok := matchProvider(path)
	if !ok {
		httpx.Fail(w, http.StatusNotFound, "not_found",
			"No Spndr route at this path. Provider prefixes are "+prefixes()+".")
		return
	}
	d.proxy.serve(w, r, route)
}

func prefixes() string {
	names := make([]string, len(core.Providers))
	for i, info := range core.Providers {
		names[i] = "/" + string(info.ID)
	}
	return strings.Join(names[:len(names)-1], ", ") + ", and " + names[len(names)-1]
}

func (d *Daemon) Close() error {
	var failure error
	d.closeOnce.Do(func() {
		d.closing.Store(true)
		ctx, cancel := context.WithTimeout(context.Background(), closeLimit)
		defer cancel()
		if d.switchyard != nil {
			if err := d.switchyard.Close(ctx); err != nil {
				d.logger.Errorf("Switchyard did not close cleanly: %s", err)
			}
		}
		d.events.Close()
		d.approvals.Close()
		d.proxy.abortAll()
		if err := d.server.Shutdown(ctx); err != nil {
			d.server.Close()
		}
		<-d.served
		failure = errors.Join(d.store.Close(), d.logger.Close())
	})
	return failure
}
