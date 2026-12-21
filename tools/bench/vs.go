package main

// Comparison with other web servers (docs/benchmarks.md, "Comparing with Nginx and Apache").
//
// LOTUS, Nginx and Apache all run at the same time, each from a private folder on loopback ports, serving the same
// files, the same stub backend and the same certificate. Every scenario is measured with the same client, one server
// after the other, several times round and round (so a drift of the machine hits all of them), and the median is
// reported. Nothing needs root: nothing is installed, no system service is touched, and only the processes started
// here are stopped.

import (
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type vsOptions struct {
	Lotus                string
	Servers              []string // nginx, apache
	Nginx, Apache        string   // programs ("" looks on PATH)
	ApacheModules        string
	Connections, Repeats int
	Duration, Warmup     time.Duration
	PHPCGI, JSON         string
}

// vsScenarios are the requests every server answers the same way. They name files and routes that exist on all
// of them (LOTUS's `/ping` route has no equal elsewhere, so the small file stands in for it).
var vsScenarios = []Scenario{
	{Name: "static-1k", Path: "/small.txt", Note: "a 1 KiB file"},
	{Name: "static-100k", Path: "/medium.bin", Note: "a 100 KiB file that does not compress"},
	{Name: "static-gzip", Path: "/text.txt", Header: map[string]string{"Accept-Encoding": "gzip"}, Note: "a 100 KiB text file, compressed on the fly (level 5 everywhere)"},
	{Name: "proxy", Path: "/proxy/x", Note: "a proxied 1 KiB answer"},
	{Name: "not-found", Path: "/no/such/file", Note: "a 404 for a file that doesn't exist"},
	{Name: "tls-static-1k", Path: "/small.txt", Secure: true, Note: "a 1 KiB file over TLS and HTTP/1.1, connections reused"},
	{Name: "tls-handshake", Path: "/small.txt", Secure: true, NewConn: true, Note: "a 1 KiB file over TLS, a new connection and handshake for every request"},
	{Name: "h2-static-1k", Path: "/small.txt", Secure: true, H2: true, Note: "a 1 KiB file over HTTP/2: one connection, the workers' requests are streams"},
	{Name: "h2-static-100k", Path: "/medium.bin", Secure: true, H2: true, Note: "a 100 KiB file over HTTP/2"},
	{Name: "php-real", Path: "/real/hello.php", NeedsPHP: true, Note: "a real php-cgi (4 processes) printing 1 KiB: PHP's own cost included"},
}

// VSServer is one server in the comparison.
type VSServer struct {
	Name    string   `json:"name"`
	Version string   `json:"version"`
	Results []Result `json:"results"`

	base, tls string
	stop      func()
}

// VSReport is a whole comparison run.
type VSReport struct {
	Machine         Machine    `json:"machine"`
	Connections     int        `json:"connections"`
	DurationSeconds float64    `json:"duration_seconds"`
	Repeats         int        `json:"repeats"`
	Servers         []VSServer `json:"servers"`
}

var errNotFound = errors.New("program not found")

func runVS(o vsOptions, stdout, stderr io.Writer) int {
	if o.Repeats < 1 {
		o.Repeats = 1
	}
	env, err := startEnv(o.Lotus)
	if err != nil {
		fmt.Fprintln(stderr, "bench:", err)
		return 1
	}
	defer env.stop()
	lotus := &VSServer{Name: "lotus", Version: machine(o.Lotus).Lotus, base: env.baseURL, tls: env.tlsURL}
	servers := []*VSServer{lotus}
	code := 0

	phpPort := 0
	if o.PHPCGI != "" {
		stop, port, err := startPHPFastCGI(o.PHPCGI, env.dir)
		if err != nil {
			fmt.Fprintln(stderr, "bench: php-cgi for the other servers:", err)
			o.PHPCGI = ""
		} else {
			defer stop()
			phpPort = port
		}
	}
	for _, name := range o.Servers {
		var s *VSServer
		var err error
		switch strings.ToLower(strings.TrimSpace(name)) {
		case "nginx":
			s, err = startNginx(o.Nginx, env, phpPort)
		case "apache":
			s, err = startApache(o.Apache, o.ApacheModules, env, phpPort)
		case "":
			continue
		default:
			fmt.Fprintf(stderr, "bench: -vs knows nginx and apache, not %q\n", name)
			return 1
		}
		switch {
		case errors.Is(err, errNotFound):
			fmt.Fprintf(stderr, "bench: %s is skipped: %v\n", name, err)
			continue
		case err != nil:
			fmt.Fprintf(stderr, "bench: %s did not start: %v\n", name, err)
			code = 2
			continue
		}
		defer s.stop()
		servers = append(servers, s)
	}
	if len(servers) == 1 {
		fmt.Fprintln(stderr, "bench: there is no other server to compare with (install nginx or Apache, or give -nginx / -apache)")
		return 1
	}

	// The same answer from every server, or the numbers mean nothing.
	for i := 1; i < len(servers); i++ {
		if msg := sameAnswers(lotus, servers[i]); msg != "" {
			fmt.Fprintf(stderr, "bench: %s does not answer like LOTUS (%s): left out\n", servers[i].Name, msg)
			servers[i].stop()
			servers = append(servers[:i], servers[i+1:]...)
			i--
			code = 2
		}
	}
	if len(servers) == 1 {
		return 2
	}

	var chosen []Scenario
	for _, sc := range vsScenarios {
		if sc.NeedsPHP && o.PHPCGI == "" {
			continue
		}
		chosen = append(chosen, sc)
	}
	runs := map[string]map[string][]Result{}
	for _, s := range servers {
		runs[s.Name] = map[string][]Result{}
	}
	for _, sc := range chosen {
		for r := 0; r < o.Repeats; r++ {
			for _, s := range servers {
				base := s.base
				if sc.Secure {
					base = s.tls
				}
				runs[s.Name][sc.Name] = append(runs[s.Name][sc.Name], measure(base, sc, o.Connections, o.Warmup, o.Duration))
			}
		}
	}
	rep := VSReport{Machine: machine(o.Lotus), Connections: o.Connections, DurationSeconds: o.Duration.Seconds(), Repeats: o.Repeats}
	for _, s := range servers {
		for _, sc := range chosen {
			s.Results = append(s.Results, medianResult(runs[s.Name][sc.Name]))
		}
		rep.Servers = append(rep.Servers, *s)
	}
	printVS(stdout, rep)
	for _, s := range rep.Servers {
		for _, r := range s.Results {
			if r.Errors > 0 {
				fmt.Fprintf(stderr, "bench: %s on %s had %d errors; that row is not trustworthy\n", r.Name, s.Name, r.Errors)
				code = 2
			}
		}
	}
	if o.JSON != "" {
		data, _ := json.MarshalIndent(rep, "", "  ")
		if err := os.WriteFile(o.JSON, append(data, '\n'), 0o644); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
	}
	return code
}

// medianResult is the run with the median requests per second; errors of all runs are added up.
func medianResult(rs []Result) Result {
	if len(rs) == 0 {
		return Result{}
	}
	errs := 0
	for _, r := range rs {
		errs += r.Errors
	}
	sorted := append([]Result(nil), rs...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].RPS < sorted[j].RPS })
	m := sorted[len(sorted)/2]
	m.Errors = errs
	return m
}

// printVS writes the table: LOTUS first, then each server with how it compares (its value divided by LOTUS's).
func printVS(w io.Writer, rep VSReport) {
	lotus := rep.Servers[0]
	fmt.Fprintf(w, "%-16s", "scenario")
	for i, s := range rep.Servers {
		if i == 0 {
			fmt.Fprintf(w, " | %-26s", s.Name+" req/s  p99 ms")
		} else {
			fmt.Fprintf(w, " | %-36s", s.Name+" req/s  p99 ms  req/s x  p99 x")
		}
	}
	fmt.Fprintln(w)
	for i, base := range lotus.Results {
		fmt.Fprintf(w, "%-16s | %10.0f %9.2f ", base.Name, base.RPS, base.P99ms)
		for _, s := range rep.Servers[1:] {
			r := s.Results[i]
			ok := base.Errors == 0 && r.Errors == 0 && base.RPS > 0
			if !ok {
				fmt.Fprintf(w, "| %10.0f %9.2f %8s %7s ", r.RPS, r.P99ms, "-", "-")
				continue
			}
			fmt.Fprintf(w, "| %10.0f %9.2f %7.2fx %6.2fx ", r.RPS, r.P99ms, r.RPS/base.RPS, ratio(r.P99ms, base.P99ms))
		}
		fmt.Fprintln(w)
	}
	fmt.Fprintln(w, "\nx = the other server's value divided by LOTUS's: req/s above 1 means it served more; p99 above 1 means it was slower.")
}

func ratio(a, b float64) float64 {
	if b == 0 {
		return 0
	}
	return a / b
}

// sameAnswers fetches each scenario's URL from both servers and says what differs: the status, the body (a hash)
// and whether it was compressed. "" means they answer the same way.
func sameAnswers(a, b *VSServer) string {
	for _, sc := range vsScenarios {
		if sc.NeedsPHP {
			continue
		}
		x, errx := fetchOnce(a, sc)
		y, erry := fetchOnce(b, sc)
		if errx != nil || erry != nil {
			return fmt.Sprintf("%s: %v %v", sc.Name, errx, erry)
		}
		if x != y {
			return fmt.Sprintf("%s: LOTUS %s, %s %s", sc.Name, x, b.Name, y)
		}
	}
	return ""
}

func fetchOnce(s *VSServer, sc Scenario) (string, error) {
	base, host := s.base, "bench.test"
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DisableCompression: true, DisableKeepAlives: true}}
	if sc.Secure {
		base, host = s.tls, secureHost
		client.Transport = &http.Transport{DisableCompression: true, DisableKeepAlives: true, TLSClientConfig: &tls.Config{InsecureSkipVerify: true, ServerName: secureHost}} //nolint:gosec // the bench servers' own certificate
	}
	req, _ := http.NewRequest(http.MethodGet, base+sc.Path, nil)
	req.Host = host
	for k, v := range sc.Header {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(body)
	enc := resp.Header.Get("Content-Encoding")
	if enc != "" { // two compressors give two different, equally good bodies: only the fact is compared
		return fmt.Sprintf("status %d, encoding %q", resp.StatusCode, enc), nil
	}
	if resp.StatusCode != 200 { // each server has its own error page: only the status is compared
		return fmt.Sprintf("status %d", resp.StatusCode), nil
	}
	return fmt.Sprintf("status 200, %d bytes, sha256 %s", len(body), hex.EncodeToString(sum[:8])), nil
}

// ---- the programs ----

// findProgram is the program given, else the first of names on PATH.
func findProgram(given string, names ...string) (string, error) {
	if given != "" {
		if _, err := os.Stat(given); err != nil {
			return "", fmt.Errorf("%w: %s", errNotFound, given)
		}
		return given, nil
	}
	for _, n := range names {
		if p, err := exec.LookPath(n); err == nil {
			return p, nil
		}
		for _, dir := range []string{"/usr/sbin", "/usr/local/sbin", "/usr/local/nginx/sbin", "/opt/homebrew/bin"} {
			p := filepath.Join(dir, n)
			if st, err := os.Stat(p); err == nil && !st.IsDir() {
				return p, nil
			}
		}
	}
	return "", fmt.Errorf("%w: %s (install it, or give its path)", errNotFound, strings.Join(names, " or "))
}

// startChild starts a program and waits until base answers 200 for /small.txt, or it stops.
func startChild(bin string, args []string, env []string, base string, logPath string) (*exec.Cmd, error) {
	cmd := exec.Command(bin, args...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	cmd.Env = append(os.Environ(), env...)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-exited:
			msg := strings.TrimSpace(out.String())
			if b, err := os.ReadFile(logPath); err == nil {
				msg += " " + tail(string(b), 400)
			}
			return nil, fmt.Errorf("it stopped at once: %s", msg)
		default:
		}
		req, _ := http.NewRequest(http.MethodGet, base+"/small.txt", nil)
		req.Host = "bench.test"
		if resp, err := http.DefaultClient.Do(req); err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode == 200 {
				return cmd, nil
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	stopChild(cmd)
	return nil, fmt.Errorf("it did not answer within 15 seconds: %s", strings.TrimSpace(out.String()))
}

func tail(s string, n int) string {
	if len(s) > n {
		return s[len(s)-n:]
	}
	return s
}

// stopChild ends the process this program started (and only it): SIGTERM, then a kill after 5 seconds.
func stopChild(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	done := make(chan struct{})
	go func() { _, _ = cmd.Process.Wait(); close(done) }()
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		_ = cmd.Process.Kill()
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		_ = cmd.Process.Kill()
		<-done
	}
}

// startPHPFastCGI runs the real php-cgi as a FastCGI server (4 workers) for Nginx and Apache.
func startPHPFastCGI(phpCGI, dir string) (stop func(), port int, err error) {
	port, err = freePort()
	if err != nil {
		return nil, 0, err
	}
	cmd := exec.Command(phpCGI, "-b", fmt.Sprintf("127.0.0.1:%d", port))
	cmd.Env = append(os.Environ(), "PHP_FCGI_CHILDREN=4", "PHP_FCGI_MAX_REQUESTS=0")
	if err := cmd.Start(); err != nil {
		return nil, 0, err
	}
	time.Sleep(500 * time.Millisecond)
	return func() { stopChild(cmd) }, port, nil
}

const mimeTypes = "types {\n    text/plain txt;\n    application/octet-stream bin;\n}\n"

// ---- Nginx ----

var nginxVersionRe = regexp.MustCompile(`nginx/(\d+)\.(\d+)\.(\d+)`)

// nginxVersion reads "nginx version: nginx/1.24.0" (printed on stderr by -v).
func nginxVersion(bin string) (string, [3]int) {
	out, _ := exec.Command(bin, "-v").CombinedOutput()
	m := nginxVersionRe.FindStringSubmatch(string(out))
	if m == nil {
		return strings.TrimSpace(string(out)), [3]int{}
	}
	var v [3]int
	for i := 0; i < 3; i++ {
		v[i], _ = strconv.Atoi(m[i+1])
	}
	return "nginx/" + m[1] + "." + m[2] + "." + m[3], v
}

func atLeast(v [3]int, a, b, c int) bool {
	if v[0] != a {
		return v[0] > a
	}
	if v[1] != b {
		return v[1] > b
	}
	return v[2] >= c
}

// vsPaths is what the generated configurations need.
type vsPaths struct {
	Dir, WWW, Cert, Key string // Dir is the server's own folder
	Port, TLSPort       int
	Backend, PHP        int // the stub backend; the FastCGI server (0: none)
	CPUs                int
	NginxHTTP2Directive bool // nginx 1.25.1 and later: "http2 on;" instead of a listen parameter
	ModuleDir           string
	Modules             []string // Apache: the modules to load (the ones built in are left out)
}

func nginxConfig(p vsPaths) string {
	listenTLS, http2 := "ssl http2", ""
	if p.NginxHTTP2Directive {
		listenTLS, http2 = "ssl", "        http2 on;\n"
	}
	php := ""
	if p.PHP > 0 {
		php = `        location ~ ^/real/.*\.php$ {
            fastcgi_pass 127.0.0.1:@PHP@;
            fastcgi_param SCRIPT_FILENAME $document_root$fastcgi_script_name;
            fastcgi_param REQUEST_METHOD $request_method;
            fastcgi_param QUERY_STRING $query_string;
            fastcgi_param SERVER_PROTOCOL $server_protocol;
            fastcgi_param REDIRECT_STATUS 200;
        }
`
	}
	conf := `worker_processes @CPUS@;
pid @DIR@/nginx.pid;
error_log @DIR@/error.log warn;
events {
    worker_connections 4096;
}
http {
    include @DIR@/mime.types;
    access_log off;
    sendfile on;
    tcp_nopush on;
    keepalive_timeout 75s;
    keepalive_requests 1000000;
    client_body_temp_path @DIR@/tmp/client;
    proxy_temp_path @DIR@/tmp/proxy;
    fastcgi_temp_path @DIR@/tmp/fastcgi;
    uwsgi_temp_path @DIR@/tmp/uwsgi;
    scgi_temp_path @DIR@/tmp/scgi;
    gzip on;
    gzip_types text/plain;
    gzip_min_length 1024;
    gzip_comp_level 5;
    upstream stub {
        server 127.0.0.1:@BACKEND@;
        keepalive 64;
    }
    server {
        listen 127.0.0.1:@PORT@;
        server_name bench.test;
        root @WWW@;
        location /proxy/ {
            proxy_pass http://stub;
            proxy_http_version 1.1;
            proxy_set_header Connection "";
        }
` + php + `    }
    server {
        listen 127.0.0.1:@TPORT@ ` + listenTLS + `;
` + http2 + `        server_name secure.bench.test;
        root @WWW@;
        ssl_certificate @CERT@;
        ssl_certificate_key @KEY@;
        ssl_protocols TLSv1.2 TLSv1.3;
        ssl_session_cache shared:SSL:10m;
    }
}
`
	return p.fill(conf)
}

// fill puts the values into a template written with @NAME@ marks (the configurations are full of braces and
// percent signs, which would make Sprintf unreadable).
func (p vsPaths) fill(t string) string {
	return strings.NewReplacer(
		"@DIR@", filepath.ToSlash(p.Dir), "@WWW@", filepath.ToSlash(p.WWW), "@CERT@", filepath.ToSlash(p.Cert), "@KEY@", filepath.ToSlash(p.Key),
		"@PORT@", strconv.Itoa(p.Port), "@TPORT@", strconv.Itoa(p.TLSPort), "@BACKEND@", strconv.Itoa(p.Backend), "@PHP@", strconv.Itoa(p.PHP),
		"@CPUS@", strconv.Itoa(p.CPUs), "@MODS@", filepath.ToSlash(p.ModuleDir),
	).Replace(t)
}

func startNginx(given string, env *env, phpPort int) (*VSServer, error) {
	bin, err := findProgram(given, "nginx")
	if err != nil {
		return nil, err
	}
	version, v := nginxVersion(bin)
	dir := filepath.Join(env.dir, "nginx")
	for _, d := range []string{"tmp"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
			return nil, err
		}
	}
	port, err := freePort()
	if err != nil {
		return nil, err
	}
	tport, err := freePort()
	if err != nil {
		return nil, err
	}
	p := vsPaths{Dir: dir, WWW: env.www, Cert: env.certPath, Key: env.keyPath, Port: port, TLSPort: tport, Backend: env.backendPort, PHP: phpPort,
		CPUs: runtime.NumCPU(), NginxHTTP2Directive: atLeast(v, 1, 25, 1)}
	conf := filepath.Join(dir, "nginx.conf")
	if err := os.WriteFile(filepath.Join(dir, "mime.types"), []byte(mimeTypes), 0o644); err != nil {
		return nil, err
	}
	if err := os.WriteFile(conf, []byte(nginxConfig(p)), 0o644); err != nil {
		return nil, err
	}
	args := []string{"-p", dir, "-c", conf, "-g", "daemon off;"}
	if atLeast(v, 1, 19, 5) {
		args = append(args, "-e", filepath.Join(dir, "error.log")) // the compiled-in log folder is usually not ours to write
	}
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	cmd, err := startChild(bin, args, nil, base, filepath.Join(dir, "error.log"))
	if err != nil {
		return nil, err
	}
	return &VSServer{Name: "nginx", Version: version, base: base, tls: fmt.Sprintf("https://127.0.0.1:%d", tport), stop: func() { stopChild(cmd) }}, nil
}

// ---- Apache ----

func apacheModuleDir(given string) string {
	if given != "" {
		return given
	}
	for _, d := range []string{"/usr/lib/apache2/modules", "/usr/lib64/httpd/modules", "/usr/lib/httpd/modules", "/usr/libexec/apache2", "/usr/local/libexec/apache24", "/opt/homebrew/opt/httpd/lib/httpd/modules"} {
		if st, err := os.Stat(d); err == nil && st.IsDir() {
			return d
		}
	}
	return ""
}

func apacheConfig(p vsPaths) string {
	var b strings.Builder
	for _, m := range p.Modules {
		fmt.Fprintf(&b, "LoadModule %s_module @MODS@/mod_%s.so\n", m, m)
	}
	php := ""
	if p.PHP > 0 {
		php = "    ProxyPassMatch \"^/(real/.*\\.php)$\" \"fcgi://127.0.0.1:@PHP@@WWW@/$1\"\n"
	}
	conf := `ServerRoot "@DIR@"
ServerName localhost
PidFile "@DIR@/apache.pid"
DefaultRuntimeDir "@DIR@/run"
ErrorLog "@DIR@/error.log"
LogLevel warn
TypesConfig "@DIR@/mime.types.apache"
` + b.String() + `Listen 127.0.0.1:@PORT@
Listen 127.0.0.1:@TPORT@
ServerLimit 8
StartServers 8
ThreadLimit 64
ThreadsPerChild 64
MaxRequestWorkers 512
MinSpareThreads 64
MaxSpareThreads 512
MaxConnectionsPerChild 0
KeepAlive On
MaxKeepAliveRequests 0
KeepAliveTimeout 75
EnableSendfile On
HostnameLookups Off
DeflateCompressionLevel 5
SSLSessionCache "shmcb:@DIR@/ssl_scache(512000)"
<Directory "@WWW@">
    Options None
    AllowOverride None
    Require all granted
</Directory>
<VirtualHost 127.0.0.1:@PORT@>
    ServerName bench.test
    DocumentRoot "@WWW@"
    AddOutputFilterByType DEFLATE text/plain
    ProxyPass "/proxy/" "http://127.0.0.1:@BACKEND@/proxy/"
` + php + `</VirtualHost>
<VirtualHost 127.0.0.1:@TPORT@>
    ServerName secure.bench.test
    DocumentRoot "@WWW@"
    SSLEngine on
    SSLCertificateFile "@CERT@"
    SSLCertificateKeyFile "@KEY@"
    SSLProtocol -all +TLSv1.2 +TLSv1.3
    Protocols h2 http/1.1
</VirtualHost>
`
	return p.fill(conf)
}

// apacheModulesToLoad lists what the configuration needs and the program does not already have built in
// (`apache2 -l`; Debian builds in unixd, some systems also authz_core and others). A module that is neither built in
// nor a file in modDir is an error: the comparison needs it.
func apacheModulesToLoad(bin, modDir string, php bool) ([]string, error) {
	need := []string{"mpm_event", "unixd", "authz_core", "mime", "filter", "deflate", "proxy", "proxy_http", "ssl", "socache_shmcb", "http2"}
	if php {
		need = append(need, "proxy_fcgi")
	}
	out, _ := exec.Command(bin, "-l").Output()
	builtIn := map[string]bool{}
	for _, m := range regexp.MustCompile(`mod_(\w+)\.c`).FindAllStringSubmatch(string(out), -1) {
		builtIn[m[1]] = true
	}
	var load []string
	for _, m := range need {
		if builtIn[m] {
			continue
		}
		if _, err := os.Stat(filepath.Join(modDir, "mod_"+m+".so")); err != nil {
			return nil, fmt.Errorf("the Apache module %s is missing (not built in, and no mod_%s.so in %s)", m, m, modDir)
		}
		load = append(load, m)
	}
	return load, nil
}

func startApache(given, modules string, env *env, phpPort int) (*VSServer, error) {
	bin, err := findProgram(given, "apache2", "httpd")
	if err != nil {
		return nil, err
	}
	modDir := apacheModuleDir(modules)
	if modDir == "" {
		return nil, fmt.Errorf("%w: Apache's modules folder (give -apache-modules)", errNotFound)
	}
	load, err := apacheModulesToLoad(bin, modDir, phpPort > 0)
	if err != nil {
		return nil, err
	}
	out, _ := exec.Command(bin, "-v").CombinedOutput()
	version := "apache"
	if m := regexp.MustCompile(`Apache/[\d.]+`).FindString(string(out)); m != "" {
		version = m
	}
	dir := filepath.Join(env.dir, "apache")
	if err := os.MkdirAll(filepath.Join(dir, "run"), 0o755); err != nil {
		return nil, err
	}
	port, err := freePort()
	if err != nil {
		return nil, err
	}
	tport, err := freePort()
	if err != nil {
		return nil, err
	}
	p := vsPaths{Dir: dir, WWW: env.www, Cert: env.certPath, Key: env.keyPath, Port: port, TLSPort: tport, Backend: env.backendPort, PHP: phpPort, CPUs: runtime.NumCPU(), ModuleDir: modDir, Modules: load}
	conf := filepath.Join(dir, "httpd.conf")
	if err := os.WriteFile(filepath.Join(dir, "mime.types.apache"), []byte("text/plain txt\napplication/octet-stream bin\n"), 0o644); err != nil {
		return nil, err
	}
	if err := os.WriteFile(conf, []byte(apacheConfig(p)), 0o644); err != nil {
		return nil, err
	}
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	cmd, err := startChild(bin, []string{"-f", conf, "-DFOREGROUND"}, nil, base, filepath.Join(dir, "error.log"))
	if err != nil {
		return nil, err
	}
	return &VSServer{Name: "apache", Version: version, base: base, tls: fmt.Sprintf("https://127.0.0.1:%d", tport), stop: func() { stopChild(cmd) }}, nil
}
