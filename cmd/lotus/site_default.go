package main

import (
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/laikait/lotus/internal/sitefile"
)

// cmdSiteDefault is `lotus site default auto|none|first|NAME`: which site answers a request for a host name that no site has.
// It writes the managed server file, like the Settings page of the web admin.
func cmdSiteDefault(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("lotus site default", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfg := fs.String("config", defaultConfigPath(), "main configuration file")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: lotus site default [--config FILE] auto|none|first|NAME")
		fmt.Fprintln(stderr, "  auto  the default: nobody answers host names that no site has, they get the 404 page (the setting is removed)")
		fmt.Fprintln(stderr, "  first the first site answers host names that no site has (the behaviour before 2026-12-23)")
		fmt.Fprintln(stderr, "  none  nobody does: such requests get the 404 page")
		fmt.Fprintln(stderr, "  NAME  that site does")
	}
	if err := fs.Parse(reorderFlags(args)); err != nil {
		return exitUsage
	}
	if fs.NArg() != 1 {
		fs.Usage()
		return exitUsage
	}
	choice := strings.ToLower(strings.TrimSpace(fs.Arg(0)))
	value := choice
	if choice == "auto" {
		value = ""
	}
	store := &sitefile.Store{Config: *cfg}
	sp, editable, err := store.Server()
	if err != nil {
		return reportSiteError(stderr, err)
	}
	if !editable {
		return reportSiteError(stderr, sitefile.ErrServerFileByHand)
	}
	if store.SettingsView().Source[sitefile.GroupDefaultSite] == "config" {
		fmt.Fprintln(stderr, "lotus: default_site is written in a configuration file on the server: change it there")
		return exitUsage
	}
	sp.DefaultSite = value
	if _, err := store.SaveServer(sp); err != nil {
		return reportSiteError(stderr, err)
	}
	switch value {
	case "":
		fmt.Fprintln(stdout, "default site: none, the default (a host name that no site has gets the 404 page; the setting was removed)")
	case "first":
		fmt.Fprintln(stdout, "default site: the first site answers a host name that no site has")
	case "none":
		fmt.Fprintln(stdout, "default site: none (a host name that no site has gets the 404 page)")
	default:
		fmt.Fprintf(stdout, "default site: %s\n", value)
	}
	fmt.Fprintln(stdout, "Apply it with: lotus reload (Administrator shell) or restart the LOTUS service.")
	return exitOK
}
