package sitefile

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/laikait/lotus/internal/config"
	"github.com/laikait/lotus/internal/config/loader"
	"github.com/laikait/lotus/internal/config/model"
	"github.com/laikait/lotus/internal/proxy"
)

// An upstream group is a set of backend servers that a proxy site (or a route) sends requests to, with a balance
// method and health checks. Groups made on the Upstreams page live in the managed server file.

// MaxUpstreams is the most groups the managed file holds, MaxBackends the most backends in one group.
const (
	MaxUpstreams = 30
	MaxBackends  = 50
)

// SiteUpstreamPrefix starts the name of the group a proxy site with one URL makes for itself (see UpstreamName).
const SiteUpstreamPrefix = "site-"

// Balances are the values of the balance directive.
var Balances = []string{"round_robin", "least_conn", "random", "ip_hash", "uri_hash"}

// BackendSpec is one server of a group.
type BackendSpec struct {
	Address  string `json:"address"`             // http://host:port, https://host:port or unix:/path
	Weight   int    `json:"weight,omitempty"`    // 0 or 1: the default
	MaxConns int    `json:"max_conns,omitempty"` // 0: no limit
}

// HealthSpec is the health_check block. Empty fields use the server's defaults.
type HealthSpec struct {
	Path      string `json:"path,omitempty"` // "": only try to connect
	Interval  string `json:"interval,omitempty"`
	Timeout   string `json:"timeout,omitempty"`
	Healthy   int    `json:"healthy_threshold,omitempty"`
	Unhealthy int    `json:"unhealthy_threshold,omitempty"`
}

// UpstreamSpec is one group. Nil pointers and empty strings mean "the default".
type UpstreamSpec struct {
	Name            string        `json:"name"`
	Balance         string        `json:"balance,omitempty"`
	Backends        []BackendSpec `json:"backends"`
	ConnectTimeout  string        `json:"connect_timeout,omitempty"`
	ResponseTimeout string        `json:"response_timeout,omitempty"`
	IdleTimeout     string        `json:"idle_timeout,omitempty"`
	Retries         *int          `json:"retries,omitempty"`
	MaxFails        *int          `json:"max_fails,omitempty"`
	FailTimeout     string        `json:"fail_timeout,omitempty"`
	MaxConns        int           `json:"max_conns,omitempty"`
	Health          *HealthSpec   `json:"health_check,omitempty"`
	TLSVerify       *bool         `json:"tls_verify,omitempty"`
	TLSCA           string        `json:"tls_ca,omitempty"`
}

// Upstream returns the managed group called name.
func (sp ServerSpec) Upstream(name string) (UpstreamSpec, bool) {
	for _, u := range sp.Upstreams {
		if u.Name == name {
			return u, true
		}
	}
	return UpstreamSpec{}, false
}

// WithoutUpstream removes a group.
func (sp ServerSpec) WithoutUpstream(name string) ServerSpec {
	var keep []UpstreamSpec
	for _, u := range sp.Upstreams {
		if u.Name != name {
			keep = append(keep, u)
		}
	}
	sp.Upstreams = keep
	return sp
}

// WithUpstream adds a group, or replaces the one with the same name (keeping its place).
func (sp ServerSpec) WithUpstream(u UpstreamSpec) ServerSpec {
	out := append([]UpstreamSpec(nil), sp.Upstreams...)
	for i := range out {
		if out[i].Name == u.Name {
			out[i] = u
			sp.Upstreams = out
			return sp
		}
	}
	sp.Upstreams = append(out, u)
	return sp
}

func normalizeUpstreams(in []UpstreamSpec) []UpstreamSpec {
	for i := range in {
		u := &in[i]
		u.Name = strings.TrimSpace(u.Name)
		u.Balance = strings.TrimSpace(u.Balance)
		if u.Balance == "round_robin" {
			u.Balance = "" // the default
		}
		u.ConnectTimeout = strings.TrimSpace(u.ConnectTimeout)
		u.ResponseTimeout = strings.TrimSpace(u.ResponseTimeout)
		u.IdleTimeout = strings.TrimSpace(u.IdleTimeout)
		u.FailTimeout = strings.TrimSpace(u.FailTimeout)
		u.TLSCA = strings.ReplaceAll(strings.TrimSpace(u.TLSCA), `\`, "/")
		if u.TLSVerify != nil && *u.TLSVerify {
			u.TLSVerify = nil // the default
		}
		bs := make([]BackendSpec, 0, len(u.Backends))
		for _, b := range u.Backends {
			b.Address = strings.TrimRight(strings.TrimSpace(b.Address), "/")
			if b.Weight == 1 {
				b.Weight = 0
			}
			bs = append(bs, b)
		}
		u.Backends = bs
		if h := u.Health; h != nil {
			c := *h
			c.Path = strings.TrimSpace(c.Path)
			c.Interval = strings.TrimSpace(c.Interval)
			c.Timeout = strings.TrimSpace(c.Timeout)
			u.Health = &c
		}
	}
	return in
}

func validateUpstreams(in []UpstreamSpec) error {
	if len(in) > MaxUpstreams {
		return fmt.Errorf("at most %d upstream groups", MaxUpstreams)
	}
	seen := map[string]bool{}
	for _, u := range in {
		if !backendRe.MatchString(u.Name) {
			return fmt.Errorf("group name %q: use letters, digits, _ and - only (up to 64)", u.Name)
		}
		if strings.HasPrefix(u.Name, SiteUpstreamPrefix) {
			return fmt.Errorf("group name %q: names that start with %q are used by proxy sites", u.Name, SiteUpstreamPrefix)
		}
		if seen[u.Name] {
			return fmt.Errorf("group %q is listed twice", u.Name)
		}
		seen[u.Name] = true
		w := "group " + u.Name
		if u.Balance != "" && !oneOf(u.Balance, Balances...) {
			return fmt.Errorf("%s: the balance method must be one of %s", w, strings.Join(Balances, ", "))
		}
		if len(u.Backends) < 1 || len(u.Backends) > MaxBackends {
			return fmt.Errorf("%s: it needs 1 to %d backends", w, MaxBackends)
		}
		addrs := map[string]bool{}
		for _, b := range u.Backends {
			if err := checkBackendAddress(b.Address); err != nil {
				return fmt.Errorf("%s: %w", w, err)
			}
			if addrs[b.Address] {
				return fmt.Errorf("%s: the backend %s is listed twice", w, b.Address)
			}
			addrs[b.Address] = true
			if b.Weight < 0 || b.Weight > 1000 {
				return fmt.Errorf("%s, backend %s: the weight must be 1 to 1000", w, b.Address)
			}
			if b.MaxConns < 0 || b.MaxConns > 1000000 {
				return fmt.Errorf("%s, backend %s: most connections must be 1 to 1000000 (empty: no limit)", w, b.Address)
			}
		}
		for _, c := range []struct {
			what, v  string
			min, max time.Duration
		}{
			{"time to connect", u.ConnectTimeout, 100 * time.Millisecond, 10 * time.Minute},
			{"time to wait for a response", u.ResponseTimeout, time.Second, time.Hour},
			{"time an idle connection is kept", u.IdleTimeout, time.Second, time.Hour},
			{"time a failing backend stays out", u.FailTimeout, time.Second, time.Hour},
		} {
			if err := checkDuration(w+", "+c.what, c.v, c.min, c.max); err != nil {
				return err
			}
		}
		if u.Retries != nil && (*u.Retries < 0 || *u.Retries > 10) {
			return fmt.Errorf("%s: retries must be 0 to 10", w)
		}
		if u.MaxFails != nil && (*u.MaxFails < 0 || *u.MaxFails > 1000) {
			return fmt.Errorf("%s: failures before a backend is taken out must be 0 to 1000", w)
		}
		if u.MaxConns < 0 || u.MaxConns > 10000000 {
			return fmt.Errorf("%s: most requests at once must be 1 to 10000000 (empty: no limit)", w)
		}
		if h := u.Health; h != nil {
			if h.Path != "" && !urlPathRe.MatchString(h.Path) {
				return fmt.Errorf("%s, health check: the path must start with / and use letters, digits and ._~/- only", w)
			}
			if err := checkDuration(w+", health check interval", h.Interval, 100*time.Millisecond, time.Hour); err != nil {
				return err
			}
			if err := checkDuration(w+", health check timeout", h.Timeout, 10*time.Millisecond, 5*time.Minute); err != nil {
				return err
			}
			if h.Healthy < 0 || h.Healthy > 20 || h.Unhealthy < 0 || h.Unhealthy > 20 {
				return fmt.Errorf("%s, health check: the number of probes in a row must be 1 to 20", w)
			}
		}
		if u.TLSCA != "" {
			if err := checkFile(w+", certificate authority file", u.TLSCA); err != nil {
				return err
			}
		}
	}
	return nil
}

// checkBackendAddress accepts what the server accepts (proxy.ParseBackend) in the narrow form the admin writes:
// http(s)://host[:port] with no path, or unix:/path.
func checkBackendAddress(a string) error {
	if strings.HasPrefix(a, "unix:") {
		if err := checkPath(strings.TrimPrefix(a, "unix:")); err != nil {
			return fmt.Errorf("backend %q: %w", a, err)
		}
	} else if !proxyRe.MatchString(a) {
		return fmt.Errorf("backend %q must look like http://127.0.0.1:3000, https://app.internal:8443 or unix:/run/app.sock", a)
	}
	if _, err := proxy.ParseBackend(a); err != nil {
		return fmt.Errorf("backend %q: %w", a, err)
	}
	return nil
}

func renderUpstreams(b *strings.Builder, in []UpstreamSpec) {
	for _, u := range in {
		fmt.Fprintf(b, "\nupstream %q {\n", u.Name)
		for _, be := range u.Backends {
			if be.Weight == 0 && be.MaxConns == 0 {
				fmt.Fprintf(b, "    backend %q\n", be.Address)
				continue
			}
			fmt.Fprintf(b, "    backend %q {\n", be.Address)
			if be.Weight > 0 {
				fmt.Fprintf(b, "        weight %d\n", be.Weight)
			}
			if be.MaxConns > 0 {
				fmt.Fprintf(b, "        max_conns %d\n", be.MaxConns)
			}
			b.WriteString("    }\n")
		}
		if u.Balance != "" {
			fmt.Fprintf(b, "    balance %s\n", u.Balance)
		}
		for _, kv := range [][2]string{{"connect_timeout", u.ConnectTimeout}, {"response_timeout", u.ResponseTimeout}, {"idle_timeout", u.IdleTimeout}} {
			if kv[1] != "" {
				fmt.Fprintf(b, "    %s %s\n", kv[0], kv[1])
			}
		}
		if u.Retries != nil {
			fmt.Fprintf(b, "    retries %d\n", *u.Retries)
		}
		if u.MaxFails != nil {
			fmt.Fprintf(b, "    max_fails %d\n", *u.MaxFails)
		}
		if u.FailTimeout != "" {
			fmt.Fprintf(b, "    fail_timeout %s\n", u.FailTimeout)
		}
		if u.MaxConns > 0 {
			fmt.Fprintf(b, "    max_conns %d\n", u.MaxConns)
		}
		if h := u.Health; h != nil {
			b.WriteString("    health_check {\n")
			if h.Path != "" {
				fmt.Fprintf(b, "        path %q\n", h.Path)
			}
			if h.Interval != "" {
				fmt.Fprintf(b, "        interval %s\n", h.Interval)
			}
			if h.Timeout != "" {
				fmt.Fprintf(b, "        timeout %s\n", h.Timeout)
			}
			if h.Healthy > 0 {
				fmt.Fprintf(b, "        healthy_threshold %d\n", h.Healthy)
			}
			if h.Unhealthy > 0 {
				fmt.Fprintf(b, "        unhealthy_threshold %d\n", h.Unhealthy)
			}
			b.WriteString("    }\n")
		}
		if u.TLSVerify != nil { // only false is kept
			fmt.Fprintf(b, "    tls_verify %t\n", *u.TLSVerify)
		}
		if u.TLSCA != "" {
			fmt.Fprintf(b, "    tls_ca %q\n", u.TLSCA)
		}
		b.WriteString("}\n")
	}
}

// UpstreamSource says where a group of the configuration files was written: "managed" (the Upstreams page), "site" (made
// for a proxy site with one URL) or "config" (written by hand).
type UpstreamInfo struct {
	Name     string
	Source   string
	Backends []string
	Balance  string
}

// Upstreams lists the groups of the configuration files (not what the server runs) with where each came from. ok is
// false when the files are not valid.
func (s *Store) Upstreams(managed ServerSpec) (list []UpstreamInfo, ok bool) {
	res, _ := config.Check(s.Config, loader.Options{})
	if res == nil || res.Config == nil {
		return nil, false
	}
	for _, mu := range res.Config.Upstreams {
		list = append(list, upstreamInfo(mu, managed))
	}
	return list, true
}

func upstreamInfo(mu model.Upstream, managed ServerSpec) UpstreamInfo {
	in := UpstreamInfo{Name: mu.Name, Balance: mu.Balance}
	switch _, isManaged := managed.Upstream(mu.Name); {
	case isManaged:
		in.Source = "managed"
	case strings.HasPrefix(mu.Name, SiteUpstreamPrefix):
		in.Source = "site"
	default:
		in.Source = "config"
	}
	for _, b := range mu.Backends {
		in.Backends = append(in.Backends, b.Address)
	}
	return in
}

// ErrUpstreamInUse is the reason a group can't be deleted: a site still sends requests to it.
var ErrUpstreamInUse = errors.New("a site or route still sends requests to this group")

// UpstreamUsers maps each upstream name of the configuration files to the sites that send requests to it.
func (s *Store) UpstreamUsers() map[string][]string {
	out := map[string][]string{}
	res, _ := config.Check(s.Config, loader.Options{})
	if res == nil || res.Config == nil {
		return out
	}
	for _, site := range res.Config.Sites {
		seen := map[string]bool{}
		for _, rs := range [][]model.Route{site.Routes, site.Named} {
			for _, r := range rs {
				if r.Actions.Proxy != "" && !seen[r.Actions.Proxy] {
					seen[r.Actions.Proxy] = true
					out[r.Actions.Proxy] = append(out[r.Actions.Proxy], site.Name)
				}
			}
		}
	}
	return out
}

// UpstreamGroupNames lists the groups a proxy site can choose: those of the configuration files except the ones proxy
// sites made for themselves.
func (s *Store) UpstreamGroupNames() []string {
	names := []string{}
	res, _ := config.Check(s.Config, loader.Options{})
	if res == nil || res.Config == nil {
		return names
	}
	for _, u := range res.Config.Upstreams {
		if !strings.HasPrefix(u.Name, SiteUpstreamPrefix) {
			names = append(names, u.Name)
		}
	}
	sort.Strings(names)
	return names
}
