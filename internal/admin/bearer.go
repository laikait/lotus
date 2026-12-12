package admin

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/laikait/lotus/internal/audit"
)

// bearerRoutes are the routes an API token may use: reading the state, and the three actions a deployment script
// needs. Everything else (sign-in, accounts, tokens, logs, raw configuration, settings) stays for browser sessions.
var bearerRoutes = map[string]bool{
	"GET /v1/status":       true,
	"GET /v1/health":       true,
	"GET /v1/sites":        true,
	"GET /v1/certs":        true,
	"GET /v1/cache":        true,
	"POST /v1/reload":      true,
	"POST /v1/cache/purge": true,
	"POST /v1/certs/renew": true,
}

// effectiveNow is the time used to judge a token's expiry: the clock, but never earlier than a time already seen,
// so setting the clock back while the server runs cannot make an expired token work again.
func (s *Server) effectiveNow() time.Time {
	now := s.opts.Now().Round(0) // wall clock only: a monotonic reading would hide a clock set back
	s.mu.Lock()
	defer s.mu.Unlock()
	if now.Before(s.lastNow) {
		return s.lastNow
	}
	s.lastNow = now
	return now
}

// bearer authenticates a request that carries an Authorization header. It writes the refusal and returns nil when the
// token is not good; otherwise it returns a session for the token's account (no cookie, no CSRF token: a browser does
// not add this header by itself, so a page on another site cannot make it).
func (s *Server) bearer(w http.ResponseWriter, r *http.Request) *session {
	refuse := func(status int, reason, msg string) *session {
		s.opts.Audit.Record(audit.Record{Event: "admin.token_denied", Channel: audit.ChannelAdmin, SourceIP: auditIP(r),
			Outcome: audit.Denied, Reason: reason, Target: routeOf(r)})
		writeError(w, status, msg)
		return nil
	}
	if !bearerRoutes[r.Pattern] {
		return refuse(http.StatusForbidden, "route", "API tokens are not accepted on this route")
	}
	if r.TLS == nil {
		return refuse(http.StatusForbidden, "plain_http", "API tokens are accepted over HTTPS only")
	}
	vals := r.Header.Values("Authorization")
	if len(vals) != 1 || len(r.Header.Values("Cookie")) > 0 {
		return refuse(http.StatusBadRequest, "mixed_credentials", "send exactly one Authorization header and no cookie")
	}
	scheme, presented, ok := strings.Cut(vals[0], " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return refuse(http.StatusUnauthorized, "scheme", "invalid or expired token")
	}
	ip, ok := clientIP(r)
	if !ok {
		return refuse(http.StatusForbidden, "address", "forbidden")
	}
	key := ip.String()
	if !s.admitIn(s.tokFails, key) {
		w.Header().Set("Retry-After", strconv.Itoa(int(failureWindow/time.Second)))
		s.log.Warn("token refused: too many failures", "ip", ip.String())
		writeError(w, http.StatusTooManyRequests, "too many failed attempts; try again later")
		return nil
	}
	wrong := false
	defer func() {
		if s.releaseIn(s.tokFails, key, wrong, false) {
			s.opts.Audit.Record(audit.Record{Event: "admin.token_lockout", Channel: audit.ChannelAdmin, SourceIP: auditIP(r),
				Outcome: audit.Denied, Reason: "too_many_failures"})
		}
	}()
	tok, res := s.opts.Tokens.verify(strings.TrimSpace(presented), ip, s.effectiveNow())
	switch res {
	case tokenOK:
	case tokenBad:
		wrong = true
		s.log.Warn("token rejected", "ip", ip.String())
		return refuse(http.StatusUnauthorized, "bad_token", "invalid or expired token")
	case tokenExpired:
		return refuse(http.StatusUnauthorized, "expired", "invalid or expired token")
	case tokenSource:
		return refuse(http.StatusForbidden, "source", "this token may not be used from this address")
	default:
		s.log.Error("the tokens file cannot be used; every token is refused", "file", s.opts.Tokens.Path)
		return refuse(http.StatusUnauthorized, "store", "invalid or expired token")
	}
	return &session{user: "token:" + tok.ID, role: tok.Role, viaToken: true}
}
