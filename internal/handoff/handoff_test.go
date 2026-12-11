package handoff

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeFiles opens a temporary file per descriptor, standing in for inherited sockets.
func fakeFiles(t *testing.T) func(fd int, name string) (*os.File, error) {
	dir := t.TempDir()
	return func(fd int, name string) (*os.File, error) {
		return os.Create(filepath.Join(dir, fmt.Sprint(fd)))
	}
}

func TestParseRefusesBadManifests(t *testing.T) {
	for name, m := range map[string]string{
		"not json":       `{`,
		"other version":  `{"v":2,"sockets":[]}`,
		"unknown kind":   `{"v":1,"sockets":[{"kind":"pipe","addr":"x","fd":3}]}`,
		"stdio":          `{"v":1,"sockets":[{"kind":"tcp","name":"a","addr":":80","fd":2}]}`,
		"fd twice":       `{"v":1,"sockets":[{"kind":"tcp","name":"a","addr":":80","fd":3},{"kind":"tcp","name":"b","addr":":81","fd":3}]}`,
		"socket twice":   `{"v":1,"sockets":[{"kind":"tcp","name":"a","addr":":80","fd":3},{"kind":"tcp","name":"a","addr":":80","fd":4}]}`,
		"missing fields": `{"v":1,"sockets":[{"fd":3}]}`,
	} {
		if in, err := parse(m, fakeFiles(t)); err == nil {
			in.Close()
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestEncodeParseRoundTrip(t *testing.T) {
	ex := []Export{
		{Key: Key{Kind: KindTCP, Name: "http", Addr: "0.0.0.0:80"}},
		{Key: Key{Kind: KindUDP, Name: "https", Addr: "0.0.0.0:443"}},
		{Key: Key{Kind: KindControl, Addr: "/run/lotus/control.sock"}},
	}
	env, files, err := Encode(ex, 3)
	if err != nil || len(files) != 3 {
		t.Fatal(err, len(files))
	}
	var fds []int
	in, err := parse(env, func(fd int, name string) (*os.File, error) {
		fds = append(fds, fd)
		return fakeFiles(t)(fd, name)
	})
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	if fmt.Sprint(fds) != "[3 4 5]" {
		t.Errorf("descriptors %v", fds)
	}
	if got := len(in.Remaining()); got != 3 {
		t.Errorf("remaining %d", got)
	}
	if _, _, err := Encode(append(ex, ex[0]), 3); err == nil {
		t.Error("a socket listed twice was encoded")
	}
}

func TestTakeMatchesByNameThenAddress(t *testing.T) {
	env, _, _ := Encode([]Export{
		{Key: Key{Kind: KindTCP, Name: "http", Addr: ":80"}},
		{Key: Key{Kind: KindTCP, Name: "alt", Addr: ":8080"}},
		{Key: Key{Kind: KindTCP, Name: "alt2", Addr: ":8080"}},
		{Key: Key{Kind: KindAdmin, Addr: ":7080"}},
	}, 3)
	in, err := parse(env, fakeFiles(t))
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	// taken closes what take returned (Windows can't remove an open file).
	taken := func(f *os.File) bool {
		if f == nil {
			return false
		}
		f.Close()
		return true
	}
	if !taken(in.take(KindTCP, "web", ":80")) {
		t.Error("a renamed listener on the same address did not get its socket")
	}
	if taken(in.take(KindTCP, "other", ":8080")) {
		t.Error("an address two inherited listeners share was given by address alone")
	}
	if !taken(in.take(KindTCP, "alt", ":8080")) {
		t.Error("the exact name did not match")
	}
	if taken(in.take(KindTCP, "http", ":80")) {
		t.Error("a socket was taken twice")
	}
	if taken(in.take(KindTCP, "x", ":7080")) {
		t.Error("a socket of another kind was taken")
	}
	if !taken(in.take(KindAdmin, "", ":7080")) {
		t.Error("the admin socket was not found")
	}
	rest := in.Remaining()
	if len(rest) != 1 || rest[0].Name != "alt2" {
		t.Errorf("remaining %v", rest)
	}
	var nilIn *Inherited
	if ln, err := nilIn.Listener(KindTCP, "a", ":80"); ln != nil || err != nil {
		t.Error("a nil Inherited found something")
	}
	nilIn.Close()
}

func TestKeyString(t *testing.T) {
	if s := (Key{Kind: KindTCP, Name: "http", Addr: ":80"}).String(); !strings.Contains(s, `"http"`) {
		t.Error(s)
	}
}
