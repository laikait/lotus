package admin

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"
)

// API tokens: credentials for scripts and tools that cannot sign in through a browser (docs/architecture/admin.md).
// A token is "lotus_v1.<id>.<secret>"; the file keeps the id and the SHA-256 of the secret, never the secret. The
// secret has 256 random bits, so a fast hash is enough (a password hash is for human-chosen secrets).

const (
	tokenPrefix    = "lotus_v1."
	tokenIDLen     = 22 // 16 random bytes, base64url without padding
	tokenSecretLen = 43 // 32 random bytes
	maxTokens      = 200
	maxTokenFile   = 1 << 20
	maxTokenLabel  = 64
)

var (
	tokenIDRe    = regexp.MustCompile(`^[A-Za-z0-9_-]{22}$`)
	tokenSecretR = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)
)

// APIToken is the stored form of one token.
type APIToken struct {
	ID      string     `json:"id"`
	Label   string     `json:"label"`
	Role    string     `json:"role"`
	Hash    string     `json:"hash"` // SHA-256 of the secret, base64url
	Created time.Time  `json:"created"`
	Expires *time.Time `json:"expires,omitempty"`
	Allow   []string   `json:"allow,omitempty"` // CIDRs the token may be used from; empty: any address the admin allows
}

// Tokens reads and writes the tokens file. Every call reads the file again, so a revoked token stops working at once.
// A missing file means no tokens; an unsafe or damaged one is an error (bearer authentication then fails closed).
type Tokens struct{ Path string }

// TokensPathFor is where the tokens file lives for a users file: next to it.
func TokensPathFor(usersPath string) string {
	if filepath.Base(usersPath) == "admin-users.txt" {
		return filepath.Join(filepath.Dir(usersPath), "admin-tokens.json")
	}
	return usersPath + ".tokens.json" // two admin configurations in one folder do not share tokens
}

type tokenFile struct {
	Tokens []APIToken `json:"tokens"`
}

// ValidTokenLabel reports whether label can name a token.
func ValidTokenLabel(label string) bool {
	if label == "" || len(label) > maxTokenLabel {
		return false
	}
	for _, r := range label {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// List returns the tokens, oldest first.
func (t Tokens) List() ([]APIToken, error) {
	fi, err := os.Lstat(t.Path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", t.Path)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s is readable by other accounts (mode %o); it must be 0600", t.Path, fi.Mode().Perm())
	}
	if fi.Size() > maxTokenFile {
		return nil, fmt.Errorf("%s is too large", t.Path)
	}
	f, err := os.Open(t.Path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	// The file that was checked is the file that is read (the folder could be changed between the two).
	if fi2, err := f.Stat(); err != nil || !os.SameFile(fi, fi2) {
		return nil, fmt.Errorf("%s changed while it was being read", t.Path)
	}
	b, err := io.ReadAll(io.LimitReader(f, maxTokenFile+1))
	if err != nil {
		return nil, err
	}
	var file tokenFile
	if err := json.Unmarshal(b, &file); err != nil {
		return nil, fmt.Errorf("%s: %v", t.Path, err)
	}
	for _, c := range file.Tokens {
		if !tokenIDRe.MatchString(c.ID) || (c.Role != RoleAdmin && c.Role != RoleViewer) || c.Hash == "" {
			return nil, fmt.Errorf("%s: a token entry is damaged", t.Path)
		}
	}
	sort.SliceStable(file.Tokens, func(i, j int) bool { return file.Tokens[i].Created.Before(file.Tokens[j].Created) })
	return file.Tokens, nil
}

func randomString(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err) // no randomness: nothing safe can be done
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

var dummyTokenHash = secretHash(strings.Repeat("x", tokenSecretLen))

func secretHash(secret string) string {
	h := sha256.Sum256([]byte(secret))
	return base64.RawURLEncoding.EncodeToString(h[:])
}

// Create makes a token and returns it in full: the only time its secret exists outside the caller's hands.
func (t Tokens) Create(label, role string, expires *time.Time, allow []string, now time.Time) (full string, rec APIToken, err error) {
	if !ValidTokenLabel(label) {
		return "", APIToken{}, errors.New("the label must be 1 to 64 characters without control characters")
	}
	if role != RoleAdmin && role != RoleViewer {
		return "", APIToken{}, fmt.Errorf("the role must be %q or %q", RoleAdmin, RoleViewer)
	}
	if expires != nil && !expires.After(now) {
		return "", APIToken{}, errors.New("the expiry is already past")
	}
	if len(allow) > 16 {
		return "", APIToken{}, errors.New("at most 16 --allow ranges")
	}
	var norm []string
	for _, a := range allow {
		p, err := netip.ParsePrefix(strings.TrimSpace(a))
		if err != nil {
			ip, err2 := netip.ParseAddr(strings.TrimSpace(a))
			if err2 != nil {
				return "", APIToken{}, fmt.Errorf("%q is not an address or a CIDR range", a)
			}
			p = netip.PrefixFrom(ip, ip.BitLen())
		}
		norm = append(norm, p.Masked().String())
	}
	err = t.update(func(list []APIToken) ([]APIToken, error) {
		if len(list) >= maxTokens {
			return nil, fmt.Errorf("there are already %d tokens; revoke some first", maxTokens)
		}
		id, secret := randomString(16), randomString(32)
		for id[0] == '-' || id[0] == '_' { // an id that starts like a flag is awkward on a command line
			id = randomString(16)
		}
		full = tokenPrefix + id + "." + secret
		rec = APIToken{ID: id, Label: label, Role: role, Hash: secretHash(secret), Created: now.UTC(), Allow: norm}
		if expires != nil {
			e := expires.UTC()
			rec.Expires = &e
		}
		return append(list, rec), nil
	})
	if err != nil {
		return "", APIToken{}, err
	}
	return full, rec, nil
}

// ErrNoToken means there is no token with that id.
var ErrNoToken = errors.New("there is no such token")

// Revoke removes a token. Revoking one that is not there is ErrNoToken (the command treats that as done).
func (t Tokens) Revoke(id string) error {
	return t.update(func(list []APIToken) ([]APIToken, error) {
		for i := range list {
			if list[i].ID == id {
				return append(list[:i], list[i+1:]...), nil
			}
		}
		return nil, ErrNoToken
	})
}

// parseToken splits a presented token into its id and secret.
func parseToken(s string) (id, secret string, ok bool) {
	if !strings.HasPrefix(s, tokenPrefix) {
		return "", "", false
	}
	rest := s[len(tokenPrefix):]
	if len(rest) != tokenIDLen+1+tokenSecretLen || rest[tokenIDLen] != '.' {
		return "", "", false
	}
	id, secret = rest[:tokenIDLen], rest[tokenIDLen+1:]
	return id, secret, tokenIDRe.MatchString(id) && tokenSecretR.MatchString(secret)
}

// tokenCheck is why a presented token was not accepted.
type tokenCheck int

const (
	tokenOK tokenCheck = iota
	tokenBad
	tokenExpired
	tokenSource
	tokenStore // the file is unreadable or unsafe
)

// verify checks a presented token against the file. now is the effective time (see Server.effectiveNow).
func (t Tokens) verify(presented string, ip netip.Addr, now time.Time) (APIToken, tokenCheck) {
	id, secret, ok := parseToken(presented)
	list, err := t.List()
	if err != nil {
		return APIToken{}, tokenStore
	}
	var found *APIToken
	for i := range list {
		if ok && list[i].ID == id {
			found = &list[i]
		}
	}
	// The same work whether the id exists or not.
	want := dummyTokenHash // an unknown id costs the same comparison
	if found != nil {
		want = found.Hash
	}
	got := secretHash(secret)
	match := subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
	if found == nil || !match {
		return APIToken{}, tokenBad
	}
	if found.Expires != nil && !now.Before(*found.Expires) {
		return *found, tokenExpired
	}
	if len(found.Allow) > 0 {
		allowed := false
		for _, a := range found.Allow {
			if p, err := netip.ParsePrefix(a); err == nil && p.Contains(ip.Unmap()) {
				allowed = true
			}
		}
		if !allowed {
			return *found, tokenSource
		}
	}
	return *found, tokenOK
}

// update applies change to the list under a lock file (so two commands at once do not lose each other's change) and
// replaces the file atomically, private to its owner.
func (t Tokens) update(change func([]APIToken) ([]APIToken, error)) error {
	if err := os.MkdirAll(filepath.Dir(t.Path), 0o755); err != nil {
		return err
	}
	unlock, err := lockFile(t.Path + ".lock")
	if err != nil {
		return err
	}
	defer unlock()
	list, err := t.List()
	if err != nil {
		return err
	}
	list, err = change(list)
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(tokenFile{Tokens: list}, "", "  ")
	if err != nil {
		return err
	}
	if len(data)+1 > maxTokenFile {
		return errors.New("the tokens file would become too large; revoke some tokens")
	}
	tmp, err := os.CreateTemp(filepath.Dir(t.Path), ".admin-tokens-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil && !errors.Is(err, os.ErrInvalid) {
		tmp.Close()
		return err
	}
	if err := protectFile(tmp.Name()); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	// On Windows a request reading the file at this moment can make the rename fail for a few milliseconds.
	var rerr error
	for i := 0; i < 40; i++ {
		if rerr = os.Rename(tmp.Name(), t.Path); rerr == nil {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return rerr
}

// lockFile takes an exclusive lock by creating a file; a lock older than ten minutes is taken over (its owner died).
func lockFile(path string) (func(), error) {
	deadline := time.Now().Add(30 * time.Second)
	for {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			f.Close()
			return func() { os.Remove(path) }, nil
		}
		// On Windows a lock file that is being deleted answers "access denied" for a moment.
		if !errors.Is(err, os.ErrExist) && !errors.Is(err, os.ErrPermission) {
			return nil, err
		}
		if fi, err := os.Stat(path); err == nil && time.Since(fi.ModTime()) > 10*time.Minute {
			if os.Remove(path) == nil {
				continue
			}
		}
		if time.Now().After(deadline) {
			return nil, errors.New("another lotus command is changing the tokens file; try again")
		}
		time.Sleep(50 * time.Millisecond)
	}
}
