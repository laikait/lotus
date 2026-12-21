package server

import (
	"bytes"
	"crypto/sha256"
	"crypto/x509"
	"errors"
	"io"
	"net/http"
	"sync"
	"time"

	"golang.org/x/crypto/ocsp"
)

const (
	ocspTimeout    = 3 * time.Second
	ocspMaxReply   = 1 << 20
	ocspMaxActive  = 8
	ocspMaxAge     = time.Hour        // an answer is never reused longer than this
	ocspNoNext     = 10 * time.Minute // for an answer without nextUpdate
	ocspFailureTTL = 30 * time.Second // a failure is remembered this long, so a dead responder is not hammered
	ocspSkew       = 5 * time.Minute
	maxOCSPCache   = 4096
)

// ocspResult is the outcome for one certificate: revoked, good, or no usable answer (neither).
type ocspResult struct {
	revoked, good bool
	until         time.Time
}

type ocspCall struct {
	done chan struct{}
	res  ocspResult
}

// ocspChecker asks the OCSP responder named in a client certificate. soft lets a certificate in when no answer
// can be had; hard refuses it.
type ocspChecker struct {
	hard   bool
	client *http.Client
	sem    chan struct{}

	mu     sync.Mutex
	cache  map[[32]byte]ocspResult
	flight map[[32]byte]*ocspCall
}

func newOCSPChecker(mode string) *ocspChecker {
	return &ocspChecker{
		hard: mode == "hard",
		client: &http.Client{
			Timeout:       ocspTimeout,
			Transport:     &http.Transport{Proxy: nil, DisableKeepAlives: true},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		sem:    make(chan struct{}, ocspMaxActive),
		cache:  map[[32]byte]ocspResult{},
		flight: map[[32]byte]*ocspCall{},
	}
}

// check returns the time until which the answer may be reused (zero: no bound), or a refusal.
func (o *ocspChecker) check(leaf, issuer *x509.Certificate, now time.Time) (time.Time, *clientAuthError) {
	h := sha256.New()
	h.Write(leaf.Raw)
	h.Write(issuer.Raw)
	var key [32]byte
	h.Sum(key[:0])

	res := o.lookup(key, leaf, issuer, now)
	switch {
	case res.revoked:
		return time.Time{}, &clientAuthError{"revoked"}
	case res.good:
		return res.until, nil
	case o.hard:
		return time.Time{}, &clientAuthError{"ocsp_unavailable"}
	}
	return res.until, nil
}

// lookup returns the cached answer, or asks (one request at a time per certificate; the others wait for it).
func (o *ocspChecker) lookup(key [32]byte, leaf, issuer *x509.Certificate, now time.Time) ocspResult {
	o.mu.Lock()
	if res, ok := o.cache[key]; ok && now.Before(res.until) {
		o.mu.Unlock()
		return res
	}
	if call, busy := o.flight[key]; busy {
		o.mu.Unlock()
		<-call.done
		return call.res
	}
	call := &ocspCall{done: make(chan struct{})}
	o.flight[key] = call
	o.mu.Unlock()

	res := o.ask(leaf, issuer, now)

	o.mu.Lock()
	if len(o.cache) >= maxOCSPCache {
		clear(o.cache)
	}
	o.cache[key] = res
	delete(o.flight, key)
	call.res = res
	o.mu.Unlock()
	close(call.done)
	return res
}

// ask makes one request. Any failure is an answer that is neither good nor revoked.
func (o *ocspChecker) ask(leaf, issuer *x509.Certificate, now time.Time) ocspResult {
	fail := ocspResult{until: now.Add(ocspFailureTTL)}
	var url string
	for _, u := range leaf.OCSPServer {
		if len(u) > 8 && (u[:7] == "http://" || u[:8] == "https://") {
			url = u
			break
		}
	}
	if url == "" {
		return fail
	}
	select {
	case o.sem <- struct{}{}:
		defer func() { <-o.sem }()
	default:
		return ocspResult{until: now.Add(time.Second)} // busy: not remembered for long
	}
	body, err := ocsp.CreateRequest(leaf, issuer, nil)
	if err != nil {
		return fail
	}
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return fail
	}
	req.Header.Set("Content-Type", "application/ocsp-request")
	req.Header.Set("Accept", "application/ocsp-response")
	resp, err := o.client.Do(req)
	if err != nil {
		return fail
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fail
	}
	der, err := io.ReadAll(io.LimitReader(resp.Body, ocspMaxReply+1))
	if err != nil || len(der) > ocspMaxReply {
		return fail
	}
	r, err := parseOCSP(der, leaf, issuer, now)
	if err != nil {
		return fail
	}
	until := now.Add(ocspMaxAge)
	if r.NextUpdate.IsZero() {
		until = now.Add(ocspNoNext)
	} else if r.NextUpdate.Before(until) {
		until = r.NextUpdate
	}
	switch r.Status {
	case ocsp.Revoked:
		return ocspResult{revoked: true, until: until}
	case ocsp.Good:
		return ocspResult{good: true, until: until}
	}
	return fail
}

// parseOCSP checks the signature (the issuer's, or a responder certificate the issuer signed) and the dates.
func parseOCSP(der []byte, leaf, issuer *x509.Certificate, now time.Time) (*ocsp.Response, error) {
	r, err := ocsp.ParseResponseForCert(der, leaf, issuer)
	if err != nil {
		return nil, err
	}
	if r.ThisUpdate.After(now.Add(ocspSkew)) || (!r.NextUpdate.IsZero() && !now.Before(r.NextUpdate)) {
		return nil, errors.New("ocsp answer not current")
	}
	return r, nil
}
