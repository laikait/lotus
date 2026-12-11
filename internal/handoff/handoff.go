// Package handoff passes listening sockets from a running LOTUS to the new binary that replaces it (binary upgrade,
// docs/architecture/binary-upgrade.md), and carries the short conversation between the two processes.
//
// The old process starts the new one with the sockets as extra file descriptors (3, 4, ...) and describes them in
// the environment variable EnvSockets. A Unix socket pair, also inherited, carries the handshake: the new process
// says "prepared" when everything is bound and loaded, the old one answers "commit", and the new one says "active"
// once it serves. Until "commit" the new process accepts nothing, so the old one can still stop it without a request
// being lost.
package handoff

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"sync"
)

// Environment variables set by the old process for the new one. The new process removes them at once so that the
// programs it starts (php-cgi, a later upgrade) never see them.
const (
	EnvSockets = "LOTUS_UPGRADE_SOCKETS" // the manifest, JSON
	EnvSync    = "LOTUS_UPGRADE_SYNC"    // the descriptor number of the handshake socket
)

// manifestVersion is the version of the EnvSockets format; a new binary refuses one it does not know.
const manifestVersion = 1

// Kinds of socket.
const (
	KindTCP     = "tcp"     // a site listener
	KindUDP     = "udp"     // the HTTP/3 socket of a site listener
	KindMetrics = "metrics" // the metrics listener
	KindAdmin   = "admin"   // the web admin listener
	KindControl = "control" // the control socket (Unix)
)

// Key names a socket: its kind, the listener name (site listeners only) and the address as the configuration
// writes it (the path for the control socket).
type Key struct {
	Kind string `json:"kind"`
	Name string `json:"name,omitempty"`
	Addr string `json:"addr"`
}

func (k Key) String() string {
	if k.Name != "" {
		return k.Kind + " " + strconv.Quote(k.Name) + " " + k.Addr
	}
	return k.Kind + " " + k.Addr
}

// Export is a socket the old process passes on. File is a duplicate of the socket's descriptor.
type Export struct {
	Key  Key
	File *os.File
}

type manifest struct {
	Version int     `json:"v"`
	Sockets []entry `json:"sockets"`
}

type entry struct {
	Key
	FD int `json:"fd"`
}

// Encode describes exports for the new process. The sockets become descriptors first, first+1, ... in the child,
// which is where exec.Cmd.ExtraFiles puts files when they are listed in this order starting at index first-3.
func Encode(exports []Export, first int) (string, []*os.File, error) {
	m := manifest{Version: manifestVersion}
	seen := map[Key]bool{}
	var files []*os.File
	for i, e := range exports {
		if seen[e.Key] {
			return "", nil, fmt.Errorf("socket %s is listed twice", e.Key)
		}
		seen[e.Key] = true
		m.Sockets = append(m.Sockets, entry{Key: e.Key, FD: first + i})
		files = append(files, e.File)
	}
	b, err := json.Marshal(m)
	if err != nil {
		return "", nil, err
	}
	return string(b), files, nil
}

// Inherited holds the sockets a new process received. Each one is taken at most once; Close closes the rest.
// The methods of a nil *Inherited find nothing, so a normal start can pass nil.
type Inherited struct {
	mu    sync.Mutex
	files map[Key]*os.File
}

// parse reads a manifest. fdOK reports whether a descriptor number may be used (open and not standard I/O).
func parse(s string, newFile func(fd int, name string) (*os.File, error)) (*Inherited, error) {
	var m manifest
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		return nil, fmt.Errorf("%s: %w", EnvSockets, err)
	}
	if m.Version != manifestVersion {
		return nil, fmt.Errorf("%s: version %d is not supported (this binary knows %d)", EnvSockets, m.Version, manifestVersion)
	}
	in := &Inherited{files: map[Key]*os.File{}}
	fds := map[int]bool{}
	fail := func(err error) (*Inherited, error) {
		in.Close()
		return nil, err
	}
	for _, e := range m.Sockets {
		switch e.Kind {
		case KindTCP, KindUDP, KindMetrics, KindAdmin, KindControl:
		default:
			return fail(fmt.Errorf("%s: unknown socket kind %q", EnvSockets, e.Kind))
		}
		if e.FD < 3 {
			return fail(fmt.Errorf("%s: descriptor %d is not an inherited socket", EnvSockets, e.FD))
		}
		if fds[e.FD] || in.files[e.Key] != nil {
			return fail(fmt.Errorf("%s: socket %s or descriptor %d is listed twice", EnvSockets, e.Key, e.FD))
		}
		f, err := newFile(e.FD, e.Key.String())
		if err != nil {
			return fail(fmt.Errorf("%s: socket %s: %w", EnvSockets, e.Key, err))
		}
		fds[e.FD] = true
		in.files[e.Key] = f
	}
	return in, nil
}

// Open is FromEnv for sockets that are already files in this process: the manifest from Encode and the files it
// returned. It is for tests that pass sockets between two servers in one process.
func Open(manifest string, files []*os.File, first int) (*Inherited, error) {
	return parse(manifest, func(fd int, name string) (*os.File, error) {
		if fd-first < 0 || fd-first >= len(files) {
			return nil, fmt.Errorf("descriptor %d was not passed", fd)
		}
		return files[fd-first], nil
	})
}

// take removes and returns the file for kind and addr: the one with the same name if there is one, otherwise the only
// one of that kind on that address (a listener renamed in the new configuration keeps its socket).
func (in *Inherited) take(kind, name, addr string) *os.File {
	if in == nil {
		return nil
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	k := Key{Kind: kind, Name: name, Addr: addr}
	if f := in.files[k]; f != nil {
		delete(in.files, k)
		return f
	}
	var found Key
	n := 0
	for o := range in.files {
		if o.Kind == kind && o.Addr == addr {
			found = o
			n++
		}
	}
	if n != 1 {
		return nil
	}
	f := in.files[found]
	delete(in.files, found)
	return f
}

// Listener returns the inherited stream socket for kind, name and addr, or nil when there is none.
func (in *Inherited) Listener(kind, name, addr string) (net.Listener, error) {
	f := in.take(kind, name, addr)
	if f == nil {
		return nil, nil
	}
	defer f.Close() // FileListener made its own copy
	ln, err := net.FileListener(f)
	if err != nil {
		return nil, fmt.Errorf("inherited socket %s: %w", kind+" "+addr, err)
	}
	return ln, nil
}

// PacketConn returns the inherited datagram socket for kind, name and addr, or nil when there is none.
func (in *Inherited) PacketConn(kind, name, addr string) (net.PacketConn, error) {
	f := in.take(kind, name, addr)
	if f == nil {
		return nil, nil
	}
	defer f.Close()
	pc, err := net.FilePacketConn(f)
	if err != nil {
		return nil, fmt.Errorf("inherited socket %s: %w", kind+" "+addr, err)
	}
	return pc, nil
}

// Remaining lists the sockets nobody took.
func (in *Inherited) Remaining() []Key {
	if in == nil {
		return nil
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	var out []Key
	for k := range in.files {
		out = append(out, k)
	}
	return out
}

// Close closes the sockets nobody took: the new configuration does not use them.
func (in *Inherited) Close() {
	if in == nil {
		return
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	for k, f := range in.files {
		f.Close()
		delete(in.files, k)
	}
}

// Handshake messages: the new process says prepared, the old one commit, the new one active; the old one says
// handover once it has given up its control socket and systemd knows the new process, after which the new process
// answers control commands.
const (
	MsgPrepared = "prepared"
	MsgCommit   = "commit"
	MsgActive   = "active"
	MsgHandover = "handover"
)

// ErrClosed is returned when the other process closed the handshake (it exited or gave up).
var ErrClosed = errors.New("the other process ended the upgrade")

// ErrTimeout is returned (wrapped) when the expected message did not come in time.
var ErrTimeout = errors.New("timed out")
