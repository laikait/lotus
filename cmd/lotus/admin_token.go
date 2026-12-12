package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/laikait/lotus/internal/admin"
)

// parseExpiry reads --expires: a duration from now ("720h", "90d") or a date and time (RFC 3339).
func parseExpiry(v string, now time.Time) (*time.Time, error) {
	if v == "" {
		return nil, nil
	}
	if t, err := time.Parse(time.RFC3339, v); err == nil {
		return &t, nil
	}
	if d, ok := strings.CutSuffix(v, "d"); ok {
		var n int
		if _, err := fmt.Sscanf(d, "%d", &n); err == nil && n > 0 && n <= 3650 && fmt.Sprint(n) == d {
			t := now.Add(time.Duration(n) * 24 * time.Hour)
			return &t, nil
		}
	}
	if dur, err := time.ParseDuration(v); err == nil && dur > 0 {
		t := now.Add(dur)
		return &t, nil
	}
	return nil, fmt.Errorf("--expires %q: use a time such as 2027-01-31T00:00:00Z, or a length such as 720h or 90d", v)
}

// cmdAdminToken manages API tokens: lotus admin token create|list|revoke.
func cmdAdminToken(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: lotus admin token <create|list|revoke> [options]")
		return exitUsage
	}
	fs := flag.NewFlagSet("lotus admin token "+args[0], flag.ContinueOnError)
	fs.SetOutput(stderr)
	usersPath := usersFileFlags(fs)
	var label, role, expires string
	var allow stringList
	if args[0] == "create" {
		fs.StringVar(&label, "label", "", "what the token is for, for example \"deploy script\" (required)")
		fs.StringVar(&role, "role", admin.RoleViewer, "viewer (read only) or admin (may reload, purge the cache, renew certificates)")
		fs.StringVar(&expires, "expires", "", "when the token stops working: 2027-01-31T00:00:00Z, or a length such as 720h or 90d (default: never)")
		fs.Var(&allow, "allow", "an address or CIDR range the token may be used from; may be repeated (default: any the admin allows)")
	}
	if err := fs.Parse(reorderFlags(args[1:])); err != nil {
		return exitUsage
	}
	store := admin.Tokens{Path: admin.TokensPathFor(usersPath())}
	switch args[0] {
	case "create":
		if fs.NArg() != 0 {
			fmt.Fprintln(stderr, "lotus: create takes only options")
			return exitUsage
		}
		now := time.Now()
		exp, err := parseExpiry(expires, now)
		if err != nil {
			fmt.Fprintf(stderr, "lotus: %v\n", err)
			return exitUsage
		}
		full, rec, err := store.Create(label, role, exp, allow, now)
		if err != nil {
			fmt.Fprintf(stderr, "lotus: %v\n", err)
			return exitUsage
		}
		fmt.Fprintf(stdout, "%s\n", full)
		fmt.Fprintf(stderr, "token %s (%s, %s) saved in %s.\nThis is the only time the token is shown: store it in a secret manager. It works at once, over HTTPS only:\n  curl -H \"Authorization: Bearer $TOKEN\" https://HOST:7080/v1/status\nRevoke it with: lotus admin token revoke %s\n", rec.ID, rec.Label, rec.Role, store.Path, rec.ID)
		return exitOK
	case "list":
		list, err := store.List()
		if err != nil {
			fmt.Fprintf(stderr, "lotus: %v\n", err)
			return exitUsage
		}
		if len(list) == 0 {
			fmt.Fprintf(stdout, "no tokens in %s (make one with: lotus admin token create --label NAME)\n", store.Path)
			return exitOK
		}
		for _, t := range list {
			exp := "never"
			if t.Expires != nil {
				exp = t.Expires.Format(time.RFC3339)
			}
			src := "any"
			if len(t.Allow) > 0 {
				src = strings.Join(t.Allow, ",")
			}
			fmt.Fprintf(stdout, "%s\t%s\t%s\texpires %s\tfrom %s\tcreated %s\n", t.ID, t.Role, t.Label, exp, src, t.Created.Format(time.RFC3339))
		}
		return exitOK
	case "revoke":
		if fs.NArg() != 1 {
			fmt.Fprintln(stderr, "usage: lotus admin token revoke [--config FILE] <id>")
			return exitUsage
		}
		if strings.HasPrefix(fs.Arg(0), "lotus_v1.") {
			fmt.Fprintln(stderr, "lotus: that is a whole token; give only its id (the part printed by `lotus admin token list`)")
			return exitUsage
		}
		err := store.Revoke(fs.Arg(0))
		if errors.Is(err, admin.ErrNoToken) {
			fmt.Fprintf(stdout, "token %s is not in %s (nothing to do)\n", fs.Arg(0), store.Path)
			return exitOK
		}
		if err != nil {
			fmt.Fprintf(stderr, "lotus: %v\n", err)
			return exitUsage
		}
		fmt.Fprintf(stdout, "token %s revoked; it stops working at once.\n", fs.Arg(0))
		return exitOK
	}
	fmt.Fprintf(stderr, "lotus admin token: unknown subcommand %q (create, list, revoke)\n", args[0])
	return exitUsage
}
