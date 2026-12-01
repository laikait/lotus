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
)

// A cache zone is a memory budget for stored responses. Sites that proxy or run PHP name a zone to have their answers
// kept (the site form's "Cache" setting). Zones made on the Cache page live in the managed server file.

// MaxCaches is the most zones the managed file holds.
const MaxCaches = 20

// CacheSpec is one zone. Empty fields use the server's defaults (64mib and 1mib).
type CacheSpec struct {
	Name         string `json:"name"`
	MaxSize      string `json:"max_size,omitempty"`       // for example 256mib
	MaxEntrySize string `json:"max_entry_size,omitempty"` // the largest body that is kept, for example 2mib
}

// Cache returns the managed zone called name.
func (sp ServerSpec) Cache(name string) (CacheSpec, bool) {
	for _, c := range sp.Caches {
		if c.Name == name {
			return c, true
		}
	}
	return CacheSpec{}, false
}

// WithoutCache removes a zone.
func (sp ServerSpec) WithoutCache(name string) ServerSpec {
	var keep []CacheSpec
	for _, c := range sp.Caches {
		if c.Name != name {
			keep = append(keep, c)
		}
	}
	sp.Caches = keep
	return sp
}

// WithCache adds a zone, or replaces the one with the same name (keeping its place).
func (sp ServerSpec) WithCache(c CacheSpec) ServerSpec {
	out := append([]CacheSpec(nil), sp.Caches...)
	for i := range out {
		if out[i].Name == c.Name {
			out[i] = c
			sp.Caches = out
			return sp
		}
	}
	sp.Caches = append(out, c)
	return sp
}

func normalizeCaches(in []CacheSpec) []CacheSpec {
	for i := range in {
		in[i].Name = strings.TrimSpace(in[i].Name)
		in[i].MaxSize = strings.ToLower(strings.TrimSpace(in[i].MaxSize))
		in[i].MaxEntrySize = strings.ToLower(strings.TrimSpace(in[i].MaxEntrySize))
	}
	return in
}

const (
	defaultCacheSize      = 64 << 20
	defaultCacheEntrySize = 1 << 20
)

func validateCaches(in []CacheSpec) error {
	if len(in) > MaxCaches {
		return fmt.Errorf("at most %d cache zones", MaxCaches)
	}
	seen := map[string]bool{}
	for _, c := range in {
		if !backendRe.MatchString(c.Name) {
			return fmt.Errorf("zone name %q: use letters, digits, _ and - only (up to 64)", c.Name)
		}
		if seen[c.Name] {
			return fmt.Errorf("zone %q is listed twice", c.Name)
		}
		seen[c.Name] = true
		w := "zone " + c.Name
		if err := checkSize(w+", memory", c.MaxSize, 1<<20, 1<<40); err != nil {
			return err
		}
		if err := checkSize(w+", largest stored response", c.MaxEntrySize, 1, 1<<40); err != nil {
			return err
		}
		size, entry := int64(defaultCacheSize), int64(defaultCacheEntrySize)
		if n, ok := parseSize(c.MaxSize); ok && c.MaxSize != "" {
			size = n
		}
		if n, ok := parseSize(c.MaxEntrySize); ok && c.MaxEntrySize != "" {
			entry = n
		}
		if entry > size {
			return fmt.Errorf("%s: the largest stored response (%s) can't be bigger than the zone (%s)", w, FormatSize(entry), FormatSize(size))
		}
	}
	return nil
}

func renderCaches(b *strings.Builder, in []CacheSpec) {
	for _, c := range in {
		if c.MaxSize == "" && c.MaxEntrySize == "" {
			fmt.Fprintf(b, "\ncache %q\n", c.Name)
			continue
		}
		fmt.Fprintf(b, "\ncache %q {\n", c.Name)
		if c.MaxSize != "" {
			fmt.Fprintf(b, "    max_size %s\n", c.MaxSize)
		}
		if c.MaxEntrySize != "" {
			fmt.Fprintf(b, "    max_entry_size %s\n", c.MaxEntrySize)
		}
		b.WriteString("}\n")
	}
}

// CacheInfo is a zone of the configuration files (not what the server runs) with where it was written: "managed" (the
// Cache page) or "config" (by hand).
type CacheInfo struct {
	Name         string `json:"name"`
	Source       string `json:"source"`
	MaxSize      string `json:"max_size"`
	MaxEntrySize string `json:"max_entry_size"`
}

// Caches lists the zones of the configuration files. ok is false when the files are not valid.
func (s *Store) Caches(managed ServerSpec) (list []CacheInfo, ok bool) {
	res, _ := config.Check(s.Config, loader.Options{})
	if res == nil || res.Config == nil {
		return nil, false
	}
	for _, z := range res.Config.Caches {
		in := CacheInfo{Name: z.Name, Source: "config", MaxSize: FormatSize(z.MaxSize), MaxEntrySize: FormatSize(z.MaxEntrySize)}
		if _, ok := managed.Cache(z.Name); ok {
			in.Source = "managed"
		}
		list = append(list, in)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	return list, true
}

// CacheZoneNames lists the zones a site can choose.
func (s *Store) CacheZoneNames() []string {
	names := []string{}
	res, _ := config.Check(s.Config, loader.Options{})
	if res == nil || res.Config == nil {
		return names
	}
	for _, z := range res.Config.Caches {
		names = append(names, z.Name)
	}
	sort.Strings(names)
	return names
}

// ErrCacheInUse is the reason a zone can't be deleted: a site still keeps its answers in it.
var ErrCacheInUse = errors.New("a site or route still uses this cache zone")

// CacheUsers maps each zone to the sites that have a route using it.
func (s *Store) CacheUsers() map[string][]string {
	out := map[string][]string{}
	res, _ := config.Check(s.Config, loader.Options{})
	if res == nil || res.Config == nil {
		return out
	}
	var walk func(rs []model.Route, seen map[string]bool, site string)
	walk = func(rs []model.Route, seen map[string]bool, site string) {
		for _, r := range rs {
			if r.Cache != nil && !seen[r.Cache.Zone] {
				seen[r.Cache.Zone] = true
				out[r.Cache.Zone] = append(out[r.Cache.Zone], site)
			}
			walk(r.Children, seen, site)
		}
	}
	for _, site := range res.Config.Sites {
		seen := map[string]bool{}
		walk(site.Routes, seen, site.Name)
		walk(site.Named, seen, site.Name)
	}
	return out
}

// cacheDirective is the cache block of a site's route (the route that proxies or runs PHP), indented for a route.
func cacheDirective(sp Spec) string {
	if sp.CacheZone == "" {
		return ""
	}
	if sp.CacheTTL == "" && sp.CacheStale == "" {
		return fmt.Sprintf("        cache %q\n", sp.CacheZone)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "        cache %q {\n", sp.CacheZone)
	if sp.CacheTTL != "" {
		fmt.Fprintf(&b, "            ttl %s\n", sp.CacheTTL)
	}
	if sp.CacheStale != "" {
		fmt.Fprintf(&b, "            stale_if_error %s\n", sp.CacheStale)
	}
	b.WriteString("        }\n")
	return b.String()
}

func normalizeSiteCache(sp *Spec) {
	sp.CacheZone = strings.TrimSpace(sp.CacheZone)
	sp.CacheTTL = strings.TrimSpace(sp.CacheTTL)
	sp.CacheStale = strings.TrimSpace(sp.CacheStale)
	if sp.CacheZone == "" || !(isPHP(sp.Template) || sp.Template == "proxy") {
		sp.CacheZone, sp.CacheTTL, sp.CacheStale = "", "", ""
	}
}

func validateSiteCache(sp Spec) error {
	if sp.CacheZone == "" {
		return nil
	}
	if !backendRe.MatchString(sp.CacheZone) {
		return fmt.Errorf("cache zone %q: use letters, digits, _ and - only", sp.CacheZone)
	}
	if err := checkDuration("cache time", sp.CacheTTL, 0, 30*24*time.Hour); err != nil {
		return err
	}
	return checkDuration("cache time when the backend fails", sp.CacheStale, 0, 30*24*time.Hour)
}
