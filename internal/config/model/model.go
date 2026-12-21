// Package model defines the typed, validated configuration the server runs on.
// The compiler builds it from the validated syntax tree: defaults are applied,
// inherited settings are merged, and patterns are compiled. A Config is
// treated as immutable once built.
package model

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"regexp"
	"strings"
	"time"
)

// Default values (docs: the "Default" field of each directive in the registry).
const (
	DefaultMaxConnections = 10000
	DefaultMaxRequestBody = 10 << 20
	DefaultMaxHeaderBytes = 64 << 10
	DefaultHeaderTimeout  = 15 * time.Second
	DefaultReadTimeout    = 60 * time.Second
	DefaultWriteTimeout   = 60 * time.Second
	DefaultIdleTimeout    = 120 * time.Second
	DefaultPHPTimeout     = 60 * time.Second
	DefaultPHPProcesses   = 4
	DefaultPHPMaxRequests = 500
	DefaultTLSMinVersion  = "1.2"
)

// Duration marshals to JSON as text such as "15s".
type Duration time.Duration

// MarshalJSON implements json.Marshaler.
func (d Duration) MarshalJSON() ([]byte, error) { return json.Marshal(time.Duration(d).String()) }

// Secret never prints its value: not with fmt, and not in JSON.
type Secret string

// String implements fmt.Stringer.
func (Secret) String() string { return "<redacted>" }

// GoString implements fmt.GoStringer.
func (Secret) GoString() string { return `"<redacted>"` }

// MarshalJSON implements json.Marshaler.
func (Secret) MarshalJSON() ([]byte, error) { return []byte(`"<redacted>"`), nil }

// Reveal returns the actual value. Use it only where the value is needed.
func (s Secret) Reveal() string { return string(s) }

// Config is the complete server configuration.
type Config struct {
	Version        int            `json:"config_version"`
	Runtime        Runtime        `json:"runtime"`
	Listeners      []Listener     `json:"listeners"`
	TrustedProxies []netip.Prefix `json:"trusted_proxies"`
	Limits         Limits         `json:"limits"`
	TLS            TLS            `json:"tls"`
	PHPBackends    []PHPBackend   `json:"php_backends"`
	Upstreams      []Upstream     `json:"upstreams,omitempty"`
	Caches         []CacheZone    `json:"caches,omitempty"`
	// DefaultSite answers requests whose host matches no site: "" or "none" nobody (the 404 page), "first" the first site, or a site's name.
	DefaultSite string `json:"default_site,omitempty"`
	// AuditLog is the security audit log file; "" for none.
	AuditLog string `json:"audit_log,omitempty"`
	// Compression is the server-wide default; a site starts from it. Nil: off.
	Compression *Compression `json:"compression,omitempty"`
	Sites       []Site       `json:"sites"`
	Control     Control      `json:"control"`
	Metrics     *Metrics     `json:"metrics,omitempty"`
	Admin       *Admin       `json:"admin,omitempty"`
}

// Admin configures the web admin listener (docs/architecture/admin.md).
type Admin struct {
	Address        string         `json:"address"`
	UsersFile      string         `json:"users_file"`
	SessionTTL     time.Duration  `json:"session_ttl"`
	Certificate    string         `json:"certificate,omitempty"`
	CertificateKey string         `json:"certificate_key,omitempty"`
	Domain         string         `json:"domain,omitempty"` // a public host name whose certificate LOTUS gets from the ACME authority
	Allow          []netip.Prefix `json:"allow,omitempty"`
	ClientAuth     string         `json:"client_auth,omitempty"` // "" or "required": clients must show a certificate of ClientCA
	ClientCA       []string       `json:"client_ca,omitempty"`
}

// Compression says which responses are compressed, and how.
type Compression struct {
	// Algorithms are the codings offered, in the server's order of preference
	// ("br", "zstd", "gzip").
	Algorithms []string `json:"algorithms"`
	// Types are the media types that are compressed ("text/*" or "text/html").
	Types []string `json:"types"`
	// MinSize is the smallest body that is compressed.
	MinSize int64 `json:"min_size"`
	// Level is "default", "fast" or "best".
	Level string `json:"level"`
	// Precompressed serves file.css.br, .zst and .gz next to file.css when the
	// client accepts that coding.
	Precompressed bool `json:"precompressed"`
}

// Compression defaults.
const DefaultCompressionMinSize = 1 << 10

// DefaultCompressionTypes are the media types worth compressing: text and the
// structured formats built on it. Images, video, audio and archives are
// compressed already.
var DefaultCompressionTypes = []string{
	"text/*",
	"application/json", "application/ld+json", "application/manifest+json", "application/geo+json",
	"application/javascript", "application/x-javascript", "application/xml", "application/xhtml+xml",
	"application/rss+xml", "application/atom+xml", "application/wasm",
	"image/svg+xml", "image/x-icon", "image/vnd.microsoft.icon",
	"font/ttf", "font/otf", "application/vnd.ms-fontobject",
}

// DefaultCompression returns the settings of a `compression` block that says nothing.
func DefaultCompression() Compression {
	return Compression{
		Algorithms: []string{"br", "zstd", "gzip"},
		Types:      append([]string(nil), DefaultCompressionTypes...),
		MinSize:    DefaultCompressionMinSize,
		Level:      "default",
	}
}

// Defaults of a cache zone.
const (
	DefaultCacheMaxSize      = 64 << 20
	DefaultCacheMaxEntrySize = 1 << 20
	DefaultCacheLockTimeout  = 5 * time.Second
)

// CacheZone is a response cache: a memory budget that routes share by naming it.
type CacheZone struct {
	Name         string `json:"name"`
	MaxSize      int64  `json:"max_size"`
	MaxEntrySize int64  `json:"max_entry_size"`
	Path         string `json:"path,omitempty"`          // the disk tier's folder; empty = memory only
	DiskMaxSize  int64  `json:"disk_max_size,omitempty"` // the most the files may use
	// DiskMaxEntry is the largest body kept on disk; above MaxEntrySize such a body lives on disk only (0: same as MaxEntrySize).
	DiskMaxEntry int64 `json:"disk_max_entry_size,omitempty"`
}

// Cookie modes of a route's cache.
const (
	CookiesBypassAny   = "any"   // a request with a cookie never uses the cache
	CookiesBypassNone  = "none"  // cookies are ignored
	CookiesBypassNamed = "named" // only the cookies in BypassCookies matter
)

// RouteCache turns the cache on for a route that proxies or runs PHP.
type RouteCache struct {
	Zone         string   `json:"zone"`
	TTL          Duration `json:"ttl"`
	NegativeTTL  Duration `json:"negative_ttl"`
	StaleIfError Duration `json:"stale_if_error"`
	// StaleWhileRevalidate and Revalidate: see cache.Options.
	StaleWhileRevalidate Duration `json:"stale_while_revalidate"`
	Revalidate           Duration `json:"revalidate"`
	ClientRefresh        Duration `json:"client_refresh"` // see cache.Options.ClientRefresh
	LockTimeout          Duration `json:"lock_timeout"`
	// Cookies is CookiesBypassAny (the default), CookiesBypassNone or
	// CookiesBypassNamed; with the last, BypassCookies lists the names (a
	// trailing * matches a prefix).
	Cookies       string   `json:"bypass_cookies"`
	BypassCookies []string `json:"bypass_cookie_names,omitempty"`
}

// Metrics configures the metrics listener.
type Metrics struct {
	Address     string         `json:"address"`
	Path        string         `json:"path"`
	BearerToken Secret         `json:"bearer_token,omitempty"`
	Allow       []netip.Prefix `json:"allow,omitempty"`
}

// Runtime holds Go runtime settings. Zero values mean "automatic" / "none".
type Runtime struct {
	MaxProcs    int   `json:"max_procs"` // 0 = auto
	MemoryLimit int64 `json:"memory_limit"`
}

// Listener is a network listener.
type Listener struct {
	Name    string `json:"name"`
	Address string `json:"address"`
	HTTPS   bool   `json:"https"`
	HTTP3   bool   `json:"http3"`
	// ProxyProtocol makes every connection start with a PROXY protocol header (version 1 or 2), accepted only from
	// the networks in ProxyFrom; the client address comes from the header.
	ProxyProtocol bool `json:"proxy_protocol,omitempty"`
	// ProxyFrom lists the load balancers allowed to connect, sorted and without duplicates.
	ProxyFrom []netip.Prefix `json:"proxy_protocol_from,omitempty"`
}

// Same reports whether two listeners are configured alike (a reload keeps the running one then).
func (l Listener) Same(o Listener) bool {
	if l.Name != o.Name || l.Address != o.Address || l.HTTPS != o.HTTPS || l.HTTP3 != o.HTTP3 ||
		l.ProxyProtocol != o.ProxyProtocol || len(l.ProxyFrom) != len(o.ProxyFrom) {
		return false
	}
	for i := range l.ProxyFrom {
		if l.ProxyFrom[i] != o.ProxyFrom[i] {
			return false
		}
	}
	return true
}

// Limits are connection, size and timeout limits.
type Limits struct {
	MaxConnections int `json:"max_connections"`
	// MaxConnectionsPerIP limits connections from one client address; 0 is unlimited.
	MaxConnectionsPerIP int      `json:"max_connections_per_ip,omitempty"`
	MaxRequestBody      int64    `json:"max_request_body"`
	MaxHeaderBytes      int64    `json:"max_header_bytes"`
	HeaderTimeout       Duration `json:"header_timeout"`
	ReadTimeout         Duration `json:"read_timeout"`
	WriteTimeout        Duration `json:"write_timeout"`
	IdleTimeout         Duration `json:"idle_timeout"`
}

// DefaultLimits returns the built-in limits.
func DefaultLimits() Limits {
	return Limits{
		MaxConnections: DefaultMaxConnections,
		MaxRequestBody: DefaultMaxRequestBody,
		MaxHeaderBytes: DefaultMaxHeaderBytes,
		HeaderTimeout:  Duration(DefaultHeaderTimeout),
		ReadTimeout:    Duration(DefaultReadTimeout),
		WriteTimeout:   Duration(DefaultWriteTimeout),
		IdleTimeout:    Duration(DefaultIdleTimeout),
	}
}

// TLS holds server-wide TLS settings.
type TLS struct {
	MinVersion string `json:"min_version"`
	ACME       *ACME  `json:"acme,omitempty"`
}

// ACME configures automatic certificates.
type ACME struct {
	Email      string `json:"email,omitempty"`
	CA         string `json:"ca,omitempty"` // empty = Let's Encrypt production
	EABKeyID   string `json:"eab_key_id,omitempty"`
	EABHMACKey Secret `json:"eab_hmac_key,omitempty"`
	// Storage holds account keys, certificates and private keys.
	Storage string `json:"storage"`
	// CARoot is a PEM file with the root of a private or test CA to trust.
	CARoot string `json:"ca_root,omitempty"`
	// HTTPPort and TLSALPNPort are where the CA reaches this server for the
	// challenges, when not 80 and 443.
	HTTPPort    int `json:"http_port,omitempty"`
	TLSALPNPort int `json:"tls_alpn_port,omitempty"`
	// Challenges limits which validations are used: "http-01", "tls-alpn-01".
	// Empty means both.
	Challenges []string `json:"challenges,omitempty"`
	// DNS is how DNS-01 challenges are answered (nil: dns-01 is off).
	DNS *DNSChallenge `json:"dns,omitempty"`
}

// DNSChallenge says how the DNS record of a dns-01 validation is published.
type DNSChallenge struct {
	Provider           string   `json:"provider"` // "cloudflare", "route53" or "exec"
	APIToken           Secret   `json:"api_token,omitempty"`
	Command            string   `json:"command,omitempty"`
	PropagationDelay   Duration `json:"propagation_delay,omitempty"`
	PropagationTimeout Duration `json:"propagation_timeout,omitempty"`
	// SkipPropagationCheck asks the CA without first looking for the record.
	SkipPropagationCheck bool     `json:"skip_propagation_check,omitempty"`
	Resolvers            []string `json:"resolvers,omitempty"`
}

// PHPBackend is a FastCGI backend: either an existing server at Address, or
// processes LOTUS starts itself from Command.
type PHPBackend struct {
	Name    string   `json:"name"`
	Network string   `json:"network,omitempty"` // "unix" or "tcp"
	Address string   `json:"address,omitempty"` // socket path or host:port
	Timeout Duration `json:"timeout"`

	// Set when LOTUS runs the processes (Command is not empty).
	Command     string `json:"command,omitempty"`
	Processes   int    `json:"processes,omitempty"`
	MaxRequests int    `json:"max_requests,omitempty"` // 0: never recycle
	PHPIni      string `json:"php_ini,omitempty"`
}

// Upstream is a group of reverse-proxy backends.
type Upstream struct {
	Name            string            `json:"name"`
	Backends        []UpstreamBackend `json:"backends"`
	Balance         string            `json:"balance"`
	ConnectTimeout  Duration          `json:"connect_timeout"`
	ResponseTimeout Duration          `json:"response_timeout"`
	IdleTimeout     Duration          `json:"idle_timeout"`
	Retries         int               `json:"retries"`
	MaxFails        int               `json:"max_fails"`
	FailTimeout     Duration          `json:"fail_timeout"`
	MaxConns        int               `json:"max_conns,omitempty"`
	Health          *HealthCheck      `json:"health_check,omitempty"`
	TLSVerify       bool              `json:"tls_verify"`
	TLSCA           string            `json:"tls_ca,omitempty"`
	TLSServerName   string            `json:"tls_server_name,omitempty"`
	TLSClientCert   string            `json:"tls_client_cert,omitempty"`
	TLSClientKey    string            `json:"tls_client_key,omitempty"`
}

// UpstreamBackend is one server of an upstream.
type UpstreamBackend struct {
	Address  string `json:"address"` // as written: http://host:port, https://host:port or unix:/path
	Weight   int    `json:"weight"`
	MaxConns int    `json:"max_conns,omitempty"`
}

// HealthCheck is the active health check of an upstream.
type HealthCheck struct {
	Path               string   `json:"path,omitempty"`
	Interval           Duration `json:"interval"`
	Timeout            Duration `json:"timeout"`
	HealthyThreshold   int      `json:"healthy_threshold"`
	UnhealthyThreshold int      `json:"unhealthy_threshold"`
}

// Defaults of an upstream.
const (
	DefaultUpstreamConnectTimeout  = 5 * time.Second
	DefaultUpstreamResponseTimeout = 60 * time.Second
	DefaultUpstreamIdleTimeout     = 90 * time.Second
	DefaultUpstreamRetries         = 1
	DefaultUpstreamMaxFails        = 3
	DefaultUpstreamFailTimeout     = 10 * time.Second
)

// Managed reports whether LOTUS starts the backend's processes.
func (b *PHPBackend) Managed() bool { return b.Command != "" }

// Control configures the local control channel. Empty values mean the
// platform default.
type Control struct {
	Socket      string `json:"socket,omitempty"`
	ViewerGroup string `json:"viewer_group,omitempty"`
}

// TLS modes of a site.
// Symlink and dotfile policies of a site.
const (
	SymlinksFollow     = "follow"
	SymlinksOwnerMatch = "owner_match"
	SymlinksDeny       = "deny"
	DotfilesDeny       = "deny"
	DotfilesAllow      = "allow"
)

const (
	TLSAutomatic = "automatic"
	TLSManual    = "manual"
	TLSOff       = "off"
)

// Site is a virtual host.
type Site struct {
	Name            string   `json:"name"`
	Aliases         []string `json:"aliases"`
	Listeners       []string `json:"listeners"`
	TLS             string   `json:"tls"`
	Certificate     string   `json:"certificate,omitempty"`     // PEM chain, for tls manual
	CertificateKey  string   `json:"certificate_key,omitempty"` // PEM key, for tls manual
	Symlinks        string   `json:"symlinks"`                  // follow, owner_match or deny
	Dotfiles        string   `json:"dotfiles"`                  // deny or allow
	Root            string   `json:"root,omitempty"`
	Index           []string `json:"index"`
	Limits          Limits   `json:"limits"`
	Logs            Logs     `json:"logs"`
	SecurityHeaders []Header `json:"security_headers"`
	Routes          []Route  `json:"routes"`
	Named           []Route  `json:"named_routes"`
	// ErrorPages maps a status to the page shown for it: "/path" or "@name".
	ErrorPages map[int]string `json:"error_pages,omitempty"`
	// HTAccess is set when the site reads .htaccess files.
	HTAccess *HTAccess `json:"htaccess,omitempty"`
	// BasicAuth asks for a user name and password (HTTP Basic) on the listed paths; nil when off.
	BasicAuth *BasicAuth `json:"basic_auth,omitempty"`

	// RateLimit limits the requests of every client of the site.
	RateLimit *RateLimit `json:"rate_limit,omitempty"`
	// Compression is the effective compression of the site; nil means off.
	Compression *Compression `json:"compression,omitempty"`
	// ClientAuth asks https clients for a certificate; nil means off.
	ClientAuth *ClientAuth `json:"client_auth,omitempty"`
}

// What a site does about client certificates.
const (
	ClientAuthOptional = "optional"
	ClientAuthRequired = "required"
)

// ClientAuth is a site's mutual TLS policy.
type ClientAuth struct {
	Mode         string   `json:"mode"`                   // ClientAuthOptional or ClientAuthRequired
	CAFiles      []string `json:"ca_files"`               // PEM files of the accepted authorities
	VerifyDepth  int      `json:"verify_depth"`           // intermediates allowed; -1 = no limit
	Fingerprints []string `json:"fingerprints,omitempty"` // allowed SHA-256 fingerprints of the leaf, lowercase hex
	CRLFiles     []string `json:"crl_files,omitempty"`    // certificate revocation lists (PEM or DER) of the authorities
	OCSP         string   `json:"ocsp,omitempty"`         // "", "soft" or "hard": ask the certificate's OCSP responder
	Subjects     []string `json:"subjects,omitempty"`     // allowed subject names of the leaf (RFC 2253 form)
	SANs         []string `json:"sans,omitempty"`         // allowed subject alternative names: dns:, email:, uri:, ip:
}

// BasicAuth is a site's password protection, set in the configuration (not in .htaccess files).
type BasicAuth struct {
	UsersFile string   `json:"users_file"`      // htpasswd file (bcrypt, apr1 or {SHA})
	Realm     string   `json:"realm"`           // shown by the browser's password dialog
	Paths     []string `json:"paths,omitempty"` // URL prefixes that need a password; none means the whole site
}

// RateLimit is a token-bucket limit on requests.
type RateLimit struct {
	Requests int      `json:"requests"`
	Per      Duration `json:"per"`
	Burst    int      `json:"burst"`
	Key      string   `json:"key"` // RateKeyIP or RateKeyGlobal
}

// What a rate limit counts separately.
const (
	RateKeyIP     = "ip"
	RateKeyGlobal = "global"
)

// What a site does with .htaccess directives it can't honour.
const (
	HTAccessError  = "error"  // answer 500 and log the directive
	HTAccessIgnore = "ignore" // skip it with a warning (never for access rules)
)

// DefaultHTAccessRecheck is how long a .htaccess file is remembered.
const DefaultHTAccessRecheck = 2 * time.Second

// Defaults of the Basic authentication lock-out.
const (
	DefaultHTAccessAuthFailures = 10
	DefaultHTAccessAuthLockout  = 5 * time.Minute
)

// HTAccess configures .htaccess support for a site.
type HTAccess struct {
	Allow         []string `json:"allow"`          // permitted directive categories
	OnUnsupported string   `json:"on_unsupported"` // HTAccessError or HTAccessIgnore
	Recheck       Duration `json:"recheck"`
	// AuthFailures wrong Basic attempts within AuthLockout lock a client address
	// out for AuthLockout; 0 turns the lock-out off.
	AuthFailures int      `json:"auth_failures"`
	AuthLockout  Duration `json:"auth_lockout"`
}

// Header is a response header added to every response.
type Header struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// LogTarget is where one log goes.
type LogTarget struct {
	Path string `json:"path,omitempty"` // empty with Off=false: default destination
	Off  bool   `json:"off,omitempty"`
}

// Logs are a site's log destinations.
type Logs struct {
	Access LogTarget `json:"access"`
	Error  LogTarget `json:"error"`
}

// RouteKind is how a route matches a path.
type RouteKind string

// Route kinds (docs/architecture/routing-precedence.md §2).
const (
	RoutePrefix      RouteKind = "prefix"
	RouteFinalPrefix RouteKind = "final_prefix"
	RouteExact       RouteKind = "exact"
	RouteRegex       RouteKind = "regex"
	RouteRegexFold   RouteKind = "regex_fold"
	RouteNamed       RouteKind = "named"
)

// Route handles requests whose path matches. Root, Index and MaxRequestBody
// are the effective values after inheritance from the site and parent routes.
type Route struct {
	Kind           RouteKind      `json:"kind"`
	Path           string         `json:"path"` // path, pattern, or @name
	Regexp         *regexp.Regexp `json:"-"`
	Root           string         `json:"root,omitempty"`
	Index          []string       `json:"index"`
	MaxRequestBody int64          `json:"max_request_body"`
	Actions        Actions        `json:"actions"`
	Rewrites       []Rewrite      `json:"rewrites,omitempty"`
	// ErrorPages are the effective error pages: the site's and enclosing
	// routes', replaced one by one by this route's own.
	ErrorPages map[int]string `json:"error_pages,omitempty"`
	Matches    []Match        `json:"matches,omitempty"`
	Children   []Route        `json:"children,omitempty"`
	// RateLimit is this route's own limit; the site's applies as well.
	RateLimit *RateLimit `json:"rate_limit,omitempty"`
	// Cache keeps the responses of this route's proxy or PHP.
	Cache *RouteCache `json:"cache,omitempty"`
}

// LiteralBrace is written before a '{' in a request-time template (try_files
// candidates, return targets) that must not start a placeholder: one written
// as \{ or coming from env() or file(). The router removes the marker.
const LiteralBrace = "\x00"

// Rewrite flags.
const (
	RewriteLast      = "last"      // route again with the new URI
	RewriteRedirect  = "redirect"  // answer 302
	RewritePermanent = "permanent" // answer 301
)

// Rewrite replaces the request when its path matches Pattern. Target is a
// request-time template; {re.N} are the pattern's capture groups.
type Rewrite struct {
	Pattern string         `json:"pattern"`
	Regexp  *regexp.Regexp `json:"-"`
	Target  string         `json:"target"`
	Flag    string         `json:"flag"`
}

// Actions say what to do with a request. A nil/zero field means "not set".
type Actions struct {
	TryFiles []string `json:"try_files,omitempty"`
	PHP      string   `json:"php,omitempty"` // name of a PHP backend
	PHPDeny  bool     `json:"php_deny,omitempty"`
	Proxy    string   `json:"proxy,omitempty"` // name of an upstream
	// ProxyHeaders are set on proxied requests (an empty value removes the
	// header); ProxyHostUpstream sends the backend's own Host instead of the client's.
	ProxyHeaders      []Header `json:"proxy_headers,omitempty"`
	ProxyHostUpstream bool     `json:"proxy_host_upstream,omitempty"`
	Return            *Return  `json:"return,omitempty"`
}

// Return is an immediate response.
type Return struct {
	Status int    `json:"status"`
	Target string `json:"target,omitempty"`
}

// Match applies extra actions when all conditions hold.
type Match struct {
	Methods  []string      `json:"methods,omitempty"`
	ClientIP *ClientIPCond `json:"client_ip,omitempty"`
	Headers  []Pattern     `json:"headers,omitempty"`
	Query    []Pattern     `json:"query,omitempty"`
	Cookies  []Pattern     `json:"cookies,omitempty"`
	Scheme   string        `json:"scheme,omitempty"`
	Hosts    []string      `json:"hosts,omitempty"`
	Actions  Actions       `json:"actions"`
}

// ClientIPCond tests the resolved client IP against networks.
type ClientIPCond struct {
	Not      bool           `json:"not,omitempty"` // true: client is in none of Networks
	Networks []netip.Prefix `json:"networks"`
}

// Pattern tests a header, query parameter or cookie.
type Pattern struct {
	Name   string         `json:"name"`
	Op     string         `json:"op"` // = ~ ~* !~ !~*
	Value  string         `json:"value"`
	Regexp *regexp.Regexp `json:"-"`
}

// UsesPHP reports whether any route of the site, or match block in one, runs PHP.
func (s *Site) UsesPHP() bool { return routesUsePHP(s.Routes) || routesUsePHP(s.Named) }

func routesUsePHP(routes []Route) bool {
	for i := range routes {
		r := &routes[i]
		if r.Actions.PHP != "" || routesUsePHP(r.Children) {
			return true
		}
		for _, m := range r.Matches {
			if m.Actions.PHP != "" {
				return true
			}
		}
	}
	return false
}

// ParseClientSAN splits a client_allow_sans entry ("dns:*.a.example", "email:x@y", "uri:https://z/w",
// "ip:192.0.2.1") into its kind and a normalised value: dns and email lowercased, ip in canonical form.
func ParseClientSAN(entry string) (kind, value string, err error) {
	kind, value, ok := strings.Cut(entry, ":")
	if !ok || value == "" {
		return "", "", fmt.Errorf("%q: write kind:value, with kind dns, email, uri or ip", entry)
	}
	switch kind {
	case "dns":
		value = strings.ToLower(strings.TrimSuffix(value, "."))
		if strings.Contains(value, "*") && (!strings.HasPrefix(value, "*.") || strings.Contains(value[2:], "*") || !strings.Contains(value[2:], ".")) {
			return "", "", fmt.Errorf("%q: a wildcard is only a whole first label, with at least two labels after it (*.example.com)", entry)
		}
	case "email":
		if !strings.Contains(value, "@") {
			return "", "", fmt.Errorf("%q: an e-mail address needs an @", entry)
		}
		value = strings.ToLower(value)
	case "uri":
		if !strings.Contains(value, ":") {
			return "", "", fmt.Errorf("%q: a URI needs a scheme (https://...)", entry)
		}
	case "ip":
		a, perr := netip.ParseAddr(value)
		if perr != nil {
			return "", "", fmt.Errorf("%q: not an IP address", entry)
		}
		value = a.Unmap().String()
	default:
		return "", "", fmt.Errorf("%q: the kind must be dns, email, uri or ip", entry)
	}
	return kind, value, nil
}
