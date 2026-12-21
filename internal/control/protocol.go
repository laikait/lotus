// Package control implements the local control channel
// (docs/architecture/control-protocol.md): how the lotus command talks to a
// running server. It is JSON-RPC 2.0 over a local socket, one message per
// line. The package knows nothing about the server itself; the application
// supplies a Backend.
package control

import (
	"encoding/json"
	"fmt"
	"time"
)

// Protocol is the protocol version spoken on the channel.
const Protocol = "lotus.control.v1"

// Limits (control-protocol.md §2).
const (
	MaxMessageSize = 1 << 20
	IdleTimeout    = 60 * time.Second
	MaxConnections = 16
)

// Error codes (control-protocol.md §5).
const (
	CodeParse            = -32700
	CodeInvalidRequest   = -32600
	CodeMethodNotFound   = -32601
	CodeInvalidParams    = -32602
	CodePermissionDenied = -32001
	CodeUnsupportedProto = -32010
	CodeConfigInvalid    = -32020
	CodeReloadInProgress = -32021
	CodeNotSupported     = -32030
	CodeNotFound         = -32040
	CodeInternal         = -32050
	jsonRPCVersion       = "2.0"
	MethodStatus         = "lotus.status"
	MethodHealth         = "lotus.health"
	MethodReload         = "lotus.reload"
	MethodStop           = "lotus.stop"
	MethodLogsReopen     = "lotus.logs.reopen"
	MethodConfigInspect  = "lotus.config.inspect"
	MethodSiteList       = "lotus.site.list"
	MethodCertList       = "lotus.cert.list"
	MethodCertRenew      = "lotus.cert.renew"
	MethodCacheStatus    = "lotus.cache.status"
	MethodCachePurge     = "lotus.cache.purge"
	MethodHello          = "lotus.hello"
	MethodUpgrade        = "lotus.upgrade"
	roleOperator         = "operator"
)

// Error is a JSON-RPC error. It is also what the client returns for a failed call.
type Error struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *Error) Error() string { return fmt.Sprintf("%s (code %d)", e.Message, e.Code) }

// NewError builds an Error, with optional data that is marshalled to JSON.
func NewError(code int, message string, data any) *Error {
	e := &Error{Code: code, Message: message}
	if data != nil {
		if b, err := json.Marshal(data); err == nil {
			e.Data = b
		}
	}
	return e
}

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *Error          `json:"error,omitempty"`
}

// HelloParams is the client's first call.
type HelloParams struct {
	Protocol string `json:"protocol"`
	Client   string `json:"client"`
}

// HelloResult answers the handshake.
type HelloResult struct {
	Protocol string   `json:"protocol"`
	Server   string   `json:"server"`
	PID      int      `json:"pid"`
	Role     string   `json:"role"`
	Methods  []string `json:"methods"`
}

// Listener describes one listener in a status reply.
type Listener struct {
	Name    string `json:"name"`
	Address string `json:"address"`
	HTTPS   bool   `json:"https"`
}

// Status is the result of lotus.status.
type Status struct {
	Version     string     `json:"version"`
	PID         int        `json:"pid"`
	Started     time.Time  `json:"started"`
	Uptime      string     `json:"uptime"`
	Generation  uint64     `json:"generation"`
	ConfigFile  string     `json:"config_file"`
	Listeners   []Listener `json:"listeners"`
	Sites       int        `json:"sites"`
	Goroutines  int        `json:"goroutines"`
	MemoryBytes uint64     `json:"memory_bytes"`
	Rejected    uint64     `json:"rejected_connections"`
	Dropped     uint64     `json:"dropped_requests"`
	// RestartRequired lists what the configuration files ask for that only a restart applies (limits, timeouts, the
	// lowest TLS version, the admin and metrics settings). Empty when nothing waits.
	RestartRequired []string `json:"restart_required"`
}

// Site is one entry of lotus.site.list.
type Site struct {
	Name      string   `json:"name"`
	Aliases   []string `json:"aliases"`
	Listeners []string `json:"listeners"`
	TLS       string   `json:"tls"`
}

// CertWarnDays is how many days before expiry a certificate is reported as
// expiring, unless the client asks for another window.
const CertWarnDays = 14

// CacheStatusParams are the parameters of lotus.cache.status.
type CacheStatusParams struct {
	Zone string `json:"zone,omitempty"` // empty: every zone
}

// CacheZone is one entry of lotus.cache.status.
type CacheZone struct {
	Zone         string `json:"zone"`
	Entries      int    `json:"entries"`
	Bytes        int64  `json:"bytes"`
	MaxBytes     int64  `json:"max_bytes"`
	MaxEntrySize int64  `json:"max_entry_size"`
	Hits         uint64 `json:"hits"`
	Misses       uint64 `json:"misses"`
	Stale        uint64 `json:"stale"`
	Bypass       uint64 `json:"bypass"`
	Stored       uint64 `json:"stored"`
	Evictions    uint64 `json:"evictions"`
	Purged       uint64 `json:"purged"`

	// Revalidation and stale-while-revalidate (zero while neither is used).
	Revalidated      uint64 `json:"revalidated,omitempty"`
	Updating         uint64 `json:"updating,omitempty"`
	Refreshes        uint64 `json:"refreshes,omitempty"`
	RefreshesSkipped uint64 `json:"refreshes_skipped,omitempty"`

	// The disk tier (zero when the zone has no folder).
	DiskOn       bool   `json:"disk_on,omitempty"`
	DiskEntries  int    `json:"disk_entries,omitempty"`
	DiskBytes    int64  `json:"disk_bytes,omitempty"`
	DiskMaxBytes int64  `json:"disk_max_bytes,omitempty"`
	DiskScanning bool   `json:"disk_scanning,omitempty"`
	DiskHits     uint64 `json:"disk_hits,omitempty"`
	DiskWrites   uint64 `json:"disk_writes,omitempty"`
	DiskDropped  uint64 `json:"disk_dropped,omitempty"`
	DiskErrors   uint64 `json:"disk_errors,omitempty"`
	DiskCorrupt  uint64 `json:"disk_corrupt,omitempty"`
}

// CertRenewParams are the parameters of lotus.cert.renew.
type CertRenewParams struct {
	Domain string `json:"domain"`
}

// CachePurgeParams are the parameters of lotus.cache.purge. Exactly one of All,
// Path and Prefix must be given; Host limits a path or prefix purge to one site.
type CachePurgeParams struct {
	Zone   string `json:"zone,omitempty"` // may be left out when there is only one zone
	Host   string `json:"host,omitempty"`
	Path   string `json:"path,omitempty"`
	Prefix string `json:"prefix,omitempty"`
	All    bool   `json:"all,omitempty"`
}

// CachePurgeResult is the result of lotus.cache.purge.
type CachePurgeResult struct {
	Purged int `json:"purged"`
}

// Certificate statuses.
const (
	CertOK       = "ok"
	CertExpiring = "expiring" // expires within the warning window
	CertExpired  = "expired"
	CertPending  = "pending" // to be obtained from a CA, not there yet
)

// Certificate is one entry of lotus.cert.list.
type Certificate struct {
	Name     string     `json:"name"`
	Domains  []string   `json:"domains"`
	Issuer   string     `json:"issuer,omitempty"`
	NotAfter *time.Time `json:"not_after,omitempty"`
	// Managed is true for a certificate that LOTUS obtains and renews (tls automatic).
	Managed bool   `json:"managed"`
	Source  string `json:"source"` // "file" or "acme"
	Site    string `json:"site,omitempty"`
	Status  string `json:"status"`
}

// CertStatus classifies a certificate: pending until one is loaded, expired
// after its end date, expiring within warn of it, else ok.
func CertStatus(ready bool, notAfter, now time.Time, warn time.Duration) string {
	switch {
	case !ready:
		return CertPending
	case !now.Before(notAfter):
		return CertExpired
	case notAfter.Sub(now) < warn:
		return CertExpiring
	}
	return CertOK
}

// ReloadParams are the parameters of lotus.reload.
type ReloadParams struct {
	Config string `json:"config,omitempty"` // a path; empty means the file the server started with
}

// ReloadResult is the result of a successful reload.
type ReloadResult struct {
	Generation  uint64            `json:"generation"`
	Diagnostics []json.RawMessage `json:"diagnostics"` // warnings, in the format of `config validate --json`
	// RestartRequired lists what the new configuration asks for that only a restart applies: the reload applied
	// everything else and kept these as they run.
	RestartRequired []string `json:"restart_required,omitempty"`
}

// StopParams are the parameters of lotus.stop.
type StopParams struct {
	Graceful *bool  `json:"graceful,omitempty"` // default true
	Timeout  string `json:"timeout,omitempty"`  // a duration such as "30s"
}

// InspectParams are the parameters of lotus.config.inspect.
type InspectParams struct {
	Site string `json:"site,omitempty"`
}

// Health is the result of lotus.health.
type Health struct {
	Status string        `json:"status"` // "ok" or "degraded"
	Checks []HealthCheck `json:"checks"`
}

// HealthCheck is one check in a health result.
type HealthCheck struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail,omitempty"`
}

// UpgradeParams are the parameters of lotus.upgrade.
type UpgradeParams struct {
	// Binary is the absolute path of the new lotus executable. Empty: the path the server was started from (where a
	// package or an installer put the new version).
	Binary string `json:"binary,omitempty"`
}

// UpgradeResult is the result of a successful lotus.upgrade: the new process serves, the old one is finishing its
// running requests and then exits.
type UpgradeResult struct {
	OldPID  int    `json:"old_pid"`
	NewPID  int    `json:"new_pid"`
	Binary  string `json:"binary"`
	Version string `json:"version,omitempty"` // the new binary's version, as `lotus version` prints it
}
