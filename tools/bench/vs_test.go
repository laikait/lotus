package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testPaths() vsPaths {
	return vsPaths{Dir: "/tmp/x/nginx", WWW: "/tmp/x/www", Cert: "/tmp/x/cert.pem", Key: "/tmp/x/key.pem", Port: 1111, TLSPort: 2222, Backend: 3333, CPUs: 6}
}

func TestNginxConfigServesTheSameSites(t *testing.T) {
	p := testPaths()
	c := nginxConfig(p)
	for _, want := range []string{
		"worker_processes 6;", "access_log off;", "sendfile on;", "gzip_comp_level 5;", "gzip_types text/plain;",
		"listen 127.0.0.1:1111;", "server_name bench.test;", "root /tmp/x/www;", "location /proxy/ {", "server 127.0.0.1:3333;", "keepalive 64;",
		"listen 127.0.0.1:2222 ssl http2;", "server_name secure.bench.test;", "ssl_certificate /tmp/x/cert.pem;", "ssl_protocols TLSv1.2 TLSv1.3;",
	} {
		if !strings.Contains(c, want) {
			t.Errorf("nginx config lacks %q:\n%s", want, c)
		}
	}
	if strings.Contains(c, "@") || strings.Contains(c, "fastcgi_pass") {
		t.Errorf("a mark was left, or PHP was configured without a PHP server:\n%s", c)
	}
	p.NginxHTTP2Directive, p.PHP = true, 4444
	c = nginxConfig(p)
	if !strings.Contains(c, "http2 on;") || strings.Contains(c, "ssl http2;") || !strings.Contains(c, "fastcgi_pass 127.0.0.1:4444;") {
		t.Errorf("new nginx / PHP config:\n%s", c)
	}
}

func TestApacheConfigServesTheSameSites(t *testing.T) {
	p := testPaths()
	p.ModuleDir, p.Modules = "/usr/lib/apache2/modules", []string{"mpm_event", "ssl"}
	c := apacheConfig(p)
	for _, want := range []string{
		"LoadModule mpm_event_module /usr/lib/apache2/modules/mod_mpm_event.so", "LoadModule ssl_module", "Listen 127.0.0.1:1111", "Listen 127.0.0.1:2222",
		"EnableSendfile On", "DeflateCompressionLevel 5", "KeepAlive On", "MaxKeepAliveRequests 0", `DocumentRoot "/tmp/x/www"`,
		`ProxyPass "/proxy/" "http://127.0.0.1:3333/proxy/"`, "AddOutputFilterByType DEFLATE text/plain", "Protocols h2 http/1.1", "SSLProtocol -all +TLSv1.2 +TLSv1.3",
	} {
		if !strings.Contains(c, want) {
			t.Errorf("apache config lacks %q:\n%s", want, c)
		}
	}
	if strings.Contains(c, "@") || strings.Contains(c, "ProxyPassMatch") || strings.Contains(c, "mod_unixd") {
		t.Errorf("mark left, PHP without a PHP server, or a module that was not asked for:\n%s", c)
	}
	p.PHP = 4444
	if c = apacheConfig(p); !strings.Contains(c, `ProxyPassMatch "^/(real/.*\.php)$" "fcgi://127.0.0.1:4444/tmp/x/www/$1"`) {
		t.Errorf("PHP route:\n%s", c)
	}
}

func TestNginxVersionDecidesTheHTTP2Directive(t *testing.T) {
	for _, c := range []struct {
		v       [3]int
		a, b, c int
		want    bool
	}{
		{[3]int{1, 24, 0}, 1, 25, 1, false}, {[3]int{1, 25, 0}, 1, 25, 1, false}, {[3]int{1, 25, 1}, 1, 25, 1, true},
		{[3]int{1, 30, 4}, 1, 25, 1, true}, {[3]int{2, 0, 0}, 1, 25, 1, true}, {[3]int{1, 18, 9}, 1, 19, 5, false},
	} {
		if got := atLeast(c.v, c.a, c.b, c.c); got != c.want {
			t.Errorf("atLeast(%v, %d.%d.%d) = %v", c.v, c.a, c.b, c.c, got)
		}
	}
}

func TestMedianResultTakesTheMiddleRunAndKeepsAllErrors(t *testing.T) {
	m := medianResult([]Result{{RPS: 300, Errors: 0}, {RPS: 100, Errors: 2}, {RPS: 200, Errors: 1}})
	if m.RPS != 200 || m.Errors != 3 {
		t.Errorf("median = %+v", m)
	}
	if got := medianResult([]Result{{RPS: 5}, {RPS: 9}}); got.RPS != 9 {
		t.Errorf("two runs: %+v", got)
	}
	if got := medianResult(nil); got.RPS != 0 {
		t.Errorf("none: %+v", got)
	}
}

func TestPrintVSShowsRatiosAndHidesThemWhenARunFailed(t *testing.T) {
	rep := VSReport{Servers: []VSServer{
		{Name: "lotus", Results: []Result{{Name: "a", RPS: 100, P99ms: 10}, {Name: "b", RPS: 100, P99ms: 10}}},
		{Name: "nginx", Results: []Result{{Name: "a", RPS: 200, P99ms: 5}, {Name: "b", RPS: 200, P99ms: 5, Errors: 1}}},
	}}
	var out bytes.Buffer
	printVS(&out, rep)
	lines := strings.Split(out.String(), "\n")
	if !strings.Contains(lines[1], "2.00x") || !strings.Contains(lines[1], "0.50x") {
		t.Errorf("ratios: %q", lines[1])
	}
	if strings.Contains(lines[2], "2.00x") {
		t.Errorf("a row with errors shows a ratio: %q", lines[2])
	}
}

func TestFindProgramSaysWhatIsMissing(t *testing.T) {
	if _, err := findProgram("/no/such/program"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("given but missing: %v", err)
	}
	if _, err := findProgram("", "definitely-not-a-program-xyz"); err == nil || !strings.Contains(err.Error(), "install it") {
		t.Errorf("missing: %v", err)
	}
	dir := t.TempDir()
	f := filepath.Join(dir, "p")
	if err := os.WriteFile(f, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	if got, err := findProgram(f); err != nil || got != f {
		t.Errorf("given: %q %v", got, err)
	}
}

// stopChild ends the process it is given and no other one.
func TestStopChildEndsOnlyItsOwnProcess(t *testing.T) {
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("no sleep program")
	}
	mine, other := exec.Command(sleep, "60"), exec.Command(sleep, "60")
	if err := mine.Start(); err != nil {
		t.Fatal(err)
	}
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Process.Kill(); _, _ = other.Process.Wait() }()
	start := time.Now()
	stopChild(mine)
	if time.Since(start) > 4*time.Second {
		t.Error("stopping took as long as the kill timeout")
	}
	if err := other.Process.Signal(syscallZero()); err != nil {
		t.Errorf("the other process was ended: %v", err)
	}
}

// Servers that answer differently must be caught before anything is measured.
func TestSameAnswersCatchesADifferentBody(t *testing.T) {
	mk := func(small string, gzip bool) (*VSServer, func()) {
		h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/small.txt":
				_, _ = w.Write([]byte(small))
			case "/medium.bin", "/proxy/x":
				_, _ = w.Write([]byte("same"))
			case "/text.txt":
				if gzip {
					w.Header().Set("Content-Encoding", "gzip")
				}
				_, _ = w.Write([]byte("text"))
			default:
				http.Error(w, "other words on every server", 404)
			}
		})
		plain, secure := httptest.NewServer(h), httptest.NewTLSServer(h)
		return &VSServer{Name: "x", base: plain.URL, tls: secure.URL}, func() { plain.Close(); secure.Close() }
	}
	a, closeA := mk("one", true)
	defer closeA()
	b, closeB := mk("one", true)
	defer closeB()
	if msg := sameAnswers(a, b); msg != "" {
		t.Errorf("equal servers differ: %s", msg)
	}
	c, closeC := mk("two", true)
	defer closeC()
	if msg := sameAnswers(a, c); !strings.Contains(msg, "static-1k") {
		t.Errorf("a different body was not caught: %q", msg)
	}
	d, closeD := mk("one", false)
	defer closeD()
	if msg := sameAnswers(a, d); !strings.Contains(msg, "static-gzip") {
		t.Errorf("a missing compression was not caught: %q", msg)
	}
}
