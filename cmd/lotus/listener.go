package main

import (
	"flag"
	"fmt"
	"io"
	"net"

	"github.com/laikait/lotus/internal/sitefile"
)

func cmdListener(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: lotus listener <add|list|remove> [options]")
		return exitUsage
	}
	switch args[0] {
	case "add":
		return cmdListenerAdd(args[1:], stdout, stderr)
	case "list", "ls":
		return cmdListenerList(args[1:], stdout, stderr)
	case "remove", "rm":
		return cmdListenerRemove(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "lotus listener: unknown subcommand %q\n\nsubcommands: add, list, remove\n", args[0])
		return exitUsage
	}
}

// portFree reports whether nothing holds the TCP address now (it opens it and closes it again).
func portFree(address string) bool {
	ln, err := net.Listen("tcp", address)
	if err != nil {
		return false
	}
	ln.Close()
	return true
}

func cmdListenerAdd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("lotus listener add", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfg := fs.String("config", defaultConfigPath(), "main configuration file")
	https := fs.Bool("https", false, "serve TLS on this listener")
	http3 := fs.Bool("http3", false, "also serve HTTP/3 on the same port number (needs --https)")
	ifBusy := fs.String("if-busy", "", "use this address instead when something else already holds ADDRESS (for example 127.0.0.1:80 then 127.0.0.1:8080)")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: lotus listener add [--https] [--http3] [--if-busy ADDRESS] [--config FILE] <name> <address>")
		fmt.Fprintln(stderr, "  address: host:port such as 0.0.0.0:80, 127.0.0.1:8080 or [::]:443")
		fs.PrintDefaults()
	}
	if err := fs.Parse(reorderFlags(args)); err != nil {
		return exitUsage
	}
	if fs.NArg() != 2 {
		fs.Usage()
		return exitUsage
	}
	name, address := fs.Arg(0), fs.Arg(1)
	if *http3 && !*https {
		fmt.Fprintln(stderr, "lotus: --http3 needs --https")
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
	// Listeners that exist anywhere in the configuration files have their names taken (the whole check says so too, but
	// a clear message is kinder).
	for _, n := range store.ListenerNames() {
		if n == name {
			fmt.Fprintf(stderr, "lotus: a listener called %q exists already (change it on the Listeners page of the web admin, or remove it first)\n", name)
			return exitUsage
		}
	}
	if *ifBusy != "" && !portFree(address) {
		fmt.Fprintf(stdout, "note: %s is in use by another program, so %s is used instead\n", address, *ifBusy)
		address = *ifBusy
	}
	_, err = store.SaveServer(sp.AddListener(sitefile.ListenerSpec{Name: name, Address: address, HTTPS: *https, HTTP3: *http3}))
	if err != nil {
		return reportSiteError(stderr, err)
	}
	fmt.Fprintf(stdout, "listener %s added: %s\n  settings: %s\nApply it with: lotus reload (Administrator shell) or restart the LOTUS service.\n", name, address, store.File(sitefile.ServerFile))
	return exitOK
}

func cmdListenerList(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("lotus listener list", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfg := fs.String("config", defaultConfigPath(), "main configuration file")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	store := &sitefile.Store{Config: *cfg}
	running, _, _, ok := store.Running()
	if !ok {
		fmt.Fprintln(stderr, "lotus: the configuration is not valid, so its listeners can't be listed (run: lotus config validate)")
		return exitInvalidConfig
	}
	sp, _, _ := store.Server()
	if len(running) == 0 {
		fmt.Fprintln(stdout, "no listeners (add one with: lotus listener add <name> <address>)")
		return exitOK
	}
	for _, l := range running {
		kind := "http"
		if l.HTTPS {
			kind = "https"
		}
		if l.HTTP3 {
			kind += "+http3"
		}
		source := "configuration file"
		for _, m := range sp.Listeners {
			if m.Name == l.Name {
				source = "made with lotus listener / the web admin"
			}
		}
		fmt.Fprintf(stdout, "%s\t%s\t%s\t(%s)\n", l.Name, l.Address, kind, source)
	}
	return exitOK
}

func cmdListenerRemove(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("lotus listener remove", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfg := fs.String("config", defaultConfigPath(), "main configuration file")
	if err := fs.Parse(reorderFlags(args)); err != nil {
		return exitUsage
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(stderr, "usage: lotus listener remove [--config FILE] <name>")
		return exitUsage
	}
	name := fs.Arg(0)
	store := &sitefile.Store{Config: *cfg}
	sp, editable, err := store.Server()
	if err != nil {
		return reportSiteError(stderr, err)
	}
	if !editable {
		return reportSiteError(stderr, sitefile.ErrServerFileByHand)
	}
	found := false
	for _, l := range sp.Listeners {
		found = found || l.Name == name
	}
	if !found {
		fmt.Fprintf(stderr, "lotus: no listener %q was made with lotus listener or the web admin (one written in a configuration file is changed there)\n", name)
		return exitUsage
	}
	if _, err := store.SaveServer(sp.WithoutListener(name)); err != nil {
		return reportSiteError(stderr, err)
	}
	fmt.Fprintf(stdout, "listener %s removed\nApply it with: lotus reload (Administrator shell) or restart the LOTUS service.\n", name)
	return exitOK
}
