package server

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// net/http answers some requests itself, before any handler runs: a malformed
// request line, a header section that is too large, a request that never
// finishes arriving. Those never reach the access log. The tracker notices
// them: a connection on which a request began (bytes arrived) but no handler
// ever ran for it, when the connection closes, is counted and reported.
//
// It can't tell which of the cases it was (net/http gives no hook for that),
// so the report says what is known: the peer and that the request was
// rejected or abandoned before it was routed.

type connInfo struct {
	// awaiting is true from the moment a request starts arriving until a
	// handler runs for it.
	awaiting atomic.Bool
	// state is the connection's http.ConnState, and since when (Unix nanoseconds), for busy.
	state atomic.Int32
	since atomic.Int64
	// retired is set when closeIdle closed the connection while its next request was arriving: the handler must not
	// run that request, whose answer can't be sent.
	retired atomic.Bool
	// accepted is when the connection was accepted (Unix nanoseconds); handled is set once a request of it reached
	// the handler. An HTTP/2 connection is reported idle right after its preface, before its first request: until it
	// has handled one, it gets the same grace as a new HTTP/1 connection.
	accepted atomic.Int64
	handled  atomic.Bool
}

// firstPending says whether the connection may still be sending its first request: none has reached the handler and
// it was accepted less than grace ago.
func (ci *connInfo) firstPending(now int64, grace time.Duration) bool {
	return !ci.handled.Load() && now-ci.accepted.Load() < int64(grace)
}

// stateRetiring is the state closeIdle gives an idle connection it closes.
const stateRetiring int32 = -1

// setState records the connection's state. A connection that closeIdle took between two requests, but whose next
// request had arrived, is marked retired.
func (ci *connInfo) setState(st http.ConnState) {
	ci.since.Store(time.Now().UnixNano())
	if old := ci.state.Swap(int32(st)); old == stateRetiring && st == http.StateActive {
		ci.retired.Store(true)
	}
}

type connInfoKey struct{}

type connTracker struct {
	log     *slog.Logger
	conns   sync.Map // net.Conn -> *connInfo
	dropped atomic.Uint64
	limit   logLimiter
}

func newConnTracker(log *slog.Logger) *connTracker {
	return &connTracker{log: log, limit: logLimiter{burst: 10, every: 200 * time.Millisecond}}
}

// hook is http.Server.ConnState.
func (t *connTracker) hook(c net.Conn, state http.ConnState) {
	switch state {
	case http.StateNew:
		v, _ := t.conns.LoadOrStore(c, &connInfo{}) // connContext may have created it already
		v.(*connInfo).accepted.Store(time.Now().UnixNano())
		v.(*connInfo).setState(state)
	case http.StateActive:
		if v, ok := t.conns.Load(c); ok {
			v.(*connInfo).awaiting.Store(true)
			v.(*connInfo).setState(state)
		}
	case http.StateIdle:
		if v, ok := t.conns.Load(c); ok {
			v.(*connInfo).setState(state)
		}
	case http.StateClosed, http.StateHijacked:
		v, ok := t.conns.LoadAndDelete(c)
		if !ok {
			return
		}
		if state == http.StateClosed && v.(*connInfo).awaiting.Load() {
			t.dropped.Add(1)
			t.report(c)
		}
	}
}

// newConnGrace is the least time a connection whose first request has not arrived counts as busy: the 5 seconds after
// which net/http's Shutdown treats it as idle.
const newConnGrace = 5 * time.Second

// busy counts the connections that are running a request, or are new and may still send their first one: those
// accepted less than grace ago (net/http keeps a connection new until the whole first header has arrived).
func (t *connTracker) busy(grace time.Duration) int {
	n := 0
	now := time.Now().UnixNano()
	t.conns.Range(func(_, v any) bool {
		ci := v.(*connInfo)
		switch http.ConnState(ci.state.Load()) {
		case http.StateActive:
			n++
		case http.StateNew, http.StateIdle:
			if ci.firstPending(now, grace) {
				n++
			}
		}
		return true
	})
	return n
}

// closeIdle closes the connections that wait idle between two requests. A request that is arriving at that moment
// (net/http reports a reused connection as active only once its header is complete) is lost to this process; HTTP/1.1
// lets the client send it again (RFC 9112 section 9.3.1), as it does when an idle timeout closes the connection.
func (t *connTracker) closeIdle(grace time.Duration) {
	now := time.Now().UnixNano()
	t.conns.Range(func(k, v any) bool {
		ci := v.(*connInfo)
		if ci.firstPending(now, grace) {
			return true // an HTTP/2 connection whose first request may still be on its way
		}
		// The state changes from idle to retiring at most once, and only if net/http has not reported the connection
		// active meanwhile; if it does so afterwards, the request is not run (served).
		if ci.state.CompareAndSwap(int32(http.StateIdle), stateRetiring) {
			_ = k.(net.Conn).Close()
		}
		return true
	})
}

// connContext is http.Server.ConnContext: it hands the connection's info to
// the handler so it can say a request arrived.
//
// net/http calls this before it reports StateNew, so it is where the info is
// created; the StateNew hook only makes sure it exists.
func (t *connTracker) connContext(ctx context.Context, c net.Conn) context.Context {
	v, _ := t.conns.LoadOrStore(c, &connInfo{})
	return context.WithValue(ctx, connInfoKey{}, v.(*connInfo))
}

// served is called by the handler: a request reached it. It returns false when the request must not run, because
// closeIdle closed its connection as it arrived (the client sees the connection close before any answer, and may send
// it again).
func served(ctx context.Context) bool {
	if ci, ok := ctx.Value(connInfoKey{}).(*connInfo); ok {
		ci.awaiting.Store(false)
		ci.handled.Store(true)
		return !ci.retired.Load()
	}
	return true
}

func (t *connTracker) report(c net.Conn) {
	ok, suppressed := t.limit.allow()
	if !ok {
		return
	}
	host, _, err := net.SplitHostPort(c.RemoteAddr().String())
	if err != nil {
		host = c.RemoteAddr().String()
	}
	attrs := []any{"remote", host}
	if suppressed > 0 {
		attrs = append(attrs, "similar_events_not_logged", suppressed)
	}
	t.log.Warn("a request was rejected or abandoned before it was routed (malformed, too large or too slow)", attrs...)
}

// logLimiter lets a burst of events through, then one per interval, and counts
// what it held back so the next event that is logged can say so. An attacker
// sending garbage must not be able to fill the log.
type logLimiter struct {
	burst int
	every time.Duration

	mu         sync.Mutex
	tokens     float64
	last       time.Time
	suppressed uint64
}

func (l *logLimiter) allow() (ok bool, suppressed uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if l.last.IsZero() {
		l.tokens = float64(l.burst)
	} else {
		l.tokens += float64(now.Sub(l.last)) / float64(l.every)
		if l.tokens > float64(l.burst) {
			l.tokens = float64(l.burst)
		}
	}
	l.last = now
	if l.tokens < 1 {
		l.suppressed++
		return false, 0
	}
	l.tokens--
	suppressed, l.suppressed = l.suppressed, 0
	return true, suppressed
}
