package admin

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// A self-signed certificate for the web admin. The admin must not speak plain HTTP on an address other computers can
// reach (the password would cross the network in clear), and a new install has no domain name to get a certificate
// for, so LOTUS makes its own: ECDSA P-256, valid for one year, for localhost, the loopback addresses, the host name
// and the addresses of this computer's network interfaces, plus any address the owner names (a public NAT address
// that is not on an interface). A browser warns about it, as it must: the owner checks the fingerprint that setup
// prints, or replaces the pair with a real certificate on the Settings page.

// CertValidity is how long a generated certificate lasts.
const CertValidity = 365 * 24 * time.Hour

// CertFiles are the two files of a certificate and the numbers the owner can check.
type CertFiles struct {
	Cert, Key   string
	Fingerprint string // SHA-256 of the certificate, as 32 upper-case hex pairs separated by colons
	NotAfter    time.Time
	Names       []string // the DNS names and IP addresses in it
}

// CertOptions say what a generated certificate is for.
type CertOptions struct {
	ExtraIPs   []net.IP         // addresses to add (a public NAT address)
	ExtraNames []string         // host names to add (the admin's configured DNS name)
	Hostname   func() string    // tests replace it; default os.Hostname
	Addrs      func() []net.IP  // tests replace it; default the interface addresses
	Now        func() time.Time // tests replace it
}

// GenerateCert writes admin.crt and admin.key into dir (created, owner only) and returns what it made. Existing
// files are replaced only when replace is true; otherwise a pair that is already there is read and returned, so a
// repeated setup keeps the certificate (and its fingerprint) the owner has already trusted.
func GenerateCert(dir string, replace bool, opt CertOptions) (CertFiles, error) {
	certPath, keyPath := filepath.Join(dir, "admin.crt"), filepath.Join(dir, "admin.key")
	if !replace {
		if cf, err := ReadCert(certPath, keyPath); err == nil {
			return cf, nil
		}
	}
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if opt.Hostname == nil {
		opt.Hostname = func() string { h, _ := os.Hostname(); return h }
	}
	if opt.Addrs == nil {
		opt.Addrs = interfaceIPs
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return CertFiles{}, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 126))
	if err != nil {
		return CertFiles{}, err
	}
	dns, ips := certNames(opt.Hostname(), opt.Addrs(), opt.ExtraIPs)
	for _, n := range opt.ExtraNames {
		n = strings.ToLower(strings.TrimSpace(n))
		if validDNSName(n) && !containsString(dns, n) {
			dns = append(dns, n)
		}
	}
	now := opt.Now()
	tpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "LOTUS web admin", Organization: []string{"LOTUS"}},
		NotBefore:             now.Add(-10 * time.Minute), // a little clock skew
		NotAfter:              now.Add(CertValidity),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              dns,
		IPAddresses:           ips,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		return CertFiles{}, err
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return CertFiles{}, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return CertFiles{}, err
	}
	// The key is written first and with its final mode, so it is never readable by others, not even for a moment;
	// the certificate follows. Both through a temporary name, so a crash leaves no half pair behind.
	oldKey, hadOldKey := os.ReadFile(keyPath) // kept, to put the old pair back when the new one cannot be completed
	if err := writeFileAtomic(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		return CertFiles{}, err
	}
	if err := writeFileAtomic(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
		if hadOldKey == nil {
			_ = writeFileAtomic(keyPath, oldKey, 0o600) // the old certificate is still there: the old pair works again
		} else {
			_ = os.Remove(keyPath)
		}
		return CertFiles{}, err
	}
	return ReadCert(certPath, keyPath)
}

// ReadCert loads a certificate pair, checks that the two match and that the certificate is valid now, and returns
// what the owner can check. It is the same load the admin listener does at start, so a pair that passes here starts.
func ReadCert(certPath, keyPath string) (CertFiles, error) {
	pair, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		return CertFiles{}, err
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return CertFiles{}, err
	}
	now := time.Now()
	if now.Before(leaf.NotBefore) || now.After(leaf.NotAfter) {
		return CertFiles{}, fmt.Errorf("the certificate is not valid now (valid %s to %s)", leaf.NotBefore.Format(time.DateOnly), leaf.NotAfter.Format(time.DateOnly))
	}
	sum := sha256.Sum256(leaf.Raw)
	names := append([]string(nil), leaf.DNSNames...)
	for _, ip := range leaf.IPAddresses {
		names = append(names, ip.String())
	}
	return CertFiles{Cert: certPath, Key: keyPath, Fingerprint: formatFingerprint(sum[:]), NotAfter: leaf.NotAfter, Names: names}, nil
}

// CertNames reads the DNS names and IP addresses of a certificate file without checking that it is valid now or that it
// has a key: an expired certificate still tells which names it had, and a new one made to replace it keeps them.
func CertNames(certPath string) []string {
	raw, err := os.ReadFile(certPath)
	if err != nil {
		return nil
	}
	block, _ := pem.Decode(raw)
	if block == nil || block.Type != "CERTIFICATE" {
		return nil
	}
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil
	}
	names := append([]string(nil), leaf.DNSNames...)
	for _, ip := range leaf.IPAddresses {
		names = append(names, ip.String())
	}
	return names
}

func formatFingerprint(sum []byte) string {
	h := strings.ToUpper(hex.EncodeToString(sum))
	parts := make([]string, 0, len(sum))
	for i := 0; i+2 <= len(h); i += 2 {
		parts = append(parts, h[i:i+2])
	}
	return strings.Join(parts, ":")
}

// certNames makes the certificate's names: localhost and the loopback addresses always, the host name when it is a
// usable DNS name, the interface addresses (global and private, not link-local), and the extra ones. Sorted and
// without duplicates, so the same computer gives the same certificate names.
func certNames(hostname string, addrs, extra []net.IP) (dns []string, ips []net.IP) {
	seenDNS := map[string]bool{"localhost": true}
	dns = []string{"localhost"}
	if h := strings.ToLower(strings.TrimSpace(hostname)); validDNSName(h) && !seenDNS[h] {
		seenDNS[h] = true
		dns = append(dns, h)
	}
	seenIP := map[string]bool{}
	add := func(ip net.IP) {
		if ip == nil {
			return
		}
		if ip4 := ip.To4(); ip4 != nil {
			ip = ip4
		}
		if ip.IsUnspecified() || ip.IsMulticast() || ip.IsLinkLocalUnicast() {
			return
		}
		if k := ip.String(); !seenIP[k] {
			seenIP[k] = true
			ips = append(ips, ip)
		}
	}
	add(net.IPv4(127, 0, 0, 1))
	add(net.IPv6loopback)
	for _, ip := range addrs {
		add(ip)
	}
	for _, ip := range extra {
		add(ip)
	}
	sort.Strings(dns[1:])
	sort.Slice(ips, func(i, j int) bool { return ips[i].String() < ips[j].String() })
	return dns, ips
}

func containsString(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// Covers reports whether the certificate files already name every one of the given IP addresses and host names.
func (c CertFiles) Covers(ips []net.IP, names []string) bool {
	have := map[string]bool{}
	for _, n := range c.Names {
		have[strings.ToLower(n)] = true
	}
	for _, ip := range ips {
		if ip4 := ip.To4(); ip4 != nil {
			ip = ip4
		}
		if !have[ip.String()] {
			return false
		}
	}
	for _, n := range names {
		if !have[strings.ToLower(strings.TrimSpace(n))] {
			return false
		}
	}
	return true
}

// validDNSName accepts a plain host name (letters, digits, dots and dashes, labels up to 63 characters).
func validDNSName(h string) bool {
	if h == "" || len(h) > 253 || strings.HasPrefix(h, ".") || strings.HasSuffix(h, "-") {
		return false
	}
	for _, label := range strings.Split(h, ".") {
		if label == "" || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return false
		}
		for _, r := range label {
			if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
				return false
			}
		}
	}
	return true
}

// interfaceIPs are the addresses of this computer's network interfaces.
func interfaceIPs() []net.IP {
	var out []net.IP
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok {
			out = append(out, n.IP)
		}
	}
	return out
}

// ProtectFile makes a file private to the account that runs LOTUS (on Windows: SYSTEM, Administrators and that
// account only). `lotus setup` uses it on the accounts file it puts back, so that a restore never widens access.
func ProtectFile(path string) error { return protectFile(path) }

// writeFileAtomic writes data to a temporary file next to path with the given mode, then renames it into place.
func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			tmp.Close()
			_ = os.Remove(name)
		}
	}()
	if err := tmp.Chmod(mode); err != nil && !errors.Is(err, os.ErrInvalid) { // Windows has no such modes
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, path); err != nil {
		return err
	}
	ok = true
	return nil
}
