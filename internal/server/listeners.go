package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/laikait/lotus/internal/config/model"
	"github.com/laikait/lotus/internal/handoff"
	"github.com/laikait/lotus/internal/vhost"
)

// Listeners can be added, removed and changed by a reload (see prepareListeners). The admin and metrics
// listeners, the server-wide limits and the control settings still need a restart.

// listenerDrainTimeout is how long a listener that a reload removed gets to finish its running requests, the same
// as the service's stop.
const listenerDrainTimeout = 30 * time.Second

// HTTP/2 limits, a defence in depth on top of Go's defaults (250 streams, no write-progress limit). A visitor
// may have this many requests running on one connection, and a connection that takes no byte of a response for
// this long is closed (a client that stopped reading; write_timeout still bounds a whole response).
const h2MaxConcurrentStreams = 100

// h2WriteByteTimeout is a variable only so that a test can shorten it.
var h2WriteByteTimeout = 30 * time.Second

// newBoundListener makes the server for one listener of cfg. Nothing is bound to the network until bindTCP.
func (s *Server) newBoundListener(cfg *model.Config, l model.Listener) *boundListener {
	name := l.Name
	lh := &listenerHandler{srv: s, listener: name}
	srv := &http.Server{
		Handler:           lh,
		ReadHeaderTimeout: time.Duration(cfg.Limits.HeaderTimeout),
		ReadTimeout:       time.Duration(cfg.Limits.ReadTimeout),
		WriteTimeout:      time.Duration(cfg.Limits.WriteTimeout),
		IdleTimeout:       time.Duration(cfg.Limits.IdleTimeout),
		MaxHeaderBytes:    int(cfg.Limits.MaxHeaderBytes),
		ErrorLog:          slog.NewLogLogger(s.log.Handler(), slog.LevelWarn),
		ConnState:         s.tracker.hook,
		ConnContext:       s.tracker.connContext,
		HTTP2: &http.HTTP2Config{
			WriteByteTimeout:     h2WriteByteTimeout,
			MaxConcurrentStreams: h2MaxConcurrentStreams,
		},
	}
	if l.ProxyProtocol {
		srv.ConnContext = func(ctx context.Context, c net.Conn) context.Context {
			ctx = s.tracker.connContext(ctx, c)
			if pc := proxyConnOf(c); pc != nil {
				ctx = context.WithValue(ctx, proxyPeerKey{}, pc.peer)
			}
			return ctx
		}
	}
	if l.HTTPS {
		srv.TLSConfig = newTLSConfig(cfg.TLS.MinVersion, func() *vhost.Table[*siteRuntime] {
			return s.gen.Load().tables[name]
		}, s.acmeManager, s.audit, name)
	}
	bl := &boundListener{conf: l, srv: srv, https: l.HTTPS}
	if srv.TLSConfig != nil {
		bl.h3TLS = srv.TLSConfig.Clone()
	}
	lh.bl = bl
	return bl
}

// bindTCP binds the TCP socket of bl (and the UDP socket next to it when it serves HTTP/3).
func (s *Server) bindTCP(bl *boundListener) error {
	ln, udp, err := s.adopt(bl)
	if err != nil {
		return err
	}
	if ln == nil {
		if bl.conf.HTTP3 {
			ln, udp, err = listenTCPAndUDP(bl.conf.Address)
		} else {
			ln, err = net.Listen("tcp", bl.conf.Address)
		}
		if err != nil {
			return err
		}
	}
	bl.udp = udp
	bl.raw = ln
	if bl.conf.ProxyProtocol {
		bl.ln = newProxyListener(ln, bl.conf.ProxyFrom, s.limiter, s.proxy, s.log, bl.conf.Name)
	} else {
		bl.ln = s.limiter.wrap(ln)
	}
	return nil
}

// adopt takes the sockets of bl from the process this one replaces (binary upgrade), or returns nil when there are
// none. A listener that turns HTTP/3 on gets a new UDP socket on the port of the inherited TCP one.
func (s *Server) adopt(bl *boundListener) (net.Listener, net.PacketConn, error) {
	in := s.inherit
	ln, err := in.Listener(handoff.KindTCP, bl.conf.Name, bl.conf.Address)
	if err != nil || ln == nil {
		return nil, nil, err
	}
	if !bl.conf.HTTP3 {
		return ln, nil, nil
	}
	udp, err := in.PacketConn(handoff.KindUDP, bl.conf.Name, bl.conf.Address)
	if err == nil && udp == nil {
		host, _, _ := net.SplitHostPort(bl.conf.Address)
		udp, err = net.ListenPacket("udp", net.JoinHostPort(host, strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)))
	}
	if err != nil {
		ln.Close()
		return nil, nil, fmt.Errorf("http3 (UDP): %w", err)
	}
	return ln, udp, nil
}

// ExportSockets duplicates the sockets in use (site listeners, their HTTP/3 sockets, the metrics listener) for a new
// binary. The caller closes the files. Listeners must not change meanwhile: the caller holds off reloads.
func (s *Server) ExportSockets() ([]handoff.Export, error) {
	var out []handoff.Export
	fail := func(err error) ([]handoff.Export, error) {
		for _, e := range out {
			e.File.Close()
		}
		return nil, err
	}
	add := func(k handoff.Key, x any) error {
		f, err := socketFile(x)
		if err != nil {
			return fmt.Errorf("socket %s: %w", k, err)
		}
		out = append(out, handoff.Export{Key: k, File: f})
		return nil
	}
	for _, bl := range s.listenerList() {
		if bl.raw == nil || bl.retired.Load() {
			continue
		}
		if err := add(handoff.Key{Kind: handoff.KindTCP, Name: bl.conf.Name, Addr: bl.conf.Address}, bl.raw); err != nil {
			return fail(err)
		}
		if bl.h3 != nil {
			if err := add(handoff.Key{Kind: handoff.KindUDP, Name: bl.conf.Name, Addr: bl.conf.Address}, bl.h3.udp); err != nil {
				return fail(err)
			}
		}
	}
	if s.metrics != nil {
		if err := add(handoff.Key{Kind: handoff.KindMetrics, Addr: s.metrics.addr}, s.metrics.ln); err != nil {
			return fail(err)
		}
	}
	return out, nil
}

// socketFile duplicates the descriptor of a listener or packet socket.
func socketFile(x any) (*os.File, error) {
	if f, ok := x.(interface{ File() (*os.File, error) }); ok {
		return f.File()
	}
	return nil, fmt.Errorf("%T has no descriptor", x)
}

// PauseHTTP3 stops answering HTTP/3, so that a new binary can read the UDP sockets: requests that are running get
// grace to finish, then the QUIC connections close (their clients open new ones, with the new binary). The sockets
// themselves stay open. resume starts HTTP/3 again on them (the upgrade was called off); release lets them go. If a
// socket can't be copied for resume, nothing is paused and the error says why.
func (s *Server) PauseHTTP3(grace time.Duration) (resume func() error, release func(), err error) {
	type paused struct {
		bl *boundListener
		f  *os.File
	}
	var list []paused
	for _, bl := range s.listenerList() {
		if bl.h3 == nil || bl.retired.Load() {
			continue
		}
		f, err := socketFile(bl.h3.udp)
		if err != nil {
			for _, p := range list {
				p.f.Close()
			}
			return nil, nil, fmt.Errorf("listener %q (HTTP/3): %w", bl.conf.Name, err)
		}
		list = append(list, paused{bl, f})
	}
	ctx, cancel := context.WithTimeout(context.Background(), grace)
	defer cancel()
	var wg sync.WaitGroup
	for _, p := range list {
		h := p.bl.h3
		p.bl.h3 = nil
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = h.stop(ctx)
		}()
	}
	wg.Wait()
	release = func() {
		for _, p := range list {
			p.f.Close()
		}
	}
	resume = func() error {
		defer release()
		limits := s.gen.Load().cfg.Limits
		var errs []error
		for _, p := range list {
			pc, err := net.FilePacketConn(p.f)
			if err == nil {
				p.bl.udp = pc
				err = s.startH3(p.bl, limits)
			}
			if err != nil {
				errs = append(errs, fmt.Errorf("listener %q (HTTP/3): %w", p.bl.conf.Name, err))
			}
		}
		return errors.Join(errs...)
	}
	return resume, release, nil
}

// release closes what is bound, without waiting for requests. It is safe on a listener that is half made.
func (bl *boundListener) release() {
	if bl.ln != nil {
		bl.ln.Close()
		bl.ln = nil
	}
	if bl.udp != nil {
		bl.udp.Close()
		bl.udp = nil
	}
	if bl.h3 != nil {
		bl.h3.stop(context.Background())
		bl.h3 = nil
	}
}

// stopAccepting closes the sockets at once, so that another listener can take the port, and marks bl so that the
// serving goroutines don't report the close as a failure. Requests that are running are untouched: drainListener
// waits for them. With keepPending, a PROXY protocol listener still finishes the headers it is reading and serves
// those connections (a binary upgrade: no one else will); otherwise they are closed (a reload that replaces the
// listener: its allow list may have changed).
func (bl *boundListener) stopAccepting(keepPending bool) {
	bl.retired.Store(true)
	if bl.h3 != nil {
		bl.h3.ln.Close()
		bl.h3.udp.Close()
	}
	if pl, ok := bl.ln.(*proxyListener); ok && keepPending {
		pl.stopAccepting()
	} else if bl.ln != nil {
		bl.ln.Close()
	}
}

// abortPending closes the connections whose PROXY header is still being read (after stopAccepting(true)).
func (bl *boundListener) abortPending() {
	if pl, ok := bl.ln.(*proxyListener); ok {
		pl.abort()
	}
}

// startServing begins answering on a bound listener.
func (s *Server) startServing(bl *boundListener) {
	bl.served = make(chan struct{})
	go s.serve(bl)
	kind := "http"
	if bl.https {
		kind = "https"
	}
	s.log.Info("listening", "listener", bl.conf.Name, "address", bl.ln.Addr().String(), "protocol", kind)
}

// drainListener stops a listener that a reload removed: it stops accepting and lets running requests finish.
func (s *Server) drainListener(bl *boundListener) {
	bl.retired.Store(true)
	ctx, cancel := context.WithTimeout(context.Background(), listenerDrainTimeout)
	defer cancel()
	if bl.h3 != nil {
		if err := bl.h3.stop(ctx); err != nil {
			s.log.Warn("a listener's HTTP/3 did not finish in time", "listener", bl.conf.Name, "error", err)
		}
	}
	if err := bl.srv.Shutdown(ctx); err != nil {
		bl.srv.Close() // the deadline passed: drop what is left
		s.log.Warn("a listener did not finish in time", "listener", bl.conf.Name, "error", err)
	}
	s.log.Info("listener closed", "listener", bl.conf.Name, "address", bl.conf.Address)
}

func (s *Server) listenerList() []*boundListener {
	s.lmu.RLock()
	defer s.lmu.RUnlock()
	return s.listeners
}

// setListeners replaces the list. The slice is never changed in place, so a reader that took it keeps a consistent view.
func (s *Server) setListeners(l []*boundListener) {
	s.lmu.Lock()
	s.listeners = l
	s.lmu.Unlock()
}

// listenerChange is what a reload does to the listeners.
type listenerChange struct {
	next   []*boundListener // the listeners after the reload, in the order of the configuration
	fresh  []*boundListener // bound, and to start serving once the new configuration is in place
	retire []*boundListener // to stop once the new configuration is in place
	early  []*boundListener // the retire ones that were stopped already, to free a port that a new listener needs
}

// samePort reports whether two listen addresses use the same port number (port 0 is "any free port", never the same).
func samePort(a, b string) bool {
	_, pa, errA := net.SplitHostPort(a)
	_, pb, errB := net.SplitHostPort(b)
	return errA == nil && errB == nil && pa == pb && pa != "0"
}

// prepareListeners binds the listeners that cfg adds or changes, before the new configuration is published, so that a
// listener that can't be bound makes the whole reload fail with the old configuration untouched. The ones that cfg
// removes are left running until commitListeners.
//
// A changed listener is a new one on the new address and the old one is stopped after it. When the new one needs the
// port of the old one (the same port, such as HTTP turned into HTTPS on 443), the old one is stopped first, which is a
// gap of a moment, and if the new one then can't be bound the old one is bound again.
func (s *Server) prepareListeners(cfg *model.Config) (*listenerChange, error) {
	s.mu.Lock()
	started := s.started
	s.mu.Unlock()
	if !started {
		// Not serving yet: only the list changes.
		var next []*boundListener
		for _, l := range cfg.Listeners {
			next = append(next, s.newBoundListener(cfg, l))
		}
		s.setListeners(next)
		return &listenerChange{next: next}, nil
	}

	cur := s.listenerList()
	byName := make(map[string]*boundListener, len(cur))
	for _, bl := range cur {
		byName[bl.conf.Name] = bl
	}
	ch := &listenerChange{}
	kept := map[string]*boundListener{}
	var want []model.Listener // new, or changed
	for _, l := range cfg.Listeners {
		if bl, ok := byName[l.Name]; ok && bl.conf.Same(l) {
			kept[l.Name] = bl
			continue
		}
		want = append(want, l)
	}
	for _, bl := range cur {
		if kept[bl.conf.Name] == nil {
			ch.retire = append(ch.retire, bl)
		}
	}
	for _, r := range ch.retire {
		for _, l := range want {
			if samePort(r.conf.Address, l.Address) {
				ch.early = append(ch.early, r)
				break
			}
		}
	}
	for _, r := range ch.early {
		r.stopAccepting(false)
	}
	failed := func(err error) (*listenerChange, error) {
		for _, b := range ch.fresh {
			b.release()
		}
		s.restoreListeners(ch.early)
		return nil, err
	}
	for _, l := range want {
		nb := s.newBoundListener(cfg, l)
		if err := s.bindTCP(nb); err != nil {
			return failed(fmt.Errorf("listener %q: %w", l.Name, err))
		}
		ch.fresh = append(ch.fresh, nb)
		if l.HTTP3 {
			if err := s.startH3(nb, cfg.Limits); err != nil {
				return failed(fmt.Errorf("listener %q: %w", l.Name, err))
			}
		}
	}
	fresh := map[string]*boundListener{}
	for _, nb := range ch.fresh {
		fresh[nb.conf.Name] = nb
	}
	for _, l := range cfg.Listeners {
		if bl := kept[l.Name]; bl != nil {
			ch.next = append(ch.next, bl)
		} else {
			ch.next = append(ch.next, fresh[l.Name])
		}
	}
	return ch, nil
}

// restoreListeners binds again the listeners that prepareListeners stopped early, after the reload failed. A listener
// that can't be taken back is dropped (and logged), which needs a restart of the service to fix.
func (s *Server) restoreListeners(early []*boundListener) {
	if len(early) == 0 {
		return
	}
	old := s.gen.Load().cfg
	next := append([]*boundListener(nil), s.listenerList()...)
	for _, r := range early {
		nb := s.newBoundListener(old, r.conf)
		err := s.bindTCP(nb)
		if err == nil && r.conf.HTTP3 {
			err = s.startH3(nb, old.Limits)
		}
		for i := range next {
			if next[i] != r {
				continue
			}
			if err != nil {
				nb.release()
				s.log.Error("a listener could not be opened again after a failed reload: restart the service", "listener", r.conf.Name, "address", r.conf.Address, "error", err)
				next = append(next[:i:i], next[i+1:]...)
			} else {
				next[i] = nb
				s.startServing(nb)
			}
			break
		}
		go s.drainListener(r)
	}
	s.setListeners(next)
}

// commitListeners makes the change real once the new configuration is published: the new listeners start answering
// and the removed ones finish their running requests and close.
func (s *Server) commitListeners(ch *listenerChange) {
	s.setListeners(ch.next)
	for _, nb := range ch.fresh {
		s.startServing(nb)
	}
	for _, r := range ch.retire {
		go s.drainListener(r)
	}
}
