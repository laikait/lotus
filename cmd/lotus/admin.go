package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"github.com/laikait/lotus/internal/admin"
	"github.com/laikait/lotus/internal/config"
	"github.com/laikait/lotus/internal/config/loader"
	"github.com/laikait/lotus/internal/config/model"
	"github.com/laikait/lotus/internal/handoff"
	"github.com/laikait/lotus/internal/phpinstall"
	"github.com/laikait/lotus/internal/server"
	"github.com/laikait/lotus/internal/sitefile"
)

// adminUsersPath is the users file of an admin block: its users_file, or admin-users.txt next to the main
// configuration file. A relative users_file is read from the same folder.
func adminUsersPath(cfgPath string, a *model.Admin) string {
	dir := filepath.Dir(cfgPath)
	if a == nil || a.UsersFile == "" {
		return filepath.Join(dir, "admin-users.txt")
	}
	if filepath.IsAbs(a.UsersFile) {
		return a.UsersFile
	}
	return filepath.Join(dir, a.UsersFile)
}

// maxAdminConns is how many connections the web admin accepts at once. The admin is on a public address after install,
// and the limits of the site listeners do not cover it: a client that opens connections and sends nothing must not
// be able to use up the sockets and memory of the server.
const maxAdminConns = 512

// limitListener returns a listener that accepts at most n connections at a time; further ones wait in the system's
// accept queue until one closes.
func limitListener(l net.Listener, n int) net.Listener {
	return &limitedListener{Listener: l, sem: make(chan struct{}, n), done: make(chan struct{})}
}

type limitedListener struct {
	net.Listener
	sem      chan struct{}
	done     chan struct{} // closed by Close: an Accept that waits for a free slot gives up
	doneOnce sync.Once
}

func (l *limitedListener) Close() error {
	l.doneOnce.Do(func() { close(l.done) })
	return l.Listener.Close()
}

func (l *limitedListener) Accept() (net.Conn, error) {
	select {
	case l.sem <- struct{}{}:
	case <-l.done:
		return nil, net.ErrClosed
	}
	c, err := l.Listener.Accept()
	if err != nil {
		<-l.sem
		return nil, err
	}
	return &limitedConn{Conn: c, release: func() { <-l.sem }}, nil
}

type limitedConn struct {
	net.Conn
	once    sync.Once
	release func()
}

func (c *limitedConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.release)
	return err
}

// openAdmin prepares the web admin when the configuration has an admin block. It returns what to close on shutdown
// and the function that starts answering.
// The listener is opened here, so an address in use fails the start instead of leaving the admin silently off.
func (a *app) openAdmin(cfg *model.Config, in *handoff.Inherited) (io.Closer, func(), error) {
	ad := cfg.Admin
	if ad == nil {
		return nil, nil, nil
	}
	ln, err := in.Listener(handoff.KindAdmin, "", ad.Address) // the old process's socket, in an upgrade
	if err == nil && ln == nil {
		ln, err = net.Listen("tcp", ad.Address)
	}
	if err != nil {
		return nil, nil, err
	}
	a.admRaw, a.admAddr = ln, ad.Address
	ln = limitListener(ln, maxAdminConns)
	secure := false
	if ad.Certificate != "" {
		tc, err := adminTLSConfig(ad)
		if err == nil && ad.Domain != "" {
			domain := ad.Domain
			// Browsers that use the domain get the automatic certificate; every other visit gets the file's.
			tc.GetCertificate = func(h *tls.ClientHelloInfo) (*tls.Certificate, error) { return a.srv.AdminCertificate(domain, h) }
		}
		if err != nil {
			ln.Close()
			return nil, nil, err
		}
		ln = tls.NewListener(ln, tc)
		secure = true
	}
	users := admin.Users{Path: adminUsersPath(a.path, ad)}
	if list, err := users.List(); err != nil {
		ln.Close()
		return nil, nil, err
	} else if len(list) == 0 {
		a.log.Warn("the admin has no accounts: nobody can sign in", "users_file", users.Path, "fix", "run: lotus admin passwd NAME")
	}
	var restart func() error
	if canRestart() {
		restart = a.requestRestart
	}
	srv := admin.New(admin.Options{
		Restart: restart, Backend: a, Sites: &sitefile.Store{Config: a.path}, PHP: a.phpPools, PHPInstall: phpManager(filepath.Join(filepath.Dir(a.path), "php")), PHPRestart: a.srv.RestartPHPPool, Logs: a.logSources, Traffic: a.traffic, Upstreams: a.upstreamLive, Users: users, SessionTTL: ad.SessionTTL, Allow: ad.Allow, Secure: secure, Log: a.log, Audit: a.srv.Audit(),
	})
	scheme := "http"
	if secure {
		scheme = "https"
	}
	serve := func() {
		go func() {
			if err := srv.Serve(ln); err != nil {
				a.log.Error("the admin listener stopped", "error", err)
			}
		}()
		a.log.Info("admin ready", "url", scheme+"://"+ad.Address+"/")
	}
	return closerFunc(func() error {
		err := adminCloser{srv}.Close()
		ln.Close() // when Serve never ran
		return err
	}), serve, nil
}

// logSources lists the log files the admin may show: the Windows service's log, when it exists, the security audit
// log, and every site's access and error log that is written to a file. Sources are looked up by id, never by a path
// from the page.
func (a *app) logSources() []admin.LogSource {
	var out []admin.LogSource
	if p := serviceLogPath(); p != "" {
		if _, err := os.Stat(p); err == nil {
			out = append(out, admin.LogSource{ID: "service", Name: "Server log (service output)", Path: p})
		}
	}
	if p := a.srv.Config().AuditLog; p != "" {
		out = append(out, admin.LogSource{ID: "security-audit", Name: "Security audit log", Path: p})
	}
	for _, s := range a.srv.Config().Sites {
		if t := s.Logs.Access; !t.Off && t.Path != "" {
			out = append(out, admin.LogSource{ID: "site." + s.Name + ".access", Name: s.Name + " access log", Path: t.Path})
		}
		if t := s.Logs.Error; !t.Off && t.Path != "" {
			out = append(out, admin.LogSource{ID: "site." + s.Name + ".error", Name: s.Name + " error log", Path: t.Path})
		}
	}
	return out
}

// traffic reads the running totals of the server for the live traffic page.
func (a *app) traffic() admin.Traffic {
	snap := a.srv.Traffic()
	conv := func(s server.SiteTraffic) admin.SiteTraffic {
		return admin.SiteTraffic{
			Name: s.Name, Requests: s.Requests, Class: append([]uint64(nil), s.Class[:]...), Bytes: s.Bytes,
			RateLimited: s.RateLimited, LatencySeconds: s.LatencySum.Seconds(),
		}
	}
	out := admin.Traffic{
		TimeMS: snap.At.UnixMilli(), UptimeSeconds: snap.Uptime.Seconds(), Connections: snap.Connections,
		ConnectionLimit: snap.ConnectionLimit, Rejected: snap.Rejected, Dropped: snap.Dropped,
		Classes: server.ClassNames(), Sites: make([]admin.SiteTraffic, 0, len(snap.Sites)), Unrouted: conv(snap.Unrouted),
	}
	for _, s := range snap.Sites {
		out.Sites = append(out.Sites, conv(s))
	}
	return out
}

// upstreamLive gives the admin's Upstreams page the state of every running backend.
func (a *app) upstreamLive() map[string][]admin.BackendLive {
	status := a.srv.UpstreamStatus()
	out := make(map[string][]admin.BackendLive, len(status))
	for name, list := range status {
		for _, b := range list {
			out[name] = append(out[name], admin.BackendLive{Address: b.Address, Healthy: b.Healthy, Checked: b.Checked, Probing: b.Probing, Active: b.Active, Requests: b.Requests, Failures: b.Failures})
		}
	}
	return out
}

// phpPools describes the managed php-cgi pools for the admin's PHP page.
func (a *app) phpPools() []admin.PHPPool {
	infos := a.srv.PHPPools()
	out := make([]admin.PHPPool, 0, len(infos))
	for _, i := range infos {
		out = append(out, admin.PHPPool{Name: i.Name, Command: i.Command, Processes: i.Processes, Alive: i.Alive, Restarts: i.Restarts})
	}
	return out
}

type adminCloser struct{ s *admin.Server }

func (c adminCloser) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return c.s.Shutdown(ctx)
}

func cmdAdmin(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: lotus admin <enable|passwd|users|cert|token> [options]")
		return exitUsage
	}
	switch args[0] {
	case "enable":
		return cmdAdminEnable(args[1:], stdout, stderr)
	case "passwd":
		return cmdAdminPasswd(args[1:], stdout, stderr)
	case "users":
		return cmdAdminUsers(args[1:], stdout, stderr)
	case "cert":
		return cmdAdminCert(args[1:], stdout, stderr)
	case "token":
		return cmdAdminToken(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "lotus admin: unknown subcommand %q\n\nsubcommands: enable, passwd, users, cert, token\n", args[0])
		return exitUsage
	}
}

// cmdAdminEnable turns the web admin on: it writes the admin settings into the managed server file
// (sites.d/00-lotus-server.conf), where the Settings page of the admin can change them. The installer runs it, so that
// the main configuration file holds no admin block.
func cmdAdminEnable(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("lotus admin enable", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfg := fs.String("config", defaultConfigPath(), "main configuration file")
	address := fs.String("address", "127.0.0.1:7080", "address of the web admin (host:port); off this computer it needs a certificate, set on the Settings page")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: lotus admin enable [--address HOST:PORT] [--config FILE]")
		fs.PrintDefaults()
	}
	if err := fs.Parse(reorderFlags(args)); err != nil {
		return exitUsage
	}
	if fs.NArg() != 0 {
		fs.Usage()
		return exitUsage
	}
	store := &sitefile.Store{Config: *cfg}
	sp, editable, err := store.Server()
	if err != nil {
		return reportSiteError(stderr, err)
	}
	if !editable {
		return reportSiteError(stderr, sitefile.ErrServerFileByHand)
	}
	if v := store.SettingsView(); v.Source[sitefile.GroupAdmin] != "default" {
		where := "a configuration file"
		if v.Source[sitefile.GroupAdmin] == "managed" {
			where = "the server settings file"
		}
		fmt.Fprintf(stderr, "lotus: the web admin is set up already (in %s); change it on the Settings page, or in that file\n", where)
		return exitUsage
	}
	sp.Admin = &sitefile.AdminSpec{Address: *address}
	if _, err := store.SaveServer(sp); err != nil {
		return reportSiteError(stderr, err)
	}
	fmt.Fprintf(stdout, "web admin enabled on %s\n  settings: %s\nMake an account with: lotus admin passwd <name>\nApply it by restarting the LOTUS service.\n", *address, store.File(sitefile.ServerFile))
	return exitOK
}

// usersFileFlags adds --config and --users and returns a function that gives the users file.
func usersFileFlags(fs *flag.FlagSet) func() string {
	cfg := fs.String("config", defaultConfigPath(), "main configuration file (its admin block names the users file)")
	users := fs.String("users", "", "users file (default: from the admin block, or admin-users.txt next to the configuration)")
	return func() string {
		if *users != "" {
			return *users
		}
		return adminUsersPath(*cfg, adminBlockOf(*cfg))
	}
}

// adminBlockOf reads the admin block of a configuration file; any problem (no file, an invalid one) means "use the
// default users file".
func adminBlockOf(cfgPath string) *model.Admin {
	res, _ := config.Check(cfgPath, loader.Options{})
	if res == nil || res.Config == nil {
		return nil
	}
	return res.Config.Admin
}

func cmdAdminPasswd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("lotus admin passwd", flag.ContinueOnError)
	fs.SetOutput(stderr)
	usersPath := usersFileFlags(fs)
	role := fs.String("role", admin.RoleAdmin, "admin (may change things) or viewer (read only)")
	stdin := fs.Bool("password-stdin", false, "read the password from standard input (one line), for scripts")
	pwFile := fs.String("password-file", "", "read the password from the first line of this file (the installer uses it, then deletes the file)")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: lotus admin passwd [--role admin|viewer] [--password-stdin] [--config FILE] [--users FILE] <name>")
		fs.PrintDefaults()
	}
	if err := fs.Parse(reorderFlags(args)); err != nil {
		return exitUsage
	}
	if fs.NArg() != 1 {
		fs.Usage()
		return exitUsage
	}
	name := fs.Arg(0)
	if !admin.ValidName(name) {
		fmt.Fprintln(stderr, "lotus: the name may use letters, digits, dot, dash and underscore, and must start with a letter or digit")
		return exitUsage
	}

	var password string
	if *stdin || *pwFile != "" {
		src := io.Reader(os.Stdin)
		if *pwFile != "" {
			f, err := os.Open(*pwFile)
			if err != nil {
				fmt.Fprintf(stderr, "lotus: %v\n", err)
				return exitUsage
			}
			defer f.Close()
			src = f
		}
		raw, _ := io.ReadAll(io.LimitReader(src, 4096))
		password = firstLine(decodeText(raw))
		if password == "" {
			fmt.Fprintln(stderr, "lotus: no password on standard input")
			return exitUsage
		}
	} else {
		first, err := promptPassword(stderr, "Password for "+name+": ")
		if err != nil {
			fmt.Fprintf(stderr, "lotus: %v\n", err)
			return exitUsage
		}
		second, err := promptPassword(stderr, "Again: ")
		if err != nil {
			fmt.Fprintf(stderr, "lotus: %v\n", err)
			return exitUsage
		}
		if first != second {
			fmt.Fprintln(stderr, "lotus: the two passwords differ; nothing changed")
			return exitUsage
		}
		password = first
	}

	file := usersPath()
	if err := (admin.Users{Path: file}).Set(name, *role, password); err != nil {
		fmt.Fprintf(stderr, "lotus: %v\n", err)
		return exitUsage
	}
	fmt.Fprintf(stdout, "account %s (%s) saved in %s\nIt works at once; no reload is needed.\n", name, *role, file)
	return exitOK
}

func cmdAdminUsers(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("lotus admin users", flag.ContinueOnError)
	fs.SetOutput(stderr)
	usersPath := usersFileFlags(fs)
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	list, err := (admin.Users{Path: usersPath()}).List()
	if err != nil {
		fmt.Fprintf(stderr, "lotus: %v\n", err)
		return exitUsage
	}
	if len(list) == 0 {
		fmt.Fprintf(stdout, "no accounts in %s (make one with: lotus admin passwd NAME)\n", usersPath())
		return exitOK
	}
	for _, u := range list {
		fmt.Fprintf(stdout, "%s\t%s\n", u.Name, u.Role)
	}
	return exitOK
}

// decodeText turns what a shell piped in into text. Windows PowerShell 5.1 may pipe UTF-16 or put a byte order mark
// in front, which would make the password differ from the one typed in the sign-in form.
func decodeText(b []byte) string {
	switch {
	case len(b) >= 2 && b[0] == 0xFF && b[1] == 0xFE:
		b = b[2:]
		fallthrough
	case len(b) >= 2 && b[1] == 0 && b[0] != 0: // UTF-16LE without a mark
		units := make([]uint16, 0, len(b)/2)
		for i := 0; i+1 < len(b); i += 2 {
			units = append(units, uint16(b[i])|uint16(b[i+1])<<8)
		}
		return string(utf16.Decode(units))
	case len(b) >= 3 && b[0] == 0xEF && b[1] == 0xBB && b[2] == 0xBF:
		return string(b[3:])
	}
	return string(b)
}

// firstLine is the text up to the first line break.
func firstLine(s string) string {
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = s[:i]
	}
	return s
}

// promptPassword asks for a password without showing it, when standard input is a terminal.
func promptPassword(out io.Writer, prompt string) (string, error) {
	fmt.Fprint(out, prompt)
	restore := echoOff()
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	restore()
	fmt.Fprintln(out)
	if err != nil && line == "" {
		return "", fmt.Errorf("no password given")
	}
	return strings.TrimRight(line, "\r\n"), nil
}

// phpManager is the PHP installer of this system: official zips on Windows, the system's packages on Linux (other
// systems get the Linux one too, which reports that it is not supported there).
func phpManager(home string) admin.PHPInstaller {
	if runtime.GOOS == "windows" {
		return &phpinstall.Installer{Home: home, InstallDir: phpinstall.DefaultInstallDir()}
	}
	return &phpinstall.LinuxManager{Home: home}
}

// adminTLSConfig is the admin listener's TLS configuration: its certificate, and with client_auth required the
// check of client certificates against client_ca in the handshake (crypto/tls does it, for client authentication
// only; tickets are off so that every connection shows its certificate).
func adminTLSConfig(ad *model.Admin) (*tls.Config, error) {
	cert, err := tls.LoadX509KeyPair(ad.Certificate, ad.CertificateKey)
	if err != nil {
		return nil, fmt.Errorf("admin certificate: %w", err)
	}
	tc := &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12, NextProtos: []string{"h2", "http/1.1"}}
	if ad.ClientAuth == "required" {
		pool, err := adminClientPool(ad.ClientCA)
		if err != nil {
			return nil, err
		}
		tc.ClientAuth, tc.ClientCAs, tc.SessionTicketsDisabled = tls.RequireAndVerifyClientCert, pool, true
	}
	return tc, nil
}

// adminClientPool reads the authorities of admin { client_ca }: only certificates that are CAs count, at least one is needed.
func adminClientPool(files []string) (*x509.CertPool, error) {
	pool := x509.NewCertPool()
	n := 0
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			return nil, fmt.Errorf("admin client_ca: %w", err)
		}
		for {
			var block *pem.Block
			block, data = pem.Decode(data)
			if block == nil {
				break
			}
			if block.Type != "CERTIFICATE" {
				continue
			}
			cert, err := x509.ParseCertificate(block.Bytes)
			if err != nil {
				return nil, fmt.Errorf("admin client_ca %s: %w", f, err)
			}
			if !cert.IsCA {
				return nil, fmt.Errorf("admin client_ca %s: %q is not a certificate authority (basic constraints CA is false)", f, cert.Subject.CommonName)
			}
			pool.AddCert(cert)
			n++
		}
	}
	if n == 0 {
		return nil, fmt.Errorf("admin client_ca: no certificate found in %v", files)
	}
	return pool, nil
}
