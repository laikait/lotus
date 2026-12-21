package admin

import (
	"net/http"
	"strings"

	"github.com/laikait/lotus/internal/audit"
)

// changeEvents names the audit event of every admin route that changes something, by its mux pattern. auth records
// one line for each request to them, with the account, the address and the outcome. A test checks that every
// POST, PUT and DELETE route is listed here or in notAudited.
var changeEvents = map[string]string{
	"POST /v1/logout":                         "admin.logout",
	"POST /v1/reload":                         "config.reload",
	"POST /v1/server/restart":                 "server.restart",
	"POST /v1/certs/renew":                    "cert.renew",
	"POST /v1/cache/purge":                    "cache.purge",
	"POST /v1/php-versions":                   "php.install",
	"POST /v1/php-versions/use":               "php.use",
	"POST /v1/php-repo":                       "php.repo_add",
	"DELETE /v1/php-versions/{version}":       "php.remove",
	"POST /v1/php-versions/{version}/ioncube": "php.ioncube_change",
	"PUT /v1/php-versions/{version}/ini":      "php.ini_update",
	"POST /v1/php-versions/{version}/pool":    "php.pool_create",
	"POST /v1/php/{name}/restart":             "php.pool_restart",
	"POST /v1/users":                          "account.add",
	"PUT /v1/users/{name}":                    "account.change",
	"DELETE /v1/users/{name}":                 "account.delete",
	"POST /v1/logs/reopen":                    "logs.reopen",
	"PUT /v1/config/file":                     "config.save",
	"PUT /v1/php-default":                     "php.default_set",
	"PUT /v1/php-pools/{name}":                "php.pool_save",
	"DELETE /v1/php-pools/{name}":             "php.pool_delete",
	"PUT /v1/settings/{group}":                "settings.save",
	"DELETE /v1/settings/{group}":             "settings.delete",
	"PUT /v1/listeners/{name}":                "listener.save",
	"DELETE /v1/listeners/{name}":             "listener.delete",
	"PUT /v1/upstreams/{name}":                "upstream.save",
	"DELETE /v1/upstreams/{name}":             "upstream.delete",
	"PUT /v1/cache-zones/{name}":              "cache.zone_save",
	"DELETE /v1/cache-zones/{name}":           "cache.zone_delete",
	"PUT /v1/https":                           "https.save",
	"DELETE /v1/https":                        "https.delete",
	"PUT /v1/panel-cert":                      "panel_cert.save",
	"DELETE /v1/panel-cert":                   "panel_cert.delete",
	"POST /v1/site-files":                     "site.add",
	"PUT /v1/site-files/{name}":               "site.update",
	"DELETE /v1/site-files/{name}":            "site.delete",
	"PUT /v1/site-files/{name}/certificate":   "site.certificate_install",
}

// notAudited are the POST routes that change nothing (or are recorded elsewhere).
var notAudited = map[string]bool{
	"POST /v1/login":           true, // recorded by login itself (success, failure, lock-out)
	"POST /v1/config/validate": true, // a check without side effects
}

// statusWriter remembers the status a handler sent.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(p)
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// changed records an admin change: who, from where, what, and how it ended (from the status the handler sent). The
// target is the name in the URL, recorded only when the change was accepted (a refused one may carry anything).
func (s *Server) changed(r *http.Request, sess *session, event string, status int) {
	rec := audit.Record{Event: event, Channel: audit.ChannelAdmin, Actor: sess.user, SourceIP: auditIP(r),
		Outcome: outcomeOf(status), Status: status}
	if status >= 200 && status < 300 {
		rec.Target = pathTarget(r)
	}
	s.record(sess.role, rec)
}

// record writes what an account did: an admin's actions in the operator part of the audit log (not rate limited),
// a viewer's (a sign-in, a sign-out) with the rate limit of what anybody can cause, so a viewer signing in and out in
// a loop can't use up the room kept for the changes admins make.
func (s *Server) record(role string, rec audit.Record) {
	if role == RoleAdmin {
		s.opts.Audit.Operator(rec)
		return
	}
	s.opts.Audit.Record(rec)
}

// denied records a request the admin refused for lack of a right. user is the signed-in account, if any.
func (s *Server) denied(r *http.Request, user, reason string) {
	s.opts.Audit.Record(audit.Record{Event: "admin.access_denied", Channel: audit.ChannelAdmin, Actor: user,
		SourceIP: auditIP(r), Outcome: audit.Denied, Reason: reason, Target: routeOf(r)})
}

// routeOf is the route a refused request asked for, as its pattern (never the raw URL or method: before routing, as
// for the allow list, there is none and nothing is recorded).
func routeOf(r *http.Request) string { return r.Pattern }

// pathTarget is the value of the pattern's wildcard ({name}, {version}, {group}), or "".
func pathTarget(r *http.Request) string {
	i := strings.IndexByte(r.Pattern, '{')
	j := strings.IndexByte(r.Pattern, '}')
	if i < 0 || j < i {
		return ""
	}
	return r.PathValue(r.Pattern[i+1 : j])
}

func outcomeOf(status int) string {
	switch {
	case status == 0 || status == http.StatusOK || status == http.StatusNoContent || status == http.StatusCreated:
		return audit.Success
	case status == http.StatusAccepted:
		return audit.Accepted
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return audit.Denied
	case status >= 400 && status < 500:
		return audit.Refused
	}
	return audit.Failed
}

func auditIP(r *http.Request) string {
	if ip, ok := clientIP(r); ok {
		return audit.IP(ip)
	}
	return ""
}
