package sitefile

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/laikait/lotus/internal/config"
	"github.com/laikait/lotus/internal/config/loader"
	"github.com/laikait/lotus/internal/config/model"
	"github.com/laikait/lotus/internal/config/schema"
)

// The managed server file holds the server-level settings that the admin may change: PHP pools, listeners, upstream groups,
// settings and the HTTPS wizard. It is sites.d/00-lotus-server.conf (the 00 makes it load first), written the same way as a site file: a
// marker, a spec line, and text that must equal what is rendered from the spec, or the file counts as hand-written.

// ServerFile is the name (without .conf) of the managed server file.
const ServerFile = "00-lotus-server"

// ServerMarker is the first line of the managed server file.
const ServerMarker = "# Managed by LOTUS (the web admin: PHP pools, HTTPS). Keep this line and the layout, or the admin shows it read-only."

// StagingCA is Let's Encrypt's test CA. Its certificates are not trusted by browsers, but its limits are generous.
const StagingCA = "https://acme-staging-v02.api.letsencrypt.org/directory"

// PHPPoolSpec is one php_backend that LOTUS starts php-cgi processes for.
type PHPPoolSpec struct {
	Name        string `json:"name"`
	Command     string `json:"command"`                // a path, or a bare name looked up in PATH
	Processes   int    `json:"processes"`              // 1 to 64
	MaxRequests int    `json:"max_requests,omitempty"` // 0: never replace a process
	PHPIni      string `json:"php_ini,omitempty"`
	Timeout     int    `json:"timeout"` // seconds, 1 to 600
}

// HTTPSSpec is what the HTTPS wizard writes: automatic certificates and the listeners they need.
type HTTPSSpec struct {
	Email   string `json:"email"`
	HTTPS   string `json:"https"`           // address of the HTTPS listener, such as 0.0.0.0:443
	HTTP    string `json:"http,omitempty"`  // address of a plain HTTP listener (HTTP-01 challenges); "" for none
	Staging bool   `json:"staging"`         // use the test CA
	HTTP3   bool   `json:"http3,omitempty"` // also HTTP/3 (QUIC over UDP) on the HTTPS address
	// KeepHTTP and KeepHTTPS: a listener that was not made here (the package's, or one from the Listeners page) already
	// binds that address, so no listener is written for it: a second one on the same address would make the
	// configuration invalid. The admin sets them when it saves.
	KeepHTTP  bool `json:"keep_http,omitempty"`
	KeepHTTPS bool `json:"keep_https,omitempty"`
}

// ListenerSpec is one listener made on the Listeners page: where the server accepts connections.
type ListenerSpec struct {
	Name    string `json:"name"`
	Address string `json:"address"`         // host:port, such as 0.0.0.0:80, 127.0.0.1:8080 or [::]:443
	HTTPS   bool   `json:"https,omitempty"` // TLS on this listener
	HTTP3   bool   `json:"http3,omitempty"` // also HTTP/3 over UDP on the same port; needs HTTPS
	// ProxyProtocol: every connection starts with a PROXY protocol header from one of the load balancers in ProxyFrom
	// (addresses or networks). Not with HTTP/3.
	ProxyProtocol bool     `json:"proxy_protocol,omitempty"`
	ProxyFrom     []string `json:"proxy_protocol_from,omitempty"`
}

// MaxProxyFrom is the most entries a listener's proxy_protocol_from list holds on the Listeners page.
const MaxProxyFrom = 32

// MaxListeners is the most listeners the managed file holds.
const MaxListeners = 20

// ServerSpec is everything the managed server file says.
type ServerSpec struct {
	PHP        []PHPPoolSpec  `json:"php,omitempty"`
	DefaultPHP string         `json:"default_php,omitempty"` // the pool new PHP sites use; one of PHP
	Listeners  []ListenerSpec `json:"listeners,omitempty"`
	Upstreams  []UpstreamSpec `json:"upstreams,omitempty"` // groups of backend servers (the Upstreams page)
	Caches     []CacheSpec    `json:"caches,omitempty"`    // response cache zones (the Cache page)
	HTTPS      *HTTPSSpec     `json:"https,omitempty"`
	// The server settings (limits, proxies, TLS, compression, admin, metrics): see settings.go. The fields are
	// written at the top level of the spec.
	SettingsSpec
}

// WithoutListener removes a listener.
func (sp ServerSpec) WithoutListener(name string) ServerSpec {
	var keep []ListenerSpec
	for _, l := range sp.Listeners {
		if l.Name != name {
			keep = append(keep, l)
		}
	}
	sp.Listeners = keep
	return sp
}

// AddListener adds a listener (at the end).
func (sp ServerSpec) AddListener(l ListenerSpec) ServerSpec {
	sp.Listeners = append(append([]ListenerSpec(nil), sp.Listeners...), l)
	return sp
}

// ReplaceListener changes the listener called name, keeping its place. ok is false when there is none.
func (sp ServerSpec) ReplaceListener(name string, l ListenerSpec) (ServerSpec, bool) {
	out := append([]ListenerSpec(nil), sp.Listeners...)
	for i := range out {
		if out[i].Name == name {
			out[i] = l
			sp.Listeners = out
			return sp, true
		}
	}
	return sp, false
}

// DefaultPool is the pool a new PHP site gets: the chosen default, else the first pool. "" when there is none.
func (sp ServerSpec) DefaultPool() string {
	for _, p := range sp.PHP {
		if p.Name == sp.DefaultPHP {
			return p.Name
		}
	}
	if len(sp.PHP) > 0 {
		return sp.PHP[0].Name
	}
	return ""
}

// WithoutPool removes a pool and, if it was the default, the default.
func (sp ServerSpec) WithoutPool(name string) ServerSpec {
	var keep []PHPPoolSpec
	for _, p := range sp.PHP {
		if p.Name != name {
			keep = append(keep, p)
		}
	}
	sp.PHP = keep
	if sp.DefaultPHP == name {
		sp.DefaultPHP = ""
	}
	return sp
}

// AddPool adds a pool; the first pool ever added becomes the default.
func (sp ServerSpec) AddPool(p PHPPoolSpec) ServerSpec {
	if len(sp.PHP) == 0 && sp.DefaultPHP == "" {
		sp.DefaultPHP = p.Name
	}
	sp.PHP = append(append([]PHPPoolSpec(nil), sp.PHP...), p)
	return sp
}

var (
	emailRe   = regexp.MustCompile(`^[A-Za-z0-9._%+-]{1,64}@[A-Za-z0-9.-]{1,190}\.[A-Za-z]{2,}$`)
	commandRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)
	// A host name or IPv4 address, or an IPv6 address (net.SplitHostPort has taken the brackets off it).
	hostRe = regexp.MustCompile(`^[A-Za-z0-9.-]*$|^[0-9A-Fa-f:]+$`)
)

// Names of the listeners the wizard makes. Another listener with the same name makes the check fail, as it should.
const (
	HTTPSListener = "lotus-https"
	HTTPListener  = "lotus-http"
)

// NormalizeServer trims the text fields and fills the defaults.
func NormalizeServer(sp ServerSpec) ServerSpec {
	sp.DefaultPHP = strings.TrimSpace(sp.DefaultPHP)
	for i := range sp.PHP {
		p := &sp.PHP[i]
		p.Name = strings.TrimSpace(p.Name)
		p.Command = strings.ReplaceAll(strings.TrimSpace(p.Command), `\`, "/")
		p.PHPIni = strings.ReplaceAll(strings.TrimSpace(p.PHPIni), `\`, "/")
		if p.Timeout == 0 {
			p.Timeout = 60
		}
	}
	for i := range sp.Listeners {
		l := &sp.Listeners[i]
		l.Name = strings.TrimSpace(l.Name)
		l.Address = strings.TrimSpace(l.Address)
		if !l.HTTPS {
			l.HTTP3 = false // HTTP/3 is TLS only
		}
		var from []string
		for _, f := range l.ProxyFrom {
			if f = strings.TrimSpace(f); f != "" {
				from = append(from, f)
			}
		}
		l.ProxyFrom = from
		if !l.ProxyProtocol {
			l.ProxyFrom = nil
		}
	}
	sp.Upstreams = normalizeUpstreams(sp.Upstreams)
	sp.Caches = normalizeCaches(sp.Caches)
	sp.SettingsSpec = normalizeServerSettings(sp.SettingsSpec)
	if sp.HTTPS != nil {
		h := *sp.HTTPS
		h.Email = strings.TrimSpace(h.Email)
		h.HTTPS = strings.TrimSpace(h.HTTPS)
		h.HTTP = strings.TrimSpace(h.HTTP)
		if h.HTTPS == "" {
			h.HTTPS = "0.0.0.0:443"
		}
		sp.HTTPS = &h
	}
	return sp
}

func checkAddress(a string) error {
	host, port, err := net.SplitHostPort(a)
	if err != nil || !hostRe.MatchString(host) {
		return fmt.Errorf("address %q must look like 0.0.0.0:443 or [::]:443", a)
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return fmt.Errorf("address %q: the port must be 1 to 65535", a)
	}
	return nil
}

// ValidateServer checks a normalized ServerSpec. The values end up in a file, so each has a strict pattern.
func ValidateServer(sp ServerSpec) error {
	if len(sp.PHP) > 20 {
		return errors.New("at most 20 PHP pools")
	}
	seen := map[string]bool{}
	for _, p := range sp.PHP {
		if !backendRe.MatchString(p.Name) {
			return fmt.Errorf("pool name %q: use letters, digits, _ and - only", p.Name)
		}
		if seen[p.Name] {
			return fmt.Errorf("pool %q is listed twice", p.Name)
		}
		seen[p.Name] = true
		if strings.Contains(p.Command, "/") {
			if err := checkPath(p.Command); err != nil {
				return fmt.Errorf("pool %q, php-cgi program: %w", p.Name, err)
			}
		} else if !commandRe.MatchString(p.Command) {
			return fmt.Errorf("pool %q: the php-cgi program must be a full path (C:/xampp/php/php-cgi.exe) or a name found in PATH (php-cgi)", p.Name)
		}
		if p.Processes < 1 || p.Processes > 64 {
			return fmt.Errorf("pool %q: processes must be 1 to 64", p.Name)
		}
		if p.MaxRequests < 0 || p.MaxRequests > 1000000 {
			return fmt.Errorf("pool %q: max requests must be 0 to 1000000", p.Name)
		}
		if p.Timeout < 1 || p.Timeout > 600 {
			return fmt.Errorf("pool %q: the timeout must be 1 to 600 seconds", p.Name)
		}
		if p.PHPIni != "" {
			if err := checkPath(p.PHPIni); err != nil {
				return fmt.Errorf("pool %q, php.ini: %w", p.Name, err)
			}
		}
	}
	if sp.DefaultPHP != "" && !seen[sp.DefaultPHP] {
		return fmt.Errorf("the default PHP pool %q is not one of the pools here", sp.DefaultPHP)
	}
	if len(sp.Listeners) > MaxListeners {
		return fmt.Errorf("at most %d listeners", MaxListeners)
	}
	listenerSeen := map[string]bool{}
	for _, l := range sp.Listeners {
		if !backendRe.MatchString(l.Name) {
			return fmt.Errorf("listener name %q: use letters, digits, _ and - only (up to 64)", l.Name)
		}
		if sp.HTTPS != nil && (l.Name == HTTPSListener || l.Name == HTTPListener) {
			return fmt.Errorf("the listener name %q is used by the HTTPS setup", l.Name)
		}
		if listenerSeen[l.Name] {
			return fmt.Errorf("listener %q is listed twice", l.Name)
		}
		listenerSeen[l.Name] = true
		if err := checkAddress(l.Address); err != nil {
			return fmt.Errorf("listener %q: %w", l.Name, err)
		}
		if l.HTTP3 && !l.HTTPS {
			return fmt.Errorf("listener %q: HTTP/3 needs HTTPS", l.Name)
		}
		if err := validateProxyFrom(l); err != nil {
			return fmt.Errorf("listener %q: %w", l.Name, err)
		}
	}
	if err := validateUpstreams(sp.Upstreams); err != nil {
		return err
	}
	if err := validateCaches(sp.Caches); err != nil {
		return err
	}
	if err := validateServerSettings(sp.SettingsSpec); err != nil {
		return err
	}
	if h := sp.HTTPS; h != nil {
		if len(h.Email) > 254 || !emailRe.MatchString(h.Email) {
			return fmt.Errorf("%q is not an e-mail address (the certificate authority sends expiry warnings to it)", h.Email)
		}
		if err := checkAddress(h.HTTPS); err != nil {
			return err
		}
		if h.HTTP != "" {
			if err := checkAddress(h.HTTP); err != nil {
				return err
			}
			if h.HTTP == h.HTTPS {
				return errors.New("the HTTP and HTTPS listeners can't use the same address")
			}
		}
	}
	return nil
}

// validateProxyFrom checks the PROXY protocol settings of a listener, as the configuration check does.
func validateProxyFrom(l ListenerSpec) error {
	if !l.ProxyProtocol {
		return nil
	}
	if l.HTTP3 {
		return errors.New("HTTP/3 can't be used with the PROXY protocol (QUIC carries no PROXY header): use another listener for it")
	}
	if len(l.ProxyFrom) == 0 {
		return errors.New("the PROXY protocol needs the addresses of the load balancers that may connect")
	}
	if len(l.ProxyFrom) > MaxProxyFrom {
		return fmt.Errorf("at most %d load balancer addresses", MaxProxyFrom)
	}
	seen := map[netip.Prefix]bool{}
	for _, f := range l.ProxyFrom {
		if strings.ContainsAny(f, "\"\\\n") {
			return fmt.Errorf("%q is not an IP address or network", f)
		}
		p, ok := schema.ProxyFromPrefix(f)
		switch {
		case !ok:
			return fmt.Errorf("%q is not an IP address or network (such as 10.0.2.15 or 10.0.2.0/24)", f)
		case p.Bits() == 0:
			return fmt.Errorf("%q would let every address send a PROXY header: list only your load balancers", f)
		case seen[p]:
			return fmt.Errorf("%q is listed twice", f)
		}
		seen[p] = true
	}
	return nil
}

// RenderServer is the text of the managed server file for a normalized, valid spec.
func RenderServer(sp ServerSpec) string {
	var b strings.Builder
	b.WriteString(ServerMarker + "\n")
	js, _ := json.Marshal(sp)
	b.WriteString(SpecPrefix + string(js) + "\n")
	for _, p := range sp.PHP {
		fmt.Fprintf(&b, "\nphp_backend %q {\n    command %q\n    processes %d\n", p.Name, p.Command, p.Processes)
		if p.MaxRequests > 0 {
			fmt.Fprintf(&b, "    max_requests %d\n", p.MaxRequests)
		}
		if p.PHPIni != "" {
			fmt.Fprintf(&b, "    php_ini %q\n", p.PHPIni)
		}
		fmt.Fprintf(&b, "    timeout %ds\n}\n", p.Timeout)
	}
	for _, l := range sp.Listeners {
		fmt.Fprintf(&b, "\nlisten %q {\n    address %q\n", l.Name, l.Address)
		if l.HTTPS {
			b.WriteString("    protocol https\n")
		}
		if l.HTTP3 {
			b.WriteString("    http3 true\n")
		}
		if l.ProxyProtocol {
			b.WriteString("    proxy_protocol true\n    proxy_protocol_from [")
			for i, f := range l.ProxyFrom {
				if i > 0 {
					b.WriteString(",")
				}
				fmt.Fprintf(&b, " %q", f)
			}
			b.WriteString(" ]\n")
		}
		b.WriteString("}\n")
	}
	if h := sp.HTTPS; h != nil {
		if h.HTTP != "" && !h.KeepHTTP {
			fmt.Fprintf(&b, "\nlisten %q {\n    address %q\n}\n", HTTPListener, h.HTTP)
		}
		if !h.KeepHTTPS {
			fmt.Fprintf(&b, "\nlisten %q {\n    address %q\n    protocol https\n", HTTPSListener, h.HTTPS)
			if h.HTTP3 {
				b.WriteString("    http3 true\n")
			}
			b.WriteString("}\n")
		}
	}
	renderUpstreams(&b, sp.Upstreams)
	renderCaches(&b, sp.Caches)
	renderSettings(&b, sp.SettingsSpec)
	// One tls block: the lowest TLS version of the settings and the acme block of the HTTPS setup are in the same
	// directive, and a directive can be written only once.
	if sp.TLSMinVersion != "" || sp.HTTPS != nil {
		b.WriteString("\ntls {\n")
		if sp.TLSMinVersion != "" {
			fmt.Fprintf(&b, "    min_version %q\n", sp.TLSMinVersion)
		}
		if h := sp.HTTPS; h != nil {
			fmt.Fprintf(&b, "    acme {\n        email %q\n", h.Email)
			if h.Staging {
				fmt.Fprintf(&b, "        ca %q\n", StagingCA)
			}
			b.WriteString("    }\n")
		}
		b.WriteString("}\n")
	}
	return b.String()
}

// parseServer reads the managed server file. ok is false if it was changed by hand.
func parseServer(text string) (ServerSpec, bool) {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	lines := strings.SplitN(text, "\n", 3)
	if len(lines) < 2 || lines[0] != ServerMarker || !strings.HasPrefix(lines[1], SpecPrefix) {
		return ServerSpec{}, false
	}
	var sp ServerSpec
	dec := json.NewDecoder(strings.NewReader(strings.TrimPrefix(lines[1], SpecPrefix)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&sp); err != nil {
		return ServerSpec{}, false
	}
	sp = NormalizeServer(sp)
	if ValidateServer(sp) != nil || RenderServer(sp) != text {
		return ServerSpec{}, false
	}
	return sp, true
}

// ErrServerFileByHand means the server file exists but was changed by hand, so it can't be changed here.
var ErrServerFileByHand = errors.New("the server file sites.d/00-lotus-server.conf was changed by hand, so it can't be changed here")

// Server returns what the managed server file says (an empty spec if there is none). editable is false when the file
// exists but was changed by hand.
func (s *Store) Server() (sp ServerSpec, editable bool, err error) {
	data, err := os.ReadFile(s.File(ServerFile))
	if errors.Is(err, os.ErrNotExist) {
		return ServerSpec{}, true, nil
	}
	if err != nil {
		return ServerSpec{}, false, err
	}
	sp, ok := parseServer(string(data))
	return sp, ok, nil
}

// SaveServer writes the managed server file for sp, or removes it when sp says nothing. The whole configuration is
// checked and the old file put back if it is not valid. It returns the old text for Restore.
func (s *Store) SaveServer(sp ServerSpec) (old []byte, err error) {
	sp = NormalizeServer(sp)
	if err := ValidateServer(sp); err != nil {
		return nil, &ValidationError{Msg: err.Error()}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	file := s.File(ServerFile)
	old, err = os.ReadFile(file)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err == nil {
		if _, ok := parseServer(string(old)); !ok {
			return nil, ErrServerFileByHand
		}
	} else {
		old = nil
	}
	if len(sp.PHP) == 0 && len(sp.Listeners) == 0 && len(sp.Upstreams) == 0 && len(sp.Caches) == 0 && sp.HTTPS == nil && sp.SettingsSpec.IsEmpty() {
		if old == nil {
			return nil, nil
		}
		if err := os.Remove(file); err != nil {
			return nil, err
		}
		if res, diags := config.Check(s.Config, loader.Options{}); res == nil { // removing a pool can break a site that uses it
			_ = os.WriteFile(file, old, 0o644)
			return nil, &InvalidError{Diagnostics: diags}
		}
		return old, nil
	}
	return old, s.write(file, RenderServer(sp), old)
}

// Running describes what the configuration files say now (not what the server runs): the listeners and the ACME
// e-mail, for the HTTPS wizard. ok is false when the files are not valid.
func (s *Store) Running() (listeners []model.Listener, acmeEmail string, hasACME, ok bool) {
	res, _ := config.Check(s.Config, loader.Options{})
	if res == nil || res.Config == nil {
		return nil, "", false, false
	}
	if a := res.Config.TLS.ACME; a != nil {
		acmeEmail, hasACME = a.Email, true
	}
	return res.Config.Listeners, acmeEmail, hasACME, true
}

// ListenerNames lists the listener names of the current configuration files, for the site form.
func (s *Store) ListenerNames() []string {
	ls, _, _, ok := s.Running()
	names := []string{}
	if !ok {
		return names
	}
	for _, l := range ls {
		names = append(names, l.Name)
	}
	return names
}

// PHPBackendCommands maps each php_backend of the configuration files that LOTUS starts itself to its program path.
func (s *Store) PHPBackendCommands() map[string]string {
	out := map[string]string{}
	res, _ := config.Check(s.Config, loader.Options{})
	if res == nil || res.Config == nil {
		return out
	}
	for _, b := range res.Config.PHPBackends {
		if b.Command != "" {
			out[b.Name] = b.Command
		}
	}
	return out
}
