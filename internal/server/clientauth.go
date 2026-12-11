package server

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/laikait/lotus/internal/audit"
	"github.com/laikait/lotus/internal/config/model"
)

// Mutual TLS: a site can ask https clients for a certificate (docs/architecture/mtls.md).
//
// The decision is made twice, by the same function. When the connection opens,
// the handshake refuses a client the site's policy does not accept (a missing
// certificate for `required`, a wrong one for both modes). Then every request
// is checked again against the policy of the configuration it uses, so a
// connection kept open (or an HTTP/2 connection reused for another host) can
// never carry more trust than the current configuration gives it: after a
// reload that tightened the policy or replaced the authority, the request is
// answered 421 and the client opens a new connection.

const (
	maxClientCAFile    = 1 << 20 // bytes of one authority file
	maxClientCAs       = 256     // certificates of one site's trust bundle
	maxClientChainCert = 12      // certificates a client may send: its own, up to 10 intermediates, and a root
	// verifyCacheTTL is how long a successful verification is reused (also bounded by the certificates' expiry).
	// A reload builds new policies, so it starts the cache over.
	verifyCacheTTL = 10 * time.Second
	maxVerifyCache = 1024
	// maxCAHint is the most bytes of authority names sent to a client as a hint of which certificates to offer.
	// The list has a 16-bit length in the protocol; a bigger bundle is used for verification all the same.
	maxCAHint = 16 << 10
)

// clientAuthPolicy is a site's compiled client certificate policy.
type clientAuthPolicy struct {
	mode  string
	pool  *x509.CertPool      // the authorities (CA certificates only)
	pins  map[[32]byte]bool   // listed certificates that are not CAs: trusted as themselves, never as signers
	depth int                 // intermediates allowed; -1 for no limit
	fps   map[string]struct{} // allowed SHA-256 fingerprints; nil for any
	hint  bool                // the authority names are short enough to send as a hint

	mu   sync.Mutex
	seen map[[32]byte]verifiedChain // successful verifications, by the certificates presented
}

type verifiedChain struct {
	id          *clientIdentity
	from, until time.Time // wall clock: the reuse is valid from the check until a deadline
}

// clientIdentity is who a verified client is. The values come from the
// certificate the authority signed, never from the request.
type clientIdentity struct {
	subject, issuer, serial, fingerprint string
}

// clientAuthError is a refusal. reason is a fixed code that is safe to log.
type clientAuthError struct{ reason string }

func (e *clientAuthError) Error() string { return "client certificate refused: " + e.reason }

func clientAuthReason(err error) string {
	if e, ok := err.(*clientAuthError); ok {
		return e.reason
	}
	return "error"
}

// newClientAuthPolicy loads the trust bundle of a site. A file that is not
// readable, is too big or holds no certificate is an error: a policy that
// trusts nobody must not start as if it worked.
func newClientAuthPolicy(ca *model.ClientAuth) (*clientAuthPolicy, error) {
	p := &clientAuthPolicy{mode: ca.Mode, pool: x509.NewCertPool(), pins: map[[32]byte]bool{}, depth: ca.VerifyDepth, seen: map[[32]byte]verifiedChain{}}
	total, names, allCA := 0, 0, true
	for _, name := range ca.CAFiles {
		f, err := os.Open(name)
		if err != nil {
			return nil, fmt.Errorf("client_ca: %w", err)
		}
		data, err := io.ReadAll(io.LimitReader(f, maxClientCAFile+1))
		f.Close()
		if err != nil {
			return nil, fmt.Errorf("client_ca %s: %w", name, err)
		}
		if len(data) > maxClientCAFile {
			return nil, fmt.Errorf("client_ca %s: the file is larger than %d bytes", name, maxClientCAFile)
		}
		n := 0
		for {
			var block *pem.Block
			block, data = pem.Decode(data)
			if block == nil {
				break
			}
			if block.Type != "CERTIFICATE" {
				continue
			}
			cert, err := x509.ParseCertificate(block.Bytes)
			if err != nil {
				return nil, fmt.Errorf("client_ca %s: a certificate in it can't be read: %w", name, err)
			}
			if cert.IsCA {
				p.pool.AddCert(cert)
			} else {
				p.pins[sha256.Sum256(cert.Raw)] = true
			}
			names += len(cert.RawSubject) + 2
			allCA = allCA && cert.IsCA
			n++
		}
		if n == 0 {
			return nil, fmt.Errorf("client_ca %s: no PEM certificate found in the file", name)
		}
		if total += n; total > maxClientCAs {
			return nil, fmt.Errorf("client_ca: more than %d certificates", maxClientCAs)
		}
	}
	// A listed certificate that is not a CA (pinned) would be advertised as if its subject were an issuer, which a
	// client takes to mean it has nothing to offer: no hint then.
	p.hint = allCA && names <= maxCAHint
	if len(ca.Fingerprints) > 0 {
		p.fps = make(map[string]struct{}, len(ca.Fingerprints))
		for _, fp := range ca.Fingerprints {
			p.fps[fp] = struct{}{}
		}
	}
	return p, nil
}

// verify decides about the certificates a connection presented. It returns the
// client's identity, or (nil, nil) for an anonymous client of an optional
// site, or a *clientAuthError. It does its own chain verification, for every
// call, with the policy's authorities and the time now: it never relies on
// what the handshake of the connection concluded.
func (p *clientAuthPolicy) verify(cs *tls.ConnectionState, now time.Time) (*clientIdentity, error) {
	if len(cs.PeerCertificates) == 0 {
		if p.mode == model.ClientAuthRequired {
			return nil, &clientAuthError{"no_certificate"}
		}
		return nil, nil
	}
	if len(cs.PeerCertificates) > maxClientChainCert {
		return nil, &clientAuthError{"untrusted"}
	}
	h := sha256.New()
	for _, c := range cs.PeerCertificates {
		fmt.Fprintf(h, "%d:", len(c.Raw))
		h.Write(c.Raw)
	}
	var key [32]byte
	h.Sum(key[:0])
	p.mu.Lock()
	hit, ok := p.seen[key]
	p.mu.Unlock()
	if ok && !now.Before(hit.from) && now.Before(hit.until) { // a clock set back is a miss
		return hit.id, nil
	}
	leaf := cs.PeerCertificates[0]
	if hasKeyUsage(leaf) && leaf.KeyUsage&x509.KeyUsageDigitalSignature == 0 {
		return nil, &clientAuthError{"untrusted"} // the key could not sign the handshake
	}
	var chains [][]*x509.Certificate
	if p.pins[sha256.Sum256(leaf.Raw)] {
		// A pinned certificate is trusted as itself (it is not in the pool, so it can't vouch for another one).
		if now.Before(leaf.NotBefore) || now.After(leaf.NotAfter) || !allowsClientAuth(leaf) || len(leaf.UnhandledCriticalExtensions) > 0 {
			return nil, &clientAuthError{"untrusted"}
		}
		chains = [][]*x509.Certificate{{leaf}}
	} else {
		inter := x509.NewCertPool()
		for _, c := range cs.PeerCertificates[1:] {
			inter.AddCert(c)
		}
		var err error
		chains, err = leaf.Verify(x509.VerifyOptions{
			Roots: p.pool, Intermediates: inter, CurrentTime: now,
			KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		})
		if err != nil {
			return nil, &clientAuthError{"untrusted"}
		}
	}
	// The chains that satisfy the depth rule; the client is accepted for as long as the best of them is valid.
	var best time.Time
	for _, chain := range chains {
		if p.depth >= 0 && len(chain)-2 > p.depth { // the leaf and the authority are not intermediates
			continue
		}
		end := chain[0].NotAfter
		for _, c := range chain {
			if c.NotAfter.Before(end) {
				end = c.NotAfter
			}
		}
		if end.After(best) {
			best = end
		}
	}
	if best.IsZero() {
		return nil, &clientAuthError{"depth"}
	}
	sum := sha256.Sum256(leaf.Raw)
	fp := hex.EncodeToString(sum[:])
	if p.fps != nil {
		if _, ok := p.fps[fp]; !ok {
			return nil, &clientAuthError{"fingerprint"}
		}
	}
	id := &clientIdentity{
		subject: dnString(leaf.RawSubject, leaf.Subject), issuer: dnString(leaf.RawIssuer, leaf.Issuer),
		serial: strings.ToUpper(leaf.SerialNumber.Text(16)), fingerprint: fp,
	}
	from := now.Round(0) // wall clock only: a clock that jumps forward or back ends the reuse
	until := from.Add(verifyCacheTTL)
	if best.Before(until) {
		until = best
	}
	p.mu.Lock()
	if len(p.seen) >= maxVerifyCache {
		clear(p.seen)
	}
	p.seen[key] = verifiedChain{id: id, from: from, until: until}
	p.mu.Unlock()
	return id, nil
}

// dnString writes a distinguished name in the RFC 2253 form, keeping the grouping of attributes into one
// relative name ("CN=a+OU=b") that crypto/x509's parsed Name loses.
func dnString(raw []byte, fallback pkix.Name) string {
	var seq pkix.RDNSequence
	if rest, err := asn1.Unmarshal(raw, &seq); err == nil && len(rest) == 0 {
		return printable(seq.String())
	}
	return printable(fallback.String())
}

// printable replaces control characters (a NUL in a name, say) so that the value is safe in a FastCGI parameter.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return '?'
		}
		return r
	}, s)
}

// allowsClientAuth says whether the certificate may be used to authenticate a client (no extended key usage at all
// means any).
func allowsClientAuth(c *x509.Certificate) bool {
	if len(c.ExtKeyUsage) == 0 && len(c.UnknownExtKeyUsage) == 0 {
		return true
	}
	for _, u := range c.ExtKeyUsage {
		if u == x509.ExtKeyUsageClientAuth || u == x509.ExtKeyUsageAny {
			return true
		}
	}
	return false
}

// hasKeyUsage says whether the certificate has a key usage extension at all (crypto/x509 reports an empty one
// as 0, the same as none).
func hasKeyUsage(c *x509.Certificate) bool {
	for _, e := range c.Extensions {
		if e.Id.Equal(asn1.ObjectIdentifier{2, 5, 29, 15}) {
			return true
		}
	}
	return false
}

// handshakeConfig is the TLS configuration of one connection to a protected
// site. Certificates are requested but not verified by crypto/tls; verify does
// that (one code path, one set of reasons for the audit log). Session tickets
// are off: every connection shows its certificate.
func (p *clientAuthPolicy) handshakeConfig(minVersion uint16, nextProtos []string,
	getCert func(*tls.ClientHelloInfo) (*tls.Certificate, error),
	refused func(reason string)) *tls.Config {
	cfg := &tls.Config{
		MinVersion:             minVersion,
		NextProtos:             nextProtos,
		GetCertificate:         getCert,
		ClientAuth:             tls.RequestClientCert,
		SessionTicketsDisabled: true,
		VerifyConnection: func(cs tls.ConnectionState) error {
			if _, err := p.verify(&cs, time.Now()); err != nil {
				refused(clientAuthReason(err))
				return err
			}
			return nil
		},
	}
	if p.hint {
		cfg.ClientCAs = p.pool // sent as a hint, so a browser offers only fitting certificates
	}
	return cfg
}

type clientAuthKey struct{}

// clientAuthResult is what the per-request check concluded; it rides in the
// request's context to the code that builds the PHP environment.
type clientAuthResult struct{ id *clientIdentity } // id is nil for an anonymous client

// clientAuthOf returns the result for a request of a site with client_auth
// (ok is false for any other site).
func clientAuthOf(r *http.Request) (id *clientIdentity, ok bool) {
	res, ok := r.Context().Value(clientAuthKey{}).(clientAuthResult)
	return res.id, ok
}

// admitClientAuth is the per-request check for a site with client_auth. It
// returns the request to serve (carrying the identity) or false after having
// answered 421: the connection's handshake does not satisfy this site's
// current policy, or was made for another site.
func (h *listenerHandler) admitClientAuth(w http.ResponseWriter, r *http.Request, site *siteRuntime,
	handshakeSite *siteRuntime, client netip.Addr) (*http.Request, bool) {
	refuse := func(reason string) (*http.Request, bool) {
		site.stats.clientAuth[clientAuthRefused].Add(1)
		h.srv.audit.Record(audit.Record{Event: "http.client_auth_misdirected", Channel: audit.ChannelHTTP,
			SourceIP: audit.IP(client), Site: site.site.Name, Listener: h.listener, Outcome: audit.Denied,
			Reason: reason, Status: http.StatusMisdirectedRequest})
		httpError(w, r, "misdirected request", http.StatusMisdirectedRequest)
		return nil, false
	}
	if r.TLS == nil {
		return refuse("no_tls")
	}
	if r.ProtoMajor == 3 {
		// A QUIC connection that outlived a reload: HTTP/3 does not check client certificates.
		return refuse("http3")
	}
	if handshakeSite != site {
		return refuse("site_mismatch")
	}
	id, err := site.clientAuth.verify(r.TLS, time.Now())
	if err != nil {
		return refuse(clientAuthReason(err))
	}
	if id == nil {
		site.stats.clientAuth[clientAuthAnonymous].Add(1)
	} else {
		site.stats.clientAuth[clientAuthVerified].Add(1)
	}
	return r.WithContext(context.WithValue(r.Context(), clientAuthKey{}, clientAuthResult{id})), true
}

// stripClientCertHeaders removes request headers that look like the identity
// headers a proxy or a backend might trust (X-SSL-Client-*, SSL-Client-*,
// with - or _ and any case), on a site that uses client certificates: a client
// must not be able to name itself.
func stripClientCertHeaders(h http.Header) {
	for name := range h {
		n := strings.ToLower(strings.ReplaceAll(name, "_", "-"))
		if strings.HasPrefix(n, "x-ssl-client-") || strings.HasPrefix(n, "ssl-client-") {
			delete(h, name)
		}
	}
}

// clientAuthRefusedAudit records a handshake the policy refused.
func clientAuthRefusedAudit(a *audit.Log, listener, site string, remote string, reason string) {
	var ip string
	if ap, err := netip.ParseAddrPort(remote); err == nil {
		ip = audit.IP(ap.Addr())
	}
	a.Record(audit.Record{Event: "tls.client_auth_denied", Channel: audit.ChannelHTTP, SourceIP: ip,
		Site: site, Listener: listener, Outcome: audit.Denied, Reason: reason})
}
