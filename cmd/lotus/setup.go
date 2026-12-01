package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/laikait/lotus/internal/admin"
	"github.com/laikait/lotus/internal/sitefile"
)

// defaultAdminAddress is where `lotus setup` puts the web admin: every address of this computer, port 7080, over
// HTTPS with a certificate that LOTUS makes. The admin refuses plain HTTP off the loopback address.
const defaultAdminAddress = "0.0.0.0:7080"

const setupUsage = `usage: lotus setup [options]

Makes the first web admin account and turns the web admin on, at an address other computers can reach (default
0.0.0.0:7080), over HTTPS with a self-signed certificate that it makes. Run it once, after the first listener exists.
On Linux run it as the service account: sudo -u lotus lotus setup

  --config FILE        main configuration file (default: the standard path of this system)
  --username NAME      the account name (asked for when missing; "admin" is offered)
  --password-stdin     read the password from standard input (one line), for scripts
  --password-file F    read the password from the first line of file F
  --tty                ask on the controlling terminal, even when standard input is not one
  --address HOST:PORT  where the admin listens (default 0.0.0.0:7080)
  --cert-ip IP         add an address to the certificate (a public NAT address; repeat for more)
  --allow CIDR         only these networks may reach the admin (repeat for more; default: any)
  --no-tls             plain HTTP; only for a loopback address such as 127.0.0.1:7080
  --reconfigure        change an admin setup that exists already: only the options you give change, the
                       accounts and a certificate that exists stay
`

// echoRestore turns the terminal echo back on; it is set while a password is being read, so that an interrupt can
// do it before the process ends.
var (
	echoMu      sync.Mutex
	echoRestore func()
	// setupCritical is held while setup writes (the certificate, the account, the settings file): an interrupt waits for
	// it, so Ctrl+C never leaves the account saved without the admin block.
	setupCritical sync.Mutex
)

func setEchoRestore(f func()) {
	echoMu.Lock()
	echoRestore = f
	echoMu.Unlock()
}

func restoreEchoNow() {
	echoMu.Lock()
	f := echoRestore
	echoMu.Unlock()
	if f != nil {
		f()
	}
}

// writeFileReplace puts data in place of the file at path through a temporary file and a rename, so a failure never
// leaves a half-written file.
func writeFileReplace(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".restore-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := admin.ProtectFile(name); err != nil { // private before the hashes are written into it
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}

// addrInUse reports whether a bind failed because the address is taken (as opposed to not existing or not allowed).
func addrInUse(err error) bool {
	if errors.Is(err, syscall.EADDRINUSE) {
		return true
	}
	var errno syscall.Errno
	if errors.As(err, &errno) && errno == 10048 { // WSAEADDRINUSE
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "address already in use") || strings.Contains(msg, "only one usage of each socket address")
}

// splitCertNames splits the names of a certificate into its IP addresses and its host names.
func splitCertNames(all []string) (ips []net.IP, names []string) {
	for _, n := range all {
		if ip := net.ParseIP(n); ip != nil {
			ips = append(ips, ip)
		} else {
			names = append(names, n)
		}
	}
	return ips, names
}

// sameBind reports whether two listen addresses would collide: the same port and the same host, or either one on all
// addresses.
func sameBind(a, b string) bool {
	ah, ap, err1 := net.SplitHostPort(a)
	bh, bp, err2 := net.SplitHostPort(b)
	if err1 != nil || err2 != nil {
		return false
	}
	ai, err1 := strconv.Atoi(ap)
	bi, err2 := strconv.Atoi(bp)
	if err1 != nil || err2 != nil || ai != bi { // "07080" and "7080" are the same port
		return false
	}
	wild := func(h string) bool {
		ip := net.ParseIP(strings.Trim(h, "[]"))
		return h == "" || (ip != nil && ip.IsUnspecified())
	}
	if wild(ah) || wild(bh) {
		return true
	}
	if x, y := net.ParseIP(strings.Trim(ah, "[]")), net.ParseIP(strings.Trim(bh, "[]")); x != nil && y != nil {
		return x.Equal(y) // 127.0.0.1 and ::ffff:127.0.0.1 are one address
	}
	return strings.EqualFold(ah, bh)
}

// stringList is a repeatable string flag.
type stringList []string

func (l *stringList) String() string     { return strings.Join(*l, ",") }
func (l *stringList) Set(v string) error { *l = append(*l, v); return nil }

// setupLock stops two `lotus setup` runs on one configuration from working at once (one could take away what the
// other just made). It is a file made with O_EXCL; one older than a quarter of an hour is a leftover and is replaced.
func setupLock(cfgPath string) (unlock func(), err error) {
	path := cfgPath + ".setup.lock"
	for attempt := 0; attempt < 2; attempt++ {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			fmt.Fprintf(f, "%d\n", os.Getpid())
			f.Close()
			return func() { _ = os.Remove(path) }, nil
		}
		if fi, serr := os.Stat(path); serr == nil && time.Since(fi.ModTime()) > 2*time.Hour {
			_ = os.Remove(path)
			continue
		}
		break
	}
	return nil, fmt.Errorf("another `lotus setup` or `lotus admin cert rotate` is running on this configuration (remove %s if it is not)", path)
}

// cmdSetup is `lotus setup`.
func cmdSetup(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("lotus setup", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgFlag := fs.String("config", defaultConfigPath(), "main configuration file")
	username := fs.String("username", "", "account name")
	stdin := fs.Bool("password-stdin", false, "read the password from standard input")
	pwFile := fs.String("password-file", "", "read the password from the first line of this file")
	tty := fs.Bool("tty", false, "ask on the controlling terminal")
	address := fs.String("address", defaultAdminAddress, "address of the web admin")
	noTLS := fs.Bool("no-tls", false, "plain HTTP (loopback only)")
	reconf := fs.Bool("reconfigure", false, "change an existing admin setup")
	var certIPs, allow stringList
	fs.Var(&certIPs, "cert-ip", "extra address for the certificate")
	fs.Var(&allow, "allow", "network that may reach the admin")
	fs.Usage = func() { fmt.Fprint(stderr, setupUsage) }
	if err := fs.Parse(reorderFlags(args)); err != nil {
		return exitUsage
	}
	if fs.NArg() != 0 {
		fs.Usage()
		return exitUsage
	}
	given := map[string]bool{} // the options that were really given: a reconfigure changes only those
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })

	// Paths are absolute from here on: the settings file refuses a relative certificate path.
	cfg, err := filepath.Abs(*cfgFlag)
	if err != nil {
		fmt.Fprintf(stderr, "lotus: %v\n", err)
		return exitUsage
	}

	// 1. what to set up, checked before anything is asked or written
	var extra []net.IP
	for _, s := range certIPs {
		ip := net.ParseIP(strings.TrimSpace(s))
		if ip == nil {
			fmt.Fprintf(stderr, "lotus: --cert-ip %q is not an IP address\n", s)
			return exitUsage
		}
		extra = append(extra, ip)
	}
	for _, c := range allow {
		if strings.EqualFold(strings.TrimSpace(c), "any") {
			continue
		}
		pfx, err := netip.ParsePrefix(strings.TrimSpace(c))
		if err != nil {
			fmt.Fprintf(stderr, "lotus: --allow %q is not a network such as 203.0.113.0/24\n", c)
			return exitUsage
		}
		if pfx.Addr().Is4In6() {
			fmt.Fprintf(stderr, "lotus: --allow %q is an IPv4 network written as IPv6 and would match nothing: write it as IPv4, for example 192.0.2.0/24\n", c)
			return exitUsage
		}
	}
	unlock, err := setupLock(cfg)
	if err != nil {
		fmt.Fprintf(stderr, "lotus: %v\n", err)
		return exitUsage
	}
	defer unlock()
	// One handler for the whole run (the username prompt too): Ctrl+C turns the echo back on, lets go of the lock and
	// ends the process with 130. It is registered before any prompt and stopped, joined, before this function returns.
	sig := make(chan os.Signal, 1)
	stopped := make(chan struct{})
	signal.Notify(sig, os.Interrupt)
	go func() {
		select {
		case <-sig:
			setupCritical.Lock() // not in the middle of the write phase: wait until it has finished or rolled back
			restoreEchoNow()
			unlock()
			os.Exit(130)
		case <-stopped:
		}
	}()
	defer func() {
		signal.Stop(sig)
		close(stopped)
	}()

	store := &sitefile.Store{Config: cfg}
	sp, editable, err := store.Server()
	if err != nil {
		return reportSiteError(stderr, err)
	}
	if !editable {
		return reportSiteError(stderr, sitefile.ErrServerFileByHand)
	}
	switch src := store.SettingsView().Source[sitefile.GroupAdmin]; {
	case src == "config":
		fmt.Fprintln(stderr, "lotus: the web admin is written in a configuration file by hand: change it there")
		return exitUsage
	case src != "default" && !*reconf:
		fmt.Fprintln(stderr, "lotus: the web admin is set up already; change it on the Settings page, or run this again with --reconfigure")
		return exitUsage
	}
	usersFile := adminUsersPath(cfg, nil)
	users := admin.Users{Path: usersFile}
	existing, err := users.List()
	if err != nil {
		fmt.Fprintf(stderr, "lotus: %v\n", err)
		return exitUsage
	}
	if len(existing) > 0 && !*reconf {
		fmt.Fprintf(stderr, "lotus: %s has accounts already; add one with: lotus admin passwd NAME (or run this again with --reconfigure)\n", usersFile)
		return exitUsage
	}

	// A reconfigure keeps what it is not told to change: the address, the allow list, the session time and a
	// certificate that is already set (which may be a real one from a certificate authority).
	prev := sp.Admin
	if prev == nil || !*reconf {
		prev = &sitefile.AdminSpec{}
	}
	addr := *address
	if *reconf && !given["address"] && prev.Address != "" {
		addr = prev.Address
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil || port == "" {
		fmt.Fprintf(stderr, "lotus: %q is not a HOST:PORT address\n", addr)
		return exitUsage
	}
	if *reconf && !given["no-tls"] && !given["address"] && prev.Address != "" && prev.Certificate == "" && prev.CertificateKey == "" && isLoopbackHost(host) {
		*noTLS = true // a panel that is plain HTTP on this computer stays so unless you say otherwise
	}
	if *noTLS && !isLoopbackHost(host) {
		fmt.Fprintln(stderr, "lotus: the web admin may speak plain HTTP only on a loopback address (127.0.0.1); other computers need HTTPS, which is the default")
		return exitUsage
	}
	allowList := trimAll(allow)
	if *reconf && !given["allow"] {
		allowList = prev.Allow
	}
	for _, a := range allowList {
		if strings.EqualFold(a, "any") { // "--allow any" takes the limit away (every address may reach the sign-in page)
			allowList = nil
			break
		}
	}
	for _, l := range sp.Listeners {
		if sameBind(addr, l.Address) {
			fmt.Fprintf(stderr, "lotus: %s is the address of the listener %q: choose another address with --address\n", addr, l.Name)
			return exitUsage
		}
	}
	// Nothing is committed to an address that cannot be bound: the service would not start at all. A port that is
	// in use is only allowed for a reconfigure (the running admin may hold it).
	if l, err := net.Listen("tcp", addr); err != nil {
		if !*reconf {
			fmt.Fprintf(stderr, "lotus: %s cannot be used: %v\nChoose another address with --address, or stop the program that holds the port.\n", addr, err)
			return exitUsage
		}
		if !addrInUse(err) {
			fmt.Fprintf(stderr, "lotus: %s cannot be used: %v\n", addr, err)
			return exitUsage
		}
		fmt.Fprintf(stderr, "lotus: note: %s is in use right now (%v); if that is the running LOTUS admin, restart the service after this.\n", addr, err)
	} else {
		l.Close()
	}

	// 2. the credentials. A reconfigure of a panel that has accounts and is given no account on the command line only
	// changes settings: it does not ask for, or change, any password.
	keepAccounts := *reconf && len(existing) > 0 && !given["username"] && !*stdin && *pwFile == "" && !*tty
	var name, password string
	if !keepAccounts {
		var code int
		name, password, code = readCredentials(*username, *stdin, *pwFile, *tty, stdout, stderr)
		if code != exitOK {
			return code
		}
	}

	// 3. make everything; each step that fails undoes what this run did before it
	setupCritical.Lock()
	defer setupCritical.Unlock()
	spec := &sitefile.AdminSpec{Address: addr, SessionTTL: prev.SessionTTL, Allow: allowList}
	certDir := filepath.Join(filepath.Dir(cfg), "admin-tls")
	crtPath, keyPath := filepath.Join(certDir, "admin.crt"), filepath.Join(certDir, "admin.key")
	var cert admin.CertFiles
	// What the two certificate files were before this run (present with these bytes, or absent): any failure puts exactly
	// that back, whether this run made the pair, replaced a valid one, or replaced an expired or half-present one.
	snapCrt, snapCrtErr := os.ReadFile(crtPath)
	snapKey, snapKeyErr := os.ReadFile(keyPath)
	certTouched := false
	if !*noTLS {
		managed := filepath.ToSlash(prev.Certificate) == filepath.ToSlash(crtPath) && filepath.ToSlash(prev.CertificateKey) == filepath.ToSlash(keyPath)
		if (prev.Certificate != "" || prev.CertificateKey != "") && !managed {
			// a pair that somebody else put there (maybe a real one): keep both paths, make nothing, but only if it
			// loads, so that a restart does not fail on it
			c, err := admin.ReadCert(prev.Certificate, prev.CertificateKey)
			if err != nil {
				fmt.Fprintf(stderr, "lotus: the certificate the admin is set to use does not load (%v); fix it on the Settings page first\n", err)
				return exitUsage
			}
			spec.Certificate, spec.CertificateKey = prev.Certificate, prev.CertificateKey
			cert = c
		} else {
			// The folder is made and locked BEFORE the key is written into it, so the key is never readable by others.
			if err := os.MkdirAll(certDir, 0o700); err != nil {
				fmt.Fprintf(stderr, "lotus: could not make %s: %v\n", certDir, err)
				return exitUsage
			}
			if err := protectSecretDir(certDir); err != nil {
				fmt.Fprintf(stderr, "lotus: %v\n", err)
				return exitUsage
			}
			_, hadCert := statBoth(crtPath, keyPath)
			var names []string
			if h := strings.ToLower(host); h != "" && net.ParseIP(strings.Trim(h, "[]")) == nil && !isLoopbackHost(h) {
				names = append(names, h) // the admin's own DNS name is in the certificate
			}
			var genErr error
			if has, readErr := admin.ReadCert(crtPath, keyPath); readErr == nil && !has.Covers(extra, names) {
				// the owner asked for an address or name that the certificate does not have: make a new one, which
				// keeps every name and address the old one had (a NAT address given earlier, a DNS alias)
				oldIPs, oldNames := splitCertNames(has.Names)
				certTouched = true
				cert, genErr = admin.GenerateCert(certDir, true, admin.CertOptions{ExtraIPs: append(oldIPs, extra...), ExtraNames: append(oldNames, names...)})
				if genErr == nil {
					fmt.Fprintln(stdout, "note: the certificate did not name every address you gave, so a new one was made (new fingerprint).")
				}
			} else {
				// (a pair that is not valid any more, an expired one, is made again here: it keeps its names too)
				oldIPs, oldNames := splitCertNames(admin.CertNames(crtPath))
				cert, genErr = admin.GenerateCert(certDir, false, admin.CertOptions{ExtraIPs: append(oldIPs, extra...), ExtraNames: append(oldNames, names...)})
			}
			if genErr != nil {
				fmt.Fprintf(stderr, "lotus: could not make the certificate: %v\n", genErr)
				return exitUsage
			}
			if !hadCert || genErr == nil {
				certTouched = true
			}
			spec.Certificate = filepath.ToSlash(cert.Cert)
			spec.CertificateKey = filepath.ToSlash(cert.Key)
		}
	}
	undoCert := func() {
		if !certTouched {
			return
		}
		restore := func(path string, data []byte, readErr error) {
			if readErr != nil { // it was not there
				_ = os.Remove(path)
			} else if err := writeFileReplace(path, data); err != nil {
				fmt.Fprintf(stderr, "lotus: warning: could not put %s back as it was: %v\n", path, err)
			}
		}
		restore(keyPath, snapKey, snapKeyErr)
		restore(crtPath, snapCrt, snapCrtErr)
		_ = os.Remove(certDir) // only when empty
	}

	// The users file as it was, so that a failure puts it back exactly (also with the account of another run in it).
	prevUsers, readErr := os.ReadFile(usersFile)
	usersFileExisted := readErr == nil
	if !keepAccounts {
		if err := users.Set(name, admin.RoleAdmin, password); err != nil {
			undoCert()
			fmt.Fprintf(stderr, "lotus: %v\n", err)
			return exitUsage
		}
	}
	undoUser := func() {
		if keepAccounts {
			return
		}
		if usersFileExisted {
			if err := writeFileReplace(usersFile, prevUsers); err != nil {
				fmt.Fprintf(stderr, "lotus: warning: could not put %s back as it was: %v\n", usersFile, err)
			}
		} else {
			_ = os.Remove(usersFile)
		}
	}

	sp.Admin = spec
	oldServer, err := store.SaveServer(sp)
	if err != nil {
		undoUser()
		undoCert()
		return reportSiteError(stderr, err)
	}
	// The whole configuration must load the admin block that was just written: a main.conf without the include of
	// sites.d would pass its check and never start the admin. If it does not, everything is put back.
	if ab := adminBlockOf(cfg); ab == nil || ab.Address != addr {
		if oldServer == nil {
			_ = os.Remove(store.File(sitefile.ServerFile))
		} else if err := writeFileReplace(store.File(sitefile.ServerFile), oldServer); err != nil {
			fmt.Fprintf(stderr, "lotus: warning: could not put %s back as it was: %v\n", store.File(sitefile.ServerFile), err)
		}
		undoUser()
		undoCert()
		fmt.Fprintf(stderr, "lotus: the configuration %s does not load the settings file %s, so the admin would never start. Add this line inside its server block: include \"sites.d/*.conf\". Nothing was changed.\n", cfg, store.File(sitefile.ServerFile))
		return exitUsage
	}

	// 4. what the owner needs to know
	scheme := "https"
	if *noTLS {
		scheme = "http"
	}
	if keepAccounts {
		fmt.Fprintf(stdout, "\nThe web admin settings were changed. The accounts were kept (%d).\n", len(existing))
	} else {
		fmt.Fprintf(stdout, "\nThe web admin is set up for the account %q.\n", name)
	}
	fmt.Fprintf(stdout, "  settings:     %s\n  accounts:     %s\n", store.File(sitefile.ServerFile), usersFile)
	fmt.Fprintf(stdout, "\nOpen it, after LOTUS has been (re)started:\n  on this computer:  %s://127.0.0.1:%s/\n", scheme, port)
	if !isLoopbackHost(host) {
		shown := 0
		for _, ip := range publicCandidates() {
			if shown == 3 {
				break
			}
			fmt.Fprintf(stdout, "  from the network:  %s://%s:%s/    (an address of this computer)\n", scheme, hostForURL(ip), port)
			shown++
		}
		fmt.Fprintf(stdout, "  from the internet: %s://YOUR-PUBLIC-IP:%s/    (the address your provider or router gave this server)\n", scheme, port)
	}
	if !*noTLS && cert.Fingerprint != "" {
		fmt.Fprintf(stdout, "\nThe certificate is self-signed, so a browser warns about it the first time. Check that the\nfingerprint it shows is this one before you sign in:\n  SHA-256: %s\n  valid until %s, files in %s\n", cert.Fingerprint, cert.NotAfter.Format("2006-01-02"), filepath.Dir(cert.Cert))
		fmt.Fprintf(stdout, "Replace it with a real certificate on the Settings page (Admin) when the server has a domain name.\n")
	}
	if len(spec.Allow) > 0 {
		fmt.Fprintf(stdout, "\nOnly these networks may reach the admin: %s\n", strings.Join(spec.Allow, ", "))
	} else if !isLoopbackHost(host) {
		fmt.Fprintf(stdout, "\nAny address may reach the sign-in page. To limit it: lotus setup --reconfigure --allow YOUR-NETWORK/24\n")
	}
	if !isLoopbackHost(host) {
		fmt.Fprintf(stdout, "\nThe firewall of this computer (and of your cloud provider or router) must allow TCP %s.\n", port)
	}
	fmt.Fprintf(stdout, "\nApply it by restarting the LOTUS service.\n")
	return exitOK
}

// readCredentials gets the account name and password: from standard input or a file for scripts, or by asking.
func readCredentials(username string, stdin bool, pwFile string, tty bool, stdout, stderr io.Writer) (name, password string, code int) {
	if stdin || pwFile != "" {
		name = username
		if name == "" {
			name = "admin"
		}
		if !admin.ValidName(name) {
			fmt.Fprintln(stderr, "lotus: the name may use letters, digits, dot, dash and underscore, and must start with a letter or digit")
			return "", "", exitUsage
		}
		src := io.Reader(os.Stdin)
		if pwFile != "" {
			f, err := os.Open(pwFile)
			if err != nil {
				fmt.Fprintf(stderr, "lotus: %v\n", err)
				return "", "", exitUsage
			}
			defer f.Close()
			src = f
		}
		// One line, at most 4 KiB: a producer that writes the password and keeps its pipe open must not make setup wait
		// for an end of file that never comes.
		line, rerr := bufio.NewReaderSize(io.LimitReader(src, 4096), 4096).ReadString('\n')
		if rerr != nil && rerr != io.EOF {
			fmt.Fprintf(stderr, "lotus: could not read the password: %v\n", rerr)
			return "", "", exitUsage
		}
		password = firstLine(decodeText([]byte(line)))
		if !utf8.ValidString(password) {
			fmt.Fprintln(stderr, "lotus: the password is not valid UTF-8 text, so it could not be typed in the sign-in form the same way")
			return "", "", exitUsage
		}
		if password == "" {
			fmt.Fprintln(stderr, "lotus: no password was given")
			return "", "", exitUsage
		}
		if err := admin.ValidatePassword(password); err != nil {
			fmt.Fprintf(stderr, "lotus: %v\n", err)
			return "", "", exitUsage
		}
		return name, password, exitOK
	}

	in, out := os.Stdin, io.Writer(stderr)
	if tty {
		fin, fout, err := openTerminal()
		if err != nil {
			fmt.Fprintf(stderr, "lotus: there is no terminal to ask on (%v); give the account with --username and --password-stdin or --password-file\n", err)
			return "", "", exitUsage
		}
		defer fin.Close()
		defer fout.Close()
		in, out = fin, fout
	}
	// Probe: can this input hide what is typed? The echo is turned back on at once; each password read turns it off
	// for its own duration only.
	restore, ok := echoOffFile(in)
	restore()
	if !ok {
		fmt.Fprintln(stderr, "lotus: standard input is not a terminal, so a password cannot be asked for without showing it.\nUse --tty, or give the account with --username and --password-stdin or --password-file.")
		return "", "", exitUsage
	}
	rd := bufio.NewReader(in)
	fmt.Fprintln(out, "\nMake the first web admin account. It can change everything on this server.")
	for attempt := 0; attempt < 3; attempt++ {
		def := username
		if def == "" {
			def = "admin"
		}
		fmt.Fprintf(out, "Username [%s]: ", def)
		line, err := rd.ReadString('\n')
		if err != nil && line == "" {
			return "", "", exitUsage
		}
		name = strings.TrimSpace(line)
		if name == "" {
			name = def
		}
		if !admin.ValidName(name) {
			fmt.Fprintln(out, "The name may use letters, digits, dot, dash and underscore, and must start with a letter or digit.")
			continue
		}
		first, err := promptSecret(in, rd, out, "Password (at least 10 characters): ")
		if err != nil {
			fmt.Fprintf(stderr, "lotus: %v\n", err)
			return "", "", exitUsage
		}
		if err := admin.ValidatePassword(first); err != nil {
			fmt.Fprintf(out, "%v.\n", err)
			continue
		}
		second, err := promptSecret(in, rd, out, "Password again: ")
		if err != nil {
			fmt.Fprintf(stderr, "lotus: %v\n", err)
			return "", "", exitUsage
		}
		if first != second {
			fmt.Fprintln(out, "The two passwords differ. Try again.")
			continue
		}
		return name, first, exitOK
	}
	fmt.Fprintln(stderr, "lotus: no valid account was entered; nothing was changed. Run `lotus setup` again.")
	return "", "", exitUsage
}

// promptSecret reads one line from the terminal with the echo off, and turns it back on when done.
func promptSecret(in *os.File, rd *bufio.Reader, out io.Writer, prompt string) (string, error) {
	restore, ok := echoOffFile(in)
	if !ok {
		return "", errors.New("the terminal would show the password; not asking")
	}
	defer restore()
	setEchoRestore(restore) // the interrupt handler of cmdSetup turns the echo back on if Ctrl+C comes now
	defer setEchoRestore(nil)
	fmt.Fprint(out, prompt)
	line, err := rd.ReadString('\n')
	fmt.Fprintln(out)
	if err != nil && line == "" {
		return "", errors.New("no password was given")
	}
	return strings.TrimRight(line, "\r\n"), nil
}

// openTerminal opens the controlling terminal: to read from and to write the prompts to. (On Windows these are two
// different console handles, CONIN$ and CONOUT$.)
func openTerminal() (in, out *os.File, err error) {
	if runtime.GOOS == "windows" {
		in, err = os.OpenFile("CONIN$", os.O_RDWR, 0)
		if err != nil {
			return nil, nil, err
		}
		out, err = os.OpenFile("CONOUT$", os.O_RDWR, 0)
		if err != nil {
			in.Close()
			return nil, nil, err
		}
		return in, out, nil
	}
	f, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return nil, nil, err
	}
	g, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	return f, g, nil
}

func isLoopbackHost(h string) bool {
	if strings.EqualFold(h, "localhost") {
		return true
	}
	ip := net.ParseIP(strings.Trim(h, "[]"))
	return ip != nil && ip.IsLoopback()
}

func trimAll(in []string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// statBoth reports whether both files exist.
func statBoth(a, b string) (struct{}, bool) {
	if _, err := os.Stat(a); err != nil {
		return struct{}{}, false
	}
	if _, err := os.Stat(b); err != nil {
		return struct{}{}, false
	}
	return struct{}{}, true
}

// publicCandidates are this computer's global (non-private) interface addresses first, then the private ones.
func publicCandidates() []net.IP {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil
	}
	var global, private []net.IP
	for _, a := range addrs {
		n, ok := a.(*net.IPNet)
		if !ok || n.IP.IsLoopback() || n.IP.IsLinkLocalUnicast() || n.IP.IsMulticast() || n.IP.IsUnspecified() {
			continue
		}
		if n.IP.IsPrivate() {
			private = append(private, n.IP)
		} else {
			global = append(global, n.IP)
		}
	}
	sort.Slice(global, func(i, j int) bool { return global[i].String() < global[j].String() })
	sort.Slice(private, func(i, j int) bool { return private[i].String() < private[j].String() })
	return append(global, private...)
}

func hostForURL(ip net.IP) string {
	if ip.To4() == nil {
		return "[" + ip.String() + "]"
	}
	return ip.String()
}

// cmdAdminCert is `lotus admin cert rotate`: a new self-signed certificate for the web admin, for when the server's
// address changed or the old certificate is about to expire. It does not touch a certificate that the owner put there
// from a certificate authority: the Settings page replaces those.
func cmdAdminCert(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "rotate" {
		fmt.Fprintln(stderr, "usage: lotus admin cert rotate [--config FILE] [--cert-ip IP]...")
		return exitUsage
	}
	fs := flag.NewFlagSet("lotus admin cert rotate", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgFlag := fs.String("config", defaultConfigPath(), "main configuration file")
	var certIPs stringList
	fs.Var(&certIPs, "cert-ip", "extra address for the certificate")
	if err := fs.Parse(reorderFlags(args[1:])); err != nil || fs.NArg() != 0 {
		return exitUsage
	}
	cfg, err := filepath.Abs(*cfgFlag)
	if err != nil {
		fmt.Fprintf(stderr, "lotus: %v\n", err)
		return exitUsage
	}
	var extra []net.IP
	for _, s := range certIPs {
		ip := net.ParseIP(strings.TrimSpace(s))
		if ip == nil {
			fmt.Fprintf(stderr, "lotus: --cert-ip %q is not an IP address\n", s)
			return exitUsage
		}
		extra = append(extra, ip)
	}
	unlock, err := setupLock(cfg)
	if err != nil {
		fmt.Fprintf(stderr, "lotus: %v\n", err)
		return exitUsage
	}
	defer unlock()
	store := &sitefile.Store{Config: cfg}
	sp, editable, err := store.Server()
	if err != nil {
		return reportSiteError(stderr, err)
	}
	if !editable || sp.Admin == nil || sp.Admin.Certificate == "" {
		fmt.Fprintln(stderr, "lotus: the web admin has no certificate in the settings file; set it up with: lotus setup")
		return exitUsage
	}
	certDir := filepath.Join(filepath.Dir(cfg), "admin-tls")
	wantCrt := filepath.ToSlash(filepath.Join(certDir, "admin.crt"))
	wantKey := filepath.ToSlash(filepath.Join(certDir, "admin.key"))
	if filepath.ToSlash(sp.Admin.Certificate) != wantCrt || filepath.ToSlash(sp.Admin.CertificateKey) != wantKey {
		fmt.Fprintf(stderr, "lotus: the admin certificate is %s, not one that LOTUS made: replace it on the Settings page\n", sp.Admin.Certificate)
		return exitUsage
	}
	if err := protectSecretDir(certDir); err != nil {
		fmt.Fprintf(stderr, "lotus: %v\n", err)
		return exitUsage
	}
	// Every name and address the old certificate had stays in the new one (a NAT address given earlier, a DNS alias).
	var oldIPs []net.IP
	var oldNames []string
	oldIPs, oldNames = splitCertNames(admin.CertNames(sp.Admin.Certificate))
	cf, err := admin.GenerateCert(certDir, true, admin.CertOptions{ExtraIPs: append(oldIPs, extra...), ExtraNames: oldNames})
	if err != nil {
		fmt.Fprintf(stderr, "lotus: %v\n", err)
		return exitUsage
	}
	fmt.Fprintf(stdout, "new certificate made.\n  SHA-256: %s\n  valid until %s\nRestart the LOTUS service to use it; browsers will warn again until they trust the new fingerprint.\n", cf.Fingerprint, cf.NotAfter.Format("2006-01-02"))
	return exitOK
}
