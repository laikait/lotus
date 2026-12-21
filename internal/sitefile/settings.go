package sitefile

import (
	"errors"
	"fmt"
	"net/netip"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/laikait/lotus/internal/config"
	"github.com/laikait/lotus/internal/config/ast"
	"github.com/laikait/lotus/internal/config/loader"
	"github.com/laikait/lotus/internal/config/model"
)

// Server settings: what used to be written by hand in main.conf. They are kept in the managed server file as the
// groups below, each written once (a directive such as limits or tls can exist only once in the whole configuration),
// and each changed on the Settings page. A group that a configuration file already writes is shown but not changed here.

// The groups of settings. The names are the ones of the API (/v1/settings/{group}).
const (
	GroupDefaultSite = "default_site"
	GroupLimits      = "limits"
	GroupRuntime     = "runtime"
	GroupProxies     = "proxies"
	GroupTLS         = "tls"
	GroupCompression = "compression"
	GroupAdmin       = "admin"
	GroupMetrics     = "metrics"
)

// SettingGroups lists the groups in the order the page shows them.
var SettingGroups = []string{GroupDefaultSite, GroupLimits, GroupRuntime, GroupProxies, GroupTLS, GroupCompression, GroupAdmin, GroupMetrics}

// RestartGroups are the groups whose change a running server can't apply: they take effect when the service restarts.
// The runtime settings are not here: a reload applies them (GOMAXPROCS and the memory limit), and so it does the
// trusted proxies and the compression.
var RestartGroups = map[string]bool{GroupLimits: true, GroupTLS: true, GroupAdmin: true, GroupMetrics: true}

// LimitsSpec is the server-wide limits block. A zero or empty field is left out of the file: the default applies.
type LimitsSpec struct {
	MaxConnections      int    `json:"max_connections,omitempty"`
	MaxConnectionsPerIP int    `json:"max_connections_per_ip,omitempty"`
	MaxRequestBody      string `json:"max_request_body,omitempty"` // a size, such as 10mib
	MaxHeaderBytes      string `json:"max_header_bytes,omitempty"` // a size, such as 64kib
	HeaderTimeout       string `json:"header_timeout,omitempty"`   // a duration, such as 15s
	ReadTimeout         string `json:"read_timeout,omitempty"`
	WriteTimeout        string `json:"write_timeout,omitempty"`
	IdleTimeout         string `json:"idle_timeout,omitempty"`
}

// RuntimeSpec is the Go runtime block.
type RuntimeSpec struct {
	MaxProcs    int    `json:"max_procs,omitempty"`    // 0: auto
	MemoryLimit string `json:"memory_limit,omitempty"` // a size; empty: none
}

// CompressionSpec is the server-wide compression block. Its presence turns compression on.
type CompressionSpec struct {
	Algorithms    []string `json:"algorithms,omitempty"` // br, zstd, gzip, most preferred first
	Types         []string `json:"types,omitempty"`      // text/*, application/json, ...
	MinSize       string   `json:"min_size,omitempty"`
	Level         string   `json:"level,omitempty"` // default, fast or best
	Precompressed bool     `json:"precompressed,omitempty"`
}

// AdminSpec is the admin block: the web admin itself.
type AdminSpec struct {
	Address        string   `json:"address"`
	SessionTTL     string   `json:"session_ttl,omitempty"`
	Allow          []string `json:"allow,omitempty"`
	Certificate    string   `json:"certificate,omitempty"`
	CertificateKey string   `json:"certificate_key,omitempty"`
	Domain         string   `json:"domain,omitempty"` // a public host name: LOTUS gets its certificate from the ACME authority
}

// MetricsSpec is the metrics block: the Prometheus endpoint.
type MetricsSpec struct {
	Address     string   `json:"address"`
	Path        string   `json:"path,omitempty"`
	BearerToken string   `json:"bearer_token,omitempty"`
	Allow       []string `json:"allow,omitempty"`
}

// SettingsSpec holds the groups. A nil group (or an empty list) is not written by the managed file.
type SettingsSpec struct {
	DefaultSite    string           `json:"default_site,omitempty"` // "none" or "" (the 404 page), "first", or the name of a site
	Limits         *LimitsSpec      `json:"limits,omitempty"`
	Runtime        *RuntimeSpec     `json:"runtime,omitempty"`
	TrustedProxies []string         `json:"trusted_proxies,omitempty"`
	TLSMinVersion  string           `json:"tls_min_version,omitempty"` // 1.2 or 1.3
	Compression    *CompressionSpec `json:"compression,omitempty"`
	Admin          *AdminSpec       `json:"admin,omitempty"`
	Metrics        *MetricsSpec     `json:"metrics,omitempty"`
}

// IsEmpty reports whether no group is set.
func (s SettingsSpec) IsEmpty() bool {
	return s.DefaultSite == "" && s.Limits == nil && s.Runtime == nil && len(s.TrustedProxies) == 0 && s.TLSMinVersion == "" &&
		s.Compression == nil && s.Admin == nil && s.Metrics == nil
}

// Has reports whether the managed file writes the group.
func (s SettingsSpec) Has(group string) bool {
	switch group {
	case GroupDefaultSite:
		return s.DefaultSite != ""
	case GroupLimits:
		return s.Limits != nil
	case GroupRuntime:
		return s.Runtime != nil
	case GroupProxies:
		return len(s.TrustedProxies) > 0
	case GroupTLS:
		return s.TLSMinVersion != ""
	case GroupCompression:
		return s.Compression != nil
	case GroupAdmin:
		return s.Admin != nil
	case GroupMetrics:
		return s.Metrics != nil
	}
	return false
}

// Without removes a group: its settings go back to the defaults.
func (s SettingsSpec) Without(group string) SettingsSpec {
	switch group {
	case GroupDefaultSite:
		s.DefaultSite = ""
	case GroupLimits:
		s.Limits = nil
	case GroupRuntime:
		s.Runtime = nil
	case GroupProxies:
		s.TrustedProxies = nil
	case GroupTLS:
		s.TLSMinVersion = ""
	case GroupCompression:
		s.Compression = nil
	case GroupAdmin:
		s.Admin = nil
	case GroupMetrics:
		s.Metrics = nil
	}
	return s
}

// WithoutSetting removes a group of settings from the server spec.
func (sp ServerSpec) WithoutSetting(group string) ServerSpec {
	sp.SettingsSpec = sp.SettingsSpec.Without(group)
	return sp
}

// ---- normalizing and checking ----

var (
	durationRe = regexp.MustCompile(`^([0-9]{1,6})(ms|s|m|h|d)$`)
	sizeRe     = regexp.MustCompile(`^([0-9]{1,12})(b|kb|mb|gb|kib|mib|gib)$`)
	mediaRe    = regexp.MustCompile(`^[a-z0-9][a-z0-9!#$&^_.+-]{0,60}/(\*|[a-z0-9][a-z0-9!#$&^_.+-]{0,60})$`)
	tokenRe    = regexp.MustCompile(`^[A-Za-z0-9._~+/=-]{8,200}$`)
	urlPathRe  = regexp.MustCompile(`^/[A-Za-z0-9._~/-]{0,100}$`)
)

var durationUnits = map[string]time.Duration{"ms": time.Millisecond, "s": time.Second, "m": time.Minute, "h": time.Hour, "d": 24 * time.Hour}

var sizeUnits = map[string]int64{"b": 1, "kb": 1e3, "mb": 1e6, "gb": 1e9, "kib": 1 << 10, "mib": 1 << 20, "gib": 1 << 30}

func parseDuration(s string) (time.Duration, bool) {
	m := durationRe.FindStringSubmatch(s)
	if m == nil {
		return 0, false
	}
	n, _ := strconv.ParseInt(m[1], 10, 64)
	return time.Duration(n) * durationUnits[m[2]], true
}

func parseSize(s string) (int64, bool) {
	m := sizeRe.FindStringSubmatch(s)
	if m == nil {
		return 0, false
	}
	n, _ := strconv.ParseInt(m[1], 10, 64)
	return n * sizeUnits[m[2]], true
}

// FormatDuration writes a duration the way the configuration language does (15s, 2m, 8h), for the Settings page.
func FormatDuration(d time.Duration) string {
	switch {
	case d <= 0:
		return ""
	case d%(24*time.Hour) == 0:
		return strconv.FormatInt(int64(d/(24*time.Hour)), 10) + "d"
	case d%time.Hour == 0:
		return strconv.FormatInt(int64(d/time.Hour), 10) + "h"
	case d%time.Minute == 0:
		return strconv.FormatInt(int64(d/time.Minute), 10) + "m"
	case d%time.Second == 0:
		return strconv.FormatInt(int64(d/time.Second), 10) + "s"
	}
	return strconv.FormatInt(d.Milliseconds(), 10) + "ms"
}

// FormatSize writes a size the way the configuration language does (64kib, 10mib).
func FormatSize(n int64) string {
	switch {
	case n <= 0:
		return ""
	case n%(1<<30) == 0:
		return strconv.FormatInt(n>>30, 10) + "gib"
	case n%(1<<20) == 0:
		return strconv.FormatInt(n>>20, 10) + "mib"
	case n%(1<<10) == 0:
		return strconv.FormatInt(n>>10, 10) + "kib"
	}
	return strconv.FormatInt(n, 10) + "b"
}

func trimAll(in []string) []string {
	var out []string
	for _, s := range in {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// normalizeNetworks makes each entry a prefix (a bare address becomes /32 or /128), in the form netip prints.
func normalizeNetworks(in []string) []string {
	var out []string
	for _, s := range trimAll(in) {
		if p, err := netip.ParsePrefix(s); err == nil {
			out = append(out, p.String())
		} else if a, err := netip.ParseAddr(s); err == nil {
			out = append(out, netip.PrefixFrom(a, a.BitLen()).String())
		} else {
			out = append(out, s) // validation reports it
		}
	}
	return out
}

// normalizeServerSettings trims the text, lowercases the units, and drops a group that says nothing (so that the file has
// no empty block).
func normalizeServerSettings(s SettingsSpec) SettingsSpec {
	low := func(v string) string { return strings.ToLower(strings.TrimSpace(v)) }
	if l := s.Limits; l != nil {
		c := *l
		c.MaxRequestBody, c.MaxHeaderBytes = low(c.MaxRequestBody), low(c.MaxHeaderBytes)
		c.HeaderTimeout, c.ReadTimeout, c.WriteTimeout, c.IdleTimeout = low(c.HeaderTimeout), low(c.ReadTimeout), low(c.WriteTimeout), low(c.IdleTimeout)
		if c == (LimitsSpec{}) {
			s.Limits = nil
		} else {
			s.Limits = &c
		}
	}
	if r := s.Runtime; r != nil {
		c := *r
		c.MemoryLimit = low(c.MemoryLimit)
		if c == (RuntimeSpec{}) {
			s.Runtime = nil
		} else {
			s.Runtime = &c
		}
	}
	s.DefaultSite = strings.ToLower(strings.TrimSpace(s.DefaultSite))
	s.TrustedProxies = normalizeNetworks(s.TrustedProxies)
	s.TLSMinVersion = strings.TrimSpace(s.TLSMinVersion)
	if c := s.Compression; c != nil {
		n := *c
		for i := range n.Algorithms {
			n.Algorithms[i] = low(n.Algorithms[i])
		}
		n.Algorithms = trimAll(n.Algorithms)
		types := make([]string, 0, len(n.Types))
		for _, t := range n.Types {
			types = append(types, low(t))
		}
		n.Types = trimAll(types)
		n.MinSize, n.Level = low(n.MinSize), low(n.Level)
		s.Compression = &n
	}
	if a := s.Admin; a != nil {
		n := *a
		n.Address, n.SessionTTL = strings.TrimSpace(n.Address), low(n.SessionTTL)
		n.Allow = normalizeNetworks(n.Allow)
		n.Certificate = strings.ReplaceAll(strings.TrimSpace(n.Certificate), `\`, "/")
		n.CertificateKey = strings.ReplaceAll(strings.TrimSpace(n.CertificateKey), `\`, "/")
		n.Domain = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(n.Domain), "."))
		s.Admin = &n
	}
	if m := s.Metrics; m != nil {
		n := *m
		n.Address, n.Path, n.BearerToken = strings.TrimSpace(n.Address), strings.TrimSpace(n.Path), strings.TrimSpace(n.BearerToken)
		n.Allow = normalizeNetworks(n.Allow)
		s.Metrics = &n
	}
	return s
}

func checkNetworks(what string, in []string, max int) error {
	if len(in) > max {
		return fmt.Errorf("%s: at most %d networks", what, max)
	}
	seen := map[string]bool{}
	for _, n := range in {
		if _, err := netip.ParsePrefix(n); err != nil {
			return fmt.Errorf("%s: %q is not a network such as 10.0.0.0/8 or 192.168.1.5 (an address alone is allowed)", what, n)
		}
		if seen[n] {
			return fmt.Errorf("%s: %s is listed twice", what, n)
		}
		seen[n] = true
	}
	return nil
}

func checkDuration(what, v string, min, max time.Duration) error {
	if v == "" {
		return nil
	}
	d, ok := parseDuration(v)
	if !ok {
		return fmt.Errorf("%s: %q is not a time such as 15s, 2m or 8h", what, v)
	}
	if d < min || d > max {
		return fmt.Errorf("%s: %s must be between %s and %s", what, v, FormatDuration(min), FormatDuration(max))
	}
	return nil
}

func checkSize(what, v string, min, max int64) error {
	if v == "" {
		return nil
	}
	n, ok := parseSize(v)
	if !ok {
		return fmt.Errorf("%s: %q is not a size such as 64kib, 10mib or 2gib", what, v)
	}
	if n < min || n > max {
		return fmt.Errorf("%s: %s must be between %s and %s", what, v, FormatSize(min), FormatSize(max))
	}
	return nil
}

func checkCount(what string, n, max int) error {
	if n < 0 || n > max {
		return fmt.Errorf("%s must be 1 to %d (leave it empty for the default)", what, max)
	}
	return nil
}

// checkFile is checkPath for a file that is not a web directory: absolute, without characters that end up
// quoted wrong in the file.
func checkFile(what, p string) error {
	if err := checkPath(p); err != nil {
		return fmt.Errorf("%s %q must be a full path such as C:/lotus/admin.pem or /etc/lotus/admin.pem, without quotes, backslashes, $ or braces", what, p)
	}
	return nil
}

// validateServerSettings checks a normalized SettingsSpec. The values end up in a file, so each has a strict pattern; what
// only the whole configuration can judge (a non-loopback admin without a certificate) is left to its check.
func validateServerSettings(s SettingsSpec) error {
	if l := s.Limits; l != nil {
		if err := checkCount("max connections", l.MaxConnections, 1_000_000); err != nil {
			return err
		}
		if err := checkCount("max connections per address", l.MaxConnectionsPerIP, 100_000); err != nil {
			return err
		}
		for _, c := range []struct {
			what, v string
			min     int64
			max     int64
		}{
			{"max request body", l.MaxRequestBody, 1, 16 << 30},
			{"max header size", l.MaxHeaderBytes, 1 << 10, 1 << 20},
		} {
			if err := checkSize(c.what, c.v, c.min, c.max); err != nil {
				return err
			}
		}
		for _, c := range []struct{ what, v string }{
			{"header timeout", l.HeaderTimeout}, {"read timeout", l.ReadTimeout}, {"write timeout", l.WriteTimeout}, {"idle timeout", l.IdleTimeout},
		} {
			if err := checkDuration(c.what, c.v, time.Second, 24*time.Hour); err != nil {
				return err
			}
		}
	}
	if r := s.Runtime; r != nil {
		if err := checkCount("max CPUs", r.MaxProcs, 1024); err != nil {
			return err
		}
		if err := checkSize("memory limit", r.MemoryLimit, 16<<20, 1<<40); err != nil {
			return err
		}
	}
	if d := s.DefaultSite; d != "" && d != "none" && d != "first" && (len(d) > 253 || !nameRe.MatchString(d)) {
		return fmt.Errorf("default site %q: use the name of a site, or none", d)
	}
	if err := checkNetworks("trusted proxies", s.TrustedProxies, 100); err != nil {
		return err
	}
	if s.TLSMinVersion != "" && s.TLSMinVersion != "1.2" && s.TLSMinVersion != "1.3" {
		return errors.New(`the lowest TLS version must be 1.2 or 1.3`)
	}
	if c := s.Compression; c != nil {
		seen := map[string]bool{}
		for _, a := range c.Algorithms {
			if a != "br" && a != "zstd" && a != "gzip" {
				return fmt.Errorf("compression: %q is not br, zstd or gzip", a)
			}
			if seen[a] {
				return fmt.Errorf("compression: %s is listed twice", a)
			}
			seen[a] = true
		}
		if len(c.Types) > 50 {
			return errors.New("compression: at most 50 media types")
		}
		for _, t := range c.Types {
			if !mediaRe.MatchString(t) {
				return fmt.Errorf("compression: %q is not a media type such as text/* or application/json", t)
			}
		}
		if err := checkSize("compression minimum size", c.MinSize, 0, 1<<30); err != nil {
			return err
		}
		if c.Level != "" && c.Level != "default" && c.Level != "fast" && c.Level != "best" {
			return errors.New("compression: the level must be default, fast or best")
		}
	}
	if a := s.Admin; a != nil {
		if err := checkAddress(a.Address); err != nil {
			return fmt.Errorf("admin: %w", err)
		}
		if err := checkDuration("admin session length", a.SessionTTL, time.Minute, 30*24*time.Hour); err != nil {
			return err
		}
		if err := checkNetworks("admin allowed networks", a.Allow, 50); err != nil {
			return err
		}
		if (a.Certificate == "") != (a.CertificateKey == "") {
			return errors.New("admin: the certificate and its key go together: set both, or neither")
		}
		if a.Domain != "" {
			if a.Certificate == "" {
				return errors.New("admin: a domain needs the certificate and key files too (they are shown for visits by IP address, and until the automatic certificate is ready)")
			}
			if !publicHostRe.MatchString(a.Domain) || len(a.Domain) > 253 {
				return fmt.Errorf("admin: %q is not a host name a public certificate can be issued for (use a name such as panel.example.com: no IP address, wildcard or port)", a.Domain)
			}
		}
		for _, f := range []struct{ what, p string }{{"admin certificate", a.Certificate}, {"admin certificate key", a.CertificateKey}} {
			if f.p != "" {
				if err := checkFile(f.what, f.p); err != nil {
					return err
				}
			}
		}
	}
	if m := s.Metrics; m != nil {
		if err := checkAddress(m.Address); err != nil {
			return fmt.Errorf("metrics: %w", err)
		}
		if m.Path != "" && !urlPathRe.MatchString(m.Path) {
			return fmt.Errorf("metrics: the path %q must start with / and use letters, digits and . _ ~ - /", m.Path)
		}
		if m.BearerToken != "" && !tokenRe.MatchString(m.BearerToken) {
			return errors.New("metrics: the token must be 8 to 200 characters: letters, digits and . _ ~ + / = -")
		}
		if err := checkNetworks("metrics allowed networks", m.Allow, 50); err != nil {
			return err
		}
	}
	return nil
}

// ---- rendering ----

func quoteNetworks(in []string) string { return "[ " + strings.Join(quoteEach(in), ", ") + " ]" }

func quoteEach(in []string) []string {
	out := make([]string, len(in))
	for i, s := range in {
		out[i] = strconv.Quote(s)
	}
	return out
}

// renderSettings writes the groups except tls, which RenderServer writes together with the HTTPS wizard's acme block.
func renderSettings(b *strings.Builder, s SettingsSpec) {
	if r := s.Runtime; r != nil {
		b.WriteString("\nruntime {\n")
		if r.MaxProcs > 0 {
			fmt.Fprintf(b, "    max_procs %d\n", r.MaxProcs)
		}
		if r.MemoryLimit != "" {
			fmt.Fprintf(b, "    memory_limit %s\n", r.MemoryLimit)
		}
		b.WriteString("}\n")
	}
	if l := s.Limits; l != nil {
		b.WriteString("\nlimits {\n")
		if l.MaxConnections > 0 {
			fmt.Fprintf(b, "    max_connections %d\n", l.MaxConnections)
		}
		if l.MaxConnectionsPerIP > 0 {
			fmt.Fprintf(b, "    max_connections_per_ip %d\n", l.MaxConnectionsPerIP)
		}
		for _, f := range []struct{ name, v string }{
			{"max_request_body", l.MaxRequestBody}, {"max_header_bytes", l.MaxHeaderBytes},
			{"header_timeout", l.HeaderTimeout}, {"read_timeout", l.ReadTimeout}, {"write_timeout", l.WriteTimeout}, {"idle_timeout", l.IdleTimeout},
		} {
			if f.v != "" {
				fmt.Fprintf(b, "    %s %s\n", f.name, f.v)
			}
		}
		b.WriteString("}\n")
	}
	if s.DefaultSite == "none" || s.DefaultSite == "first" {
		fmt.Fprintf(b, "\ndefault_site %s\n", s.DefaultSite)
	} else if s.DefaultSite != "" {
		fmt.Fprintf(b, "\ndefault_site %q\n", s.DefaultSite)
	}
	if len(s.TrustedProxies) > 0 {
		fmt.Fprintf(b, "\ntrusted_proxies %s\n", quoteNetworks(s.TrustedProxies))
	}
	if c := s.Compression; c != nil {
		b.WriteString("\ncompression {\n")
		if len(c.Algorithms) > 0 {
			fmt.Fprintf(b, "    algorithms %s\n", quoteNetworks(c.Algorithms))
		}
		if len(c.Types) > 0 {
			fmt.Fprintf(b, "    types %s\n", quoteNetworks(c.Types))
		}
		if c.MinSize != "" {
			fmt.Fprintf(b, "    min_size %s\n", c.MinSize)
		}
		if c.Level != "" {
			fmt.Fprintf(b, "    level %q\n", c.Level)
		}
		if c.Precompressed {
			b.WriteString("    precompressed true\n")
		}
		b.WriteString("}\n")
	}
	if a := s.Admin; a != nil {
		fmt.Fprintf(b, "\nadmin {\n    address %q\n", a.Address)
		if a.SessionTTL != "" {
			fmt.Fprintf(b, "    session_ttl %s\n", a.SessionTTL)
		}
		if a.Certificate != "" {
			fmt.Fprintf(b, "    certificate %q\n    certificate_key %q\n", a.Certificate, a.CertificateKey)
		}
		if a.Domain != "" {
			fmt.Fprintf(b, "    domain %q\n", a.Domain)
		}
		if len(a.Allow) > 0 {
			fmt.Fprintf(b, "    allow %s\n", quoteNetworks(a.Allow))
		}
		b.WriteString("}\n")
	}
	if m := s.Metrics; m != nil {
		fmt.Fprintf(b, "\nmetrics {\n    address %q\n", m.Address)
		if m.Path != "" {
			fmt.Fprintf(b, "    path %q\n", m.Path)
		}
		if m.BearerToken != "" {
			fmt.Fprintf(b, "    bearer_token %q\n", m.BearerToken)
		}
		if len(m.Allow) > 0 {
			fmt.Fprintf(b, "    allow %s\n", quoteNetworks(m.Allow))
		}
		b.WriteString("}\n")
	}
}

// ---- where each group is written, and what the server runs with ----

// SettingsView is what the Settings page needs: for each group, where it is written, and the values that are in
// effect now (from the configuration files, as the server would load them).
type SettingsView struct {
	// Source of each group: "managed" (the managed server file writes it: changed here), "config" (another
	// configuration file writes it: shown, changed there) or "default" (nobody writes it: the defaults apply).
	Source    map[string]string
	Effective SettingsSpec
	// Sites are the names of the sites of the configuration files, for the choice of the default site.
	Sites []string
	// Valid is false when the configuration files do not load, so nothing else here is known.
	Valid bool
}

// settingDirectives maps a server-level directive to its group.
var settingDirectives = map[string]string{
	"default_site": GroupDefaultSite, "limits": GroupLimits, "runtime": GroupRuntime, "trusted_proxies": GroupProxies, "tls": GroupTLS,
	"compression": GroupCompression, "admin": GroupAdmin, "metrics": GroupMetrics,
}

// SettingsView reads the configuration files.
func (s *Store) SettingsView() SettingsView {
	v := SettingsView{Source: map[string]string{}}
	for _, g := range SettingGroups {
		v.Source[g] = "default"
	}
	res, _ := config.Check(s.Config, loader.Options{})
	if res == nil || res.Config == nil || res.Result == nil || res.File == nil {
		return v
	}
	v.Valid = true
	managed := filepath.Clean(s.File(ServerFile))
	for _, st := range res.File.Statements {
		srv, ok := st.(*ast.Directive)
		if !ok || srv.Name != "server" || srv.Block == nil {
			continue
		}
		for _, in := range srv.Block.Statements {
			d, ok := in.(*ast.Directive)
			if !ok {
				continue
			}
			g, ok := settingDirectives[d.Name]
			if !ok {
				continue
			}
			if strings.EqualFold(filepath.Clean(d.Pos.File), managed) {
				v.Source[g] = "managed"
			} else {
				v.Source[g] = "config"
			}
		}
	}
	v.Effective = effectiveSettings(res.Config)
	for _, st := range res.Config.Sites {
		v.Sites = append(v.Sites, st.Name)
	}
	return v
}

func prefixStrings(in []netip.Prefix) []string {
	out := make([]string, 0, len(in))
	for _, p := range in {
		out = append(out, p.String())
	}
	return out
}

// effectiveSettings writes the values the server runs with in the form of a spec. The bearer token is never copied.
func effectiveSettings(c *model.Config) SettingsSpec {
	var s SettingsSpec
	s.Limits = &LimitsSpec{
		MaxConnections: c.Limits.MaxConnections, MaxConnectionsPerIP: c.Limits.MaxConnectionsPerIP,
		MaxRequestBody: FormatSize(c.Limits.MaxRequestBody), MaxHeaderBytes: FormatSize(c.Limits.MaxHeaderBytes),
		HeaderTimeout: FormatDuration(time.Duration(c.Limits.HeaderTimeout)), ReadTimeout: FormatDuration(time.Duration(c.Limits.ReadTimeout)),
		WriteTimeout: FormatDuration(time.Duration(c.Limits.WriteTimeout)), IdleTimeout: FormatDuration(time.Duration(c.Limits.IdleTimeout)),
	}
	s.Runtime = &RuntimeSpec{MaxProcs: c.Runtime.MaxProcs, MemoryLimit: FormatSize(c.Runtime.MemoryLimit)}
	s.DefaultSite = c.DefaultSite
	s.TrustedProxies = prefixStrings(c.TrustedProxies)
	s.TLSMinVersion = c.TLS.MinVersion
	if c.Compression != nil {
		s.Compression = &CompressionSpec{
			Algorithms: append([]string(nil), c.Compression.Algorithms...), Types: append([]string(nil), c.Compression.Types...),
			MinSize: FormatSize(c.Compression.MinSize), Level: c.Compression.Level, Precompressed: c.Compression.Precompressed,
		}
	}
	if a := c.Admin; a != nil {
		s.Admin = &AdminSpec{Address: a.Address, SessionTTL: FormatDuration(a.SessionTTL), Allow: prefixStrings(a.Allow), Certificate: a.Certificate, CertificateKey: a.CertificateKey, Domain: a.Domain}
	}
	if m := c.Metrics; m != nil {
		s.Metrics = &MetricsSpec{Address: m.Address, Path: m.Path, Allow: prefixStrings(m.Allow)} // no token: see TokenSet
	}
	return s
}

// DefaultSettings are the values that apply when a group is not written anywhere, as the Settings page shows them in
// the empty fields.
func DefaultSettings() SettingsSpec {
	d := model.DefaultLimits()
	comp := model.DefaultCompression()
	return SettingsSpec{
		Limits: &LimitsSpec{
			MaxConnections: model.DefaultMaxConnections, MaxRequestBody: FormatSize(d.MaxRequestBody), MaxHeaderBytes: FormatSize(d.MaxHeaderBytes),
			HeaderTimeout: FormatDuration(time.Duration(d.HeaderTimeout)), ReadTimeout: FormatDuration(time.Duration(d.ReadTimeout)),
			WriteTimeout: FormatDuration(time.Duration(d.WriteTimeout)), IdleTimeout: FormatDuration(time.Duration(d.IdleTimeout)),
		},
		TLSMinVersion: "1.2",
		Compression: &CompressionSpec{
			Algorithms: append([]string(nil), comp.Algorithms...), Types: append([]string(nil), comp.Types...),
			MinSize: FormatSize(comp.MinSize), Level: comp.Level,
		},
		Admin:   &AdminSpec{Address: "127.0.0.1:7080", SessionTTL: "8h"},
		Metrics: &MetricsSpec{Address: "127.0.0.1:9100", Path: "/metrics"},
	}
}

// publicHostRe is a host name a public CA can issue for: at least two labels, a top label that is not all digits.
var publicHostRe = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]([a-z0-9-]{0,61}[a-z0-9])?$`)
