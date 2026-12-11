//go:build unix

package handoff

import (
	"io"
	"net"
	"os"
	"testing"
	"time"
)

// TestRealSockets passes real sockets through Encode and parse, as a new process would receive them: the listener
// taken from the manifest accepts on the same port, and the wrong kind of socket is refused.
func TestRealSockets(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	udp, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer udp.Close()
	lf, _ := ln.(*net.TCPListener).File()
	uf, _ := udp.(*net.UDPConn).File()
	env, files, err := Encode([]Export{
		{Key: Key{Kind: KindTCP, Name: "http", Addr: "127.0.0.1:0"}, File: lf},
		{Key: Key{Kind: KindUDP, Name: "http", Addr: "127.0.0.1:0"}, File: uf},
	}, 3)
	if err != nil {
		t.Fatal(err)
	}
	// In a real upgrade the descriptors are 3 and 4 in the new process; here they are the files' own numbers.
	in, err := parse(env, func(fd int, name string) (*os.File, error) { return files[fd-3], nil })
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	if _, err := in.Listener(KindUDP, "http", "127.0.0.1:0"); err == nil {
		t.Error("a UDP socket was accepted as a listener")
	}
	got, err := in.Listener(KindTCP, "http", "127.0.0.1:0")
	if err != nil || got == nil {
		t.Fatal(got, err)
	}
	defer got.Close()
	if got.Addr().String() != ln.Addr().String() {
		t.Errorf("inherited listener on %s, original on %s", got.Addr(), ln.Addr())
	}
	ln.Close() // the original's descriptor closes; the socket stays open through the inherited one
	go func() {
		c, err := net.Dial("tcp", got.Addr().String())
		if err == nil {
			c.Write([]byte("hi"))
			c.Close()
		}
	}()
	c, err := got.Accept()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(c)
	c.Close()
	if string(b) != "hi" {
		t.Errorf("read %q", b)
	}
}

func TestSyncHandshake(t *testing.T) {
	parent, childFile, err := NewSyncPair()
	if err != nil {
		t.Fatal(err)
	}
	defer parent.Close()
	c, err := net.FileConn(childFile)
	childFile.Close()
	if err != nil {
		t.Fatal(err)
	}
	child := newSync(c)
	if err := child.Send(MsgPrepared); err != nil {
		t.Fatal(err)
	}
	if err := parent.Expect(MsgPrepared, time.Second); err != nil {
		t.Fatal(err)
	}
	if err := parent.Expect(MsgCommit, 50*time.Millisecond); err == nil {
		t.Error("a message that never came was received")
	}
	child.Send("nonsense")
	if err := parent.Expect(MsgActive, time.Second); err == nil {
		t.Error("the wrong message was accepted")
	}
	child.Close()
	if err := parent.Expect(MsgActive, time.Second); err != ErrClosed {
		t.Errorf("after the other end closed: %v", err)
	}
}
