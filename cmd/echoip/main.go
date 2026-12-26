// Command echoip answers HTTP requests with the IP address of the caller and
// its GeoIP data.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/ccharon/echoip/internal/iputil"
	"github.com/ccharon/echoip/internal/iputil/geo"
	"github.com/ccharon/echoip/internal/maxmind"
	"github.com/ccharon/echoip/internal/server"
)

// version is set at build time from the git tag.
var version = "dev"

// The MaxMind credentials. They are read from the environment rather than
// from flags, because flags are visible in the process list.
const (
	accountIDEnv  = "MAXMIND_ACCOUNT_ID"
	licenseKeyEnv = "GEOIP_LICENSE_KEY"
)

// MaxMind rebuilds GeoLite2 twice a week, and a check costs nothing while the
// edition is unchanged. The interval is whole hours, because MaxMind counts
// downloads per day and nothing below that resolution is useful here.
const defaultUpdateHours = 24

// The cache reports its size and evictions to the log at this interval. They
// are not served over HTTP: an endpoint for them would be one more path that
// anyone can reach, so the log is the smaller attack surface.
const cacheStatsInterval = time.Hour

// maxUpdateHours is the longest interval a time.Duration holds. A larger value
// would overflow to a negative interval, which turns the updater off.
const maxUpdateHours = int64(math.MaxInt64 / time.Hour)

type options struct {
	cityFile       string
	asnFile        string
	listen         string
	headers        []string
	trustedProxies []netip.Prefix
	cacheSize      int
	updateHours    int
	reverseLookup  bool
	showVersion    bool
}

// parsePrefix accepts a network in CIDR notation or a single address. Host
// bits in a network are an error, so a typo cannot widen it silently.
func parsePrefix(v string) (netip.Prefix, error) {
	if prefix, err := netip.ParsePrefix(v); err == nil {
		// Supplied addresses are unmapped, so a mapped prefix matches nothing.
		if prefix.Addr().Is4In6() {
			return netip.Prefix{}, fmt.Errorf("write %s as an IPv4 network", v)
		}
		if masked := prefix.Masked(); prefix != masked {
			return netip.Prefix{}, fmt.Errorf("%s has host bits set, write %s or a single address", v, masked)
		}
		return prefix, nil
	}
	addr, err := netip.ParseAddr(v)
	if err != nil {
		return netip.Prefix{}, fmt.Errorf("not an address or network: %s", v)
	}
	addr = addr.Unmap()
	return netip.PrefixFrom(addr, addr.BitLen()), nil
}

func parseFlags(args []string, output io.Writer) (*options, error) {
	var opts options

	fs := flag.NewFlagSet("echoip", flag.ContinueOnError)
	fs.SetOutput(output)
	fs.StringVar(&opts.cityFile, "c", "", "Path to the GeoIP city database")
	fs.StringVar(&opts.asnFile, "a", "", "Path to the GeoIP ASN database")
	fs.StringVar(&opts.listen, "l", ":8080", "Listening address")
	fs.BoolVar(&opts.reverseLookup, "r", false, "Perform reverse hostname lookups")
	fs.IntVar(&opts.cacheSize, "C", 0, "Size of the response cache. 0 disables caching")
	fs.IntVar(&opts.updateHours, "u", defaultUpdateHours,
		"Hours between checks for new GeoIP databases. Requires "+accountIDEnv+" and "+
			licenseKeyEnv+". 0 disables checking and asks for neither")
	fs.BoolVar(&opts.showVersion, "V", false, "Print the version and exit")
	fs.Func("H", "Header to trust for the remote IP, e.g. X-Real-IP. May be repeated", func(v string) error {
		opts.headers = append(opts.headers, v)
		return nil
	})
	fs.Func("T", "Network whose requests may set the headers from -H, e.g. 10.0.0.0/8 or a single "+
		"address. May be repeated. Without it every peer may set them", func(v string) error {
		prefix, err := parsePrefix(v)
		if err != nil {
			return err
		}
		opts.trustedProxies = append(opts.trustedProxies, prefix)
		return nil
	})

	if err := fs.Parse(args); err != nil {
		return nil, err
	}

	// flag prints its own errors before the usage, and these come the same way.
	var err error
	switch {
	case fs.NArg() != 0:
		err = fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	case opts.updateHours < 0:
		err = fmt.Errorf("-u must not be negative: %d", opts.updateHours)
	case int64(opts.updateHours) > maxUpdateHours:
		err = fmt.Errorf("-u must be at most %d: %d", maxUpdateHours, opts.updateHours)
	case opts.cacheSize < 0:
		err = fmt.Errorf("-C must not be negative: %d", opts.cacheSize)
	}
	if err != nil {
		_, _ = fmt.Fprintln(output, err)
		fs.Usage()
		return nil, err
	}

	return &opts, nil
}

// updateInterval is the flag value as a duration.
func (o *options) updateInterval() time.Duration {
	return time.Duration(o.updateHours) * time.Hour
}

// editions maps the GeoLite2 editions the updater downloads to the files the
// server reads.
func editions(cityFile, asnFile string) map[string]string {
	e := make(map[string]string)
	if cityFile != "" {
		e[maxmind.EditionCity] = cityFile
	}
	if asnFile != "" {
		e[maxmind.EditionASN] = asnFile
	}
	return e
}

func main() {
	// The request log is an audit trail, so every line needs its own time. A
	// supervisor that stamps as well leaves the two side by side.
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))

	opts, err := parseFlags(os.Args[1:], os.Stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		os.Exit(2)
	}

	if opts.showVersion {
		fmt.Println(version)
		return
	}

	if err := run(opts); err != nil {
		slog.Error("stopped", "error", err)
		os.Exit(1)
	}
}

// run serves until SIGINT or SIGTERM.
func run(opts *options) error {
	slog.Info("starting echoip", "version", version)

	updater := &maxmind.Updater{
		AccountID:  os.Getenv(accountIDEnv),
		LicenseKey: os.Getenv(licenseKeyEnv),
		Interval:   opts.updateInterval(),
		Databases:  editions(opts.cityFile, opts.asnFile),
	}
	if env := missingCredential(updater); env != "" {
		return fmt.Errorf("%s must be set to download the GeoIP databases", env)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// The first signal starts the shutdown. Restoring the default handling
	// right away lets a second one end the process while it waits.
	context.AfterFunc(ctx, stop)

	// Without a handler SIGHUP would end the process.
	hangup := make(chan os.Signal, 1)
	signal.Notify(hangup, syscall.SIGHUP)
	defer signal.Stop(hangup)

	// A missing or broken database only disables the lookups that need it.
	geoReader, err := geo.Open(opts.cityFile, opts.asnFile)
	if err != nil {
		slog.Warn("GeoIP lookups are limited", "error", err)
	}

	cache := server.NewCache(opts.cacheSize)
	if opts.cacheSize > 0 {
		go cache.LogStats(ctx, cacheStatsInterval)
	}
	reload := reloader(geoReader, cache)
	go reloadOnSignal(ctx, hangup, reload)
	cfg := serverConfig(opts, updater)

	if updater.Enabled() {
		// Databases that open are served while Run checks them in the
		// background. Only those that do not are worth holding up the start.
		if editions := unloaded(geoReader, updater.Databases); len(editions) > 0 {
			fetch(ctx, updater, editions, reload)
			// A signal during the download ends the start here.
			if ctx.Err() != nil {
				slog.Info("shutdown complete")
				return nil
			}
		}
		slog.Info("checking GeoIP databases periodically", "interval", updater.Interval)
		go updater.Run(ctx, reload)
	}

	srv := server.New(cfg, geoReader, cache)

	slog.Info("listening", "addr", opts.listen)
	if err := srv.ListenAndServe(ctx, opts.listen); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	slog.Info("shutdown complete")
	return nil
}

// loadedReporter tells which databases are open.
type loadedReporter interface {
	CityLoaded() bool
	ASNLoaded() bool
}

// unloaded returns the configured editions whose file did not open, because it
// is missing or broken.
func unloaded(db loadedReporter, databases map[string]string) []string {
	var editions []string
	if _, ok := databases[maxmind.EditionASN]; ok && !db.ASNLoaded() {
		editions = append(editions, maxmind.EditionASN)
	}
	if _, ok := databases[maxmind.EditionCity]; ok && !db.CityLoaded() {
		editions = append(editions, maxmind.EditionCity)
	}
	return editions
}

// downloader is the part of the updater that fetch needs.
type downloader interface {
	Invalidate(edition string)
	Update(ctx context.Context) (bool, error)
	RetryReload()
}

// fetch downloads before the server listens, so a fresh install comes up with
// data. A file that is there and does not open is fetched whatever its age,
// because its modification time may be all that survived a crash. A failure
// leaves the server with what it has, and Run counts it as the first failed
// check.
func fetch(ctx context.Context, updater downloader, editions []string, reload func() error) {
	for _, edition := range editions {
		updater.Invalidate(edition)
	}
	slog.Info("downloading GeoIP databases", "editions", strings.Join(editions, ", "))
	changed, err := updater.Update(ctx)
	// A signal during the download is a shutdown, not a failure.
	if err != nil && ctx.Err() == nil {
		slog.Error("GeoIP update failed", "error", err)
	}
	if changed {
		if err := reload(); err != nil {
			updater.RetryReload()
			slog.Warn("GeoIP lookups are limited", "error", err)
		}
	}
}

// reloader returns the callback that loads new databases. Reload replaces what
// it could open even when it reports an error for the rest, so the cache is
// cleared either way: its responses were built from the previous databases. The
// lock keeps the updater and SIGHUP from finishing in the wrong order.
func reloader(db interface{ Reload() error }, cache interface{ Clear() }) func() error {
	var mu sync.Mutex
	return func() error {
		mu.Lock()
		defer mu.Unlock()
		err := db.Reload()
		cache.Clear()
		return err
	}
}

// reloadOnSignal loads the database files again on every signal until ctx is
// done, for files that something other than the updater replaced.
func reloadOnSignal(ctx context.Context, signals <-chan os.Signal, reload func() error) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-signals:
		}
		if err := reload(); err != nil {
			slog.Error("reloading GeoIP databases failed", "error", err)
			continue
		}
		slog.Info("GeoIP databases reloaded")
	}
}

func prefixList(prefixes []netip.Prefix) string {
	parts := make([]string, len(prefixes))
	for i, p := range prefixes {
		parts[i] = p.String()
	}
	return strings.Join(parts, ", ")
}

// missingCredential names the environment variable the updater needs and does
// not have. An updater that never runs needs none, which leaves the database
// files to whatever put them there.
func missingCredential(u *maxmind.Updater) string {
	if !u.Scheduled() {
		return ""
	}
	if u.AccountID == "" {
		return accountIDEnv
	}
	if u.LicenseKey == "" {
		return licenseKeyEnv
	}
	return ""
}

// serverConfig turns the flags into the server configuration and reports what
// it enabled.
func serverConfig(opts *options, updater *maxmind.Updater) server.Config {
	cfg := server.Config{
		IPHeaders:      opts.headers,
		TrustedProxies: opts.trustedProxies,
		City:           opts.cityFile != "",
		ASN:            opts.asnFile != "",
	}

	if updater.Enabled() {
		cfg.NextCheck = updater.NextCheck
	}

	if opts.reverseLookup {
		slog.Info("reverse lookup enabled")
		cfg.LookupAddr = iputil.LookupAddr
	}

	if len(opts.trustedProxies) > 0 && len(opts.headers) == 0 {
		slog.Warn("-T has no effect without -H", "proxies", prefixList(opts.trustedProxies))
	}

	if len(opts.headers) > 0 {
		headers := strings.Join(opts.headers, ", ")
		if len(opts.trustedProxies) == 0 {
			slog.Warn("any caller can set the trusted headers, set -T to limit them to the proxy", "headers", headers)
		} else {
			slog.Info("trusting headers from proxies", "headers", headers, "proxies", prefixList(opts.trustedProxies))
		}
	}

	if opts.cacheSize > 0 {
		slog.Info("cache enabled", "capacity", opts.cacheSize)
	}

	return cfg
}
