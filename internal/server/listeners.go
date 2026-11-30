package server

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/laikait/lotus/internal/config/model"
	"github.com/laikait/lotus/internal/vhost"
)

// Listeners can be added, removed and changed by a reload (see prepareListeners). The admin and metrics
// listeners, the server-wide limits and the control settings still need a restart.

// listenerDrainTimeout is how long a listener that a reload removed gets to finish its running requests, the same
// as the service's stop.
const listenerDrainTimeout = 30 * time.Second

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
	}
	if l.HTTPS {
		srv.TLSConfig = newTLSConfig(cfg.TLS.MinVersion, func() *vhost.Table[*siteRuntime] {
			return s.gen.Load().tables[name]
		}, s.acmeManager)
	}
	bl := &boundListener{conf: l, srv: srv, https: l.HTTPS}
	lh.bl = bl
	return bl
}

// bindTCP binds the TCP socket of bl (and the UDP socket next to it when it serves HTTP/3).
func (s *Server) bindTCP(bl *boundListener) error {
	var ln net.Listener
	var err error
	if bl.conf.HTTP3 {
		ln, bl.udp, err = listenTCPAndUDP(bl.conf.Address)
	} else {
		ln, err = net.Listen("tcp", bl.conf.Address)
	}
	if err != nil {
		return err
	}
	bl.ln = s.limiter.wrap(ln)
	return nil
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
// waits for them.
func (bl *boundListener) stopAccepting() {
	bl.retired.Store(true)
	if bl.h3 != nil {
		bl.h3.ln.Close()
		bl.h3.udp.Close()
	}
	if bl.ln != nil {
		bl.ln.Close()
	}
}

// startServing begins answering on a bound listener.
func (s *Server) startServing(bl *boundListener) {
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
		if bl, ok := byName[l.Name]; ok && bl.conf == l {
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
		r.stopAccepting()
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
