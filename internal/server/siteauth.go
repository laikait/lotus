package server

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/netip"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/laikait/lotus/internal/audit"
	"github.com/laikait/lotus/internal/config/model"
	"github.com/laikait/lotus/internal/htaccess"
	"github.com/laikait/lotus/internal/ratelimit"
	"golang.org/x/crypto/bcrypt"
)

const (
	siteAuthFailures = 10
	siteAuthWindow   = 5 * time.Minute
	siteAuthRecheck  = 2 * time.Second
	siteAuthHashes   = 4
)

var (
	dummyOnce sync.Once
	dummyHash string
)

// randomPassword is a password nobody knows (not even this source).
func randomPassword() []byte {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return []byte(hex.EncodeToString(b))
}

// dummyBcrypt is a bcrypt hash of nothing in particular: an unknown user name is checked against it, so that a
// wrong name and a wrong password cost the same time.
func dummyBcrypt() string {
	dummyOnce.Do(func() {
		h, err := bcrypt.GenerateFromPassword(randomPassword(), 10)
		if err != nil {
			panic(err)
		}
		dummyHash = string(h)
	})
	return dummyHash
}

// siteAuth is a site's password protection (auth_basic_users in the configuration).
type siteAuth struct {
	cfg    *model.BasicAuth
	prefix []string // lower-case, without a trailing slash; "" is the whole site
	lock   *ratelimit.Lockout
	hashes chan struct{}
	audit  *audit.Log
	site   string
	log    func(msg string, args ...any)

	mu      sync.Mutex
	users   map[string]string
	mtime   time.Time
	size    int64
	checked time.Time
}

func newSiteAuth(cfg *model.BasicAuth, site string, au *audit.Log, log func(string, ...any)) (*siteAuth, error) {
	a := &siteAuth{cfg: cfg, lock: ratelimit.NewLockout(siteAuthFailures, siteAuthWindow, siteAuthWindow),
		hashes: make(chan struct{}, siteAuthHashes), audit: au, site: site, log: log}
	if len(cfg.Paths) == 0 {
		a.prefix = []string{""}
	}
	for _, p := range cfg.Paths {
		p = strings.ToLower(path.Clean(p))
		if p == "/" {
			p = ""
		}
		a.prefix = append(a.prefix, p)
	}
	if _, err := a.read(true); err != nil {
		return nil, fmt.Errorf("auth_basic_users: %w", err)
	}
	return a, nil
}

// read loads the password file; with force it ignores the recheck interval and reports problems.
func (a *siteAuth) read(force bool) (map[string]string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	if !force && a.users != nil && now.Sub(a.checked) < siteAuthRecheck {
		return a.users, nil
	}
	a.checked = now
	fi, err := os.Stat(a.cfg.UsersFile)
	if err == nil && (!fi.Mode().IsRegular() || fi.Size() > htaccess.MaxHtpasswdSize) {
		err = fmt.Errorf("%s is not a regular file of at most 4 MiB", a.cfg.UsersFile)
	}
	if err != nil {
		if force {
			return nil, err
		}
		return a.users, nil // keep the last good copy
	}
	if a.users != nil && fi.ModTime().Equal(a.mtime) && fi.Size() == a.size {
		return a.users, nil
	}
	data, err := os.ReadFile(a.cfg.UsersFile)
	if err != nil {
		if force {
			return nil, err
		}
		return a.users, nil
	}
	a.users, a.mtime, a.size = htaccess.ParseHtpasswd(data), fi.ModTime(), fi.Size()
	return a.users, nil
}

// protects says whether the request path needs a password.
func (a *siteAuth) protects(r *http.Request) bool {
	for _, raw := range []string{r.URL.Path, path.Clean("/" + r.URL.Path)} { // as sent, and with // /./ /../ resolved
		p := strings.ToLower(raw)
		if strings.HasPrefix(p, "/.well-known/acme-challenge/") {
			continue
		}
		for _, pre := range a.prefix {
			if pre == "" || p == pre || strings.HasPrefix(p, pre+"/") {
				return true
			}
		}
	}
	return false
}

// admit answers 401 or 429 itself and returns false when the request has no valid password.
func (a *siteAuth) admit(w http.ResponseWriter, r *http.Request, client netip.Addr) bool {
	if !a.protects(r) {
		return true
	}
	key := ratelimit.Key(client)
	if locked, left := a.lock.Locked(key, time.Now()); locked {
		w.Header().Set("Retry-After", fmt.Sprint(int(left/time.Second)+1))
		httpError(w, r, "too many wrong passwords: try again later", http.StatusTooManyRequests)
		return false
	}
	user, pass, ok := htaccess.ParseBasic(r.Header.Get("Authorization"))
	if ok {
		users, _ := a.read(false)
		hash, found := users[user]
		if !found {
			hash = dummyBcrypt()
		}
		a.hashes <- struct{}{} // bcrypt is slow on purpose: bound how many run at once
		good := htaccess.VerifyPassword(hash, pass) && found
		<-a.hashes
		if good {
			a.lock.Reset(key)
			return true
		}
		a.failed(key, client)
	}
	w.Header().Set("WWW-Authenticate", basicChallenge(a.cfg.Realm))
	httpError(w, r, "authentication required", http.StatusUnauthorized)
	return false
}

func (a *siteAuth) failed(key string, client netip.Addr) {
	event := "http.basic_auth_failed"
	if a.lock.Fail(key, time.Now()) {
		event = "http.basic_auth_lockout"
	}
	a.audit.Record(audit.Record{Event: event, Channel: audit.ChannelHTTP, SourceIP: audit.IP(client), Site: a.site,
		Outcome: audit.Denied, Status: http.StatusUnauthorized})
}
