package sitefile

import (
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestServerFileRoundTripAndCheck(t *testing.T) {
	st, _ := newStore(t)
	sp := ServerSpec{
		PHP:   []PHPPoolSpec{{Name: "app", Command: "C:\\xampp\\php\\php-cgi.exe", Processes: 4, MaxRequests: 500, Timeout: 30}, {Name: "legacy", Command: "php-cgi", Processes: 2}},
		HTTPS: &HTTPSSpec{Email: "ops@example.com", HTTPS: "0.0.0.0:443", HTTP: "0.0.0.0:80", Staging: true},
	}
	old, err := st.SaveServer(sp)
	if err != nil {
		var inv *InvalidError
		if errors.As(err, &inv) {
			t.Fatalf("%v %+v", err, inv.Diagnostics)
		}
		t.Fatal(err)
	}
	if old != nil {
		t.Errorf("there was no earlier file: %q", old)
	}
	got, editable, err := st.Server()
	if err != nil || !editable || len(got.PHP) != 2 || got.PHP[0].Command != "C:/xampp/php/php-cgi.exe" || got.PHP[1].Timeout != 60 || got.HTTPS == nil || !got.HTTPS.Staging {
		t.Fatalf("read back: %+v editable=%v %v", got, editable, err)
	}
	text := string(st.Read(ServerFile))
	for _, want := range []string{`php_backend "app"`, `max_requests 500`, `timeout 30s`, `listen "lotus-https"`, `protocol https`, `acme {`, `staging`} {
		if want == "staging" {
			want = "acme-staging-v02"
		}
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in\n%s", want, text)
		}
	}
	// It is not a site, the raw editor does not open it (its pages do), and no site can take its name.
	if list, _ := st.List(); len(list) != 0 {
		t.Errorf("the server file is listed as a site: %+v", list)
	}
	files, _ := st.Files()
	for _, f := range files {
		if f.Name == "sites.d/"+ServerFile+".conf" {
			t.Errorf("the editor lists it: %+v", files)
		}
	}
	// Its earlier texts are kept, but never offered through the editor's history calls.
	if err := st.Snapshot(SiteFileName(ServerFile), []byte("# an earlier text\n"), "ada"); err != nil {
		t.Errorf("a version of the server file was not kept: %v", err)
	}
	if _, err := st.History(SiteFileName(ServerFile)); !errors.Is(err, ErrBadName) {
		t.Errorf("History lists the server file's versions: %v", err)
	}
	if _, err := st.Add(Spec{Name: ServerFile, Root: "/srv/x"}, false); err == nil {
		t.Error("a site took the reserved name")
	}
	if err := st.Remove(ServerFile); err == nil {
		t.Error("Remove deleted the server file")
	}

	// Saying nothing removes the file.
	if _, err := st.SaveServer(ServerSpec{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(st.File(ServerFile)); err == nil {
		t.Error("the empty spec left a file")
	}
}

func TestServerFileValues(t *testing.T) {
	st, _ := newStore(t)
	good := PHPPoolSpec{Name: "app", Command: "php-cgi", Processes: 2}
	for name, sp := range map[string]ServerSpec{
		"pool name":      {PHP: []PHPPoolSpec{{Name: `a"b`, Command: "php-cgi", Processes: 1}}},
		"duplicate":      {PHP: []PHPPoolSpec{good, good}},
		"command quote":  {PHP: []PHPPoolSpec{{Name: "a", Command: `/x/php"; evil`, Processes: 1}}},
		"command spaces": {PHP: []PHPPoolSpec{{Name: "a", Command: "php cgi", Processes: 1}}},
		"relative path":  {PHP: []PHPPoolSpec{{Name: "a", Command: "bin/php-cgi", Processes: 1}}},
		"processes":      {PHP: []PHPPoolSpec{{Name: "a", Command: "php-cgi", Processes: 65}}},
		"timeout":        {PHP: []PHPPoolSpec{{Name: "a", Command: "php-cgi", Processes: 1, Timeout: 601}}},
		"ini":            {PHP: []PHPPoolSpec{{Name: "a", Command: "php-cgi", Processes: 1, PHPIni: "php.ini"}}},
		"email":          {HTTPS: &HTTPSSpec{Email: "not an email"}},
		"email quote":    {HTTPS: &HTTPSSpec{Email: `a"@b.com`}},
		"https address":  {HTTPS: &HTTPSSpec{Email: "a@b.com", HTTPS: "443"}},
		"port":           {HTTPS: &HTTPSSpec{Email: "a@b.com", HTTPS: "0.0.0.0:99999"}},
		"same address":   {HTTPS: &HTTPSSpec{Email: "a@b.com", HTTPS: "0.0.0.0:443", HTTP: "0.0.0.0:443"}},
	} {
		if _, err := st.SaveServer(sp); err == nil {
			t.Errorf("%s: accepted", name)
		} else {
			var bad *ValidationError
			if !errors.As(err, &bad) {
				t.Errorf("%s: %v is not a ValidationError", name, err)
			}
		}
	}
}

func TestAHandEditedServerFileIsLeftAlone(t *testing.T) {
	st, _ := newStore(t)
	if _, err := st.SaveServer(ServerSpec{PHP: []PHPPoolSpec{{Name: "app", Command: "php-cgi", Processes: 2}}}); err != nil {
		t.Fatal(err)
	}
	edited := strings.Replace(string(st.Read(ServerFile)), "processes 2", "processes 9", 1)
	if err := os.WriteFile(st.File(ServerFile), []byte(edited), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, editable, _ := st.Server(); editable {
		t.Error("a hand-edited file counts as editable")
	}
	if _, err := st.SaveServer(ServerSpec{}); !errors.Is(err, ErrServerFileByHand) {
		t.Errorf("SaveServer over a hand-edited file: %v", err)
	}
	if got, _ := os.ReadFile(st.File(ServerFile)); string(got) != edited {
		t.Error("the hand-edited file was changed")
	}
}

// A pool that a site uses can't be removed: the whole-configuration check says so and the file stays.
func TestRemovingAPoolASiteUsesIsRefused(t *testing.T) {
	st, dir := newStore(t)
	if _, err := st.SaveServer(ServerSpec{PHP: []PHPPoolSpec{{Name: "app", Command: "php-cgi", Processes: 2}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Add(Spec{Name: "p.test", Root: strings.ReplaceAll(dir, `\`, "/") + "/web", Template: "php", PHPBackend: "app"}, true); err != nil {
		t.Fatal(err)
	}
	_, err := st.SaveServer(ServerSpec{})
	var inv *InvalidError
	if !errors.As(err, &inv) {
		t.Fatalf("removing the pool: %v", err)
	}
	if _, e := os.Stat(st.File(ServerFile)); e != nil {
		t.Error("the file was removed although the check failed")
	}
}

// With the HTTPS wizard's listener present, a plain-HTTP site must be limited to the http listener (or use TLS).
func TestHTTPSListenerAndPlainSites(t *testing.T) {
	st, dir := newStore(t)
	root := strings.ReplaceAll(dir, `\`, "/") + "/web"
	if _, err := st.Add(Spec{Name: "plain.test", Root: root}, true); err != nil {
		t.Fatal(err)
	}
	_, err := st.SaveServer(ServerSpec{HTTPS: &HTTPSSpec{Email: "ops@example.com"}})
	var inv *InvalidError
	if !errors.As(err, &inv) {
		t.Fatalf("a tls-off site on the https listener should be refused: %v", err)
	}
	if _, err := st.Update("plain.test", Spec{Root: root, Listeners: []string{"http"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveServer(ServerSpec{HTTPS: &HTTPSSpec{Email: "ops@example.com"}}); err != nil {
		t.Fatalf("after limiting the site to the http listener: %v", err)
	}
	if got := st.ListenerNames(); strings.Join(got, ",") != "http,lotus-https" {
		t.Errorf("listener names: %v", got)
	}
	if _, err := st.Update("plain.test", Spec{Root: root, Listeners: []string{`a"b`}}); err == nil {
		t.Error("a bad listener name was accepted")
	}
}

func TestDefaultPHPPool(t *testing.T) {
	var sp ServerSpec
	pool := func(n string) PHPPoolSpec { return PHPPoolSpec{Name: n, Command: "php-cgi", Processes: 2, Timeout: 60} }
	if sp.DefaultPool() != "" {
		t.Error("no pools, no default")
	}
	sp = sp.AddPool(pool("php83"))
	sp = sp.AddPool(pool("php84"))
	if sp.DefaultPHP != "php83" || sp.DefaultPool() != "php83" {
		t.Errorf("the first pool becomes the default: %+v", sp)
	}
	sp.DefaultPHP = "php84"
	if err := ValidateServer(NormalizeServer(sp)); err != nil {
		t.Fatal(err)
	}
	if got, ok := parseServer(RenderServer(NormalizeServer(sp))); !ok || got.DefaultPHP != "php84" {
		t.Errorf("the default is kept in the file: %+v %v", got, ok)
	}
	bad := sp
	bad.DefaultPHP = "nope"
	if ValidateServer(NormalizeServer(bad)) == nil {
		t.Error("a default that is not a pool must be refused")
	}
	sp = sp.WithoutPool("php84")
	if sp.DefaultPHP != "" || sp.DefaultPool() != "php83" {
		t.Errorf("deleting the default falls back to the first pool: %+v", sp)
	}
}

func TestListenersInTheServerFile(t *testing.T) {
	st, dir := newStore(t)
	sp := ServerSpec{Listeners: []ListenerSpec{
		{Name: "web", Address: "127.0.0.1:8081"},
		{Name: "secure", Address: "[::]:8443", HTTPS: true, HTTP3: true},
	}}
	if _, err := st.SaveServer(sp); err != nil {
		var inv *InvalidError
		if errors.As(err, &inv) {
			t.Fatalf("%v %+v", err, inv.Diagnostics)
		}
		t.Fatal(err)
	}
	text := string(st.Read(ServerFile))
	for _, want := range []string{"listen \"web\" {\n    address \"127.0.0.1:8081\"\n}", "listen \"secure\" {\n    address \"[::]:8443\"\n    protocol https\n    http3 true\n}"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in\n%s", want, text)
		}
	}
	got, editable, err := st.Server()
	if err != nil || !editable || len(got.Listeners) != 2 || !reflect.DeepEqual(got.Listeners[1], sp.Listeners[1]) {
		t.Fatalf("read back: %+v editable=%v %v", got, editable, err)
	}
	if names := strings.Join(st.ListenerNames(), ","); names != "http,web,secure" {
		t.Errorf("listener names: %s", names)
	}

	// Change one in place, remove another.
	got, ok := got.ReplaceListener("web", ListenerSpec{Name: "web", Address: "127.0.0.1:8082"})
	if !ok {
		t.Fatal("ReplaceListener did not find the listener")
	}
	got = got.WithoutListener("secure")
	if _, err := st.SaveServer(got); err != nil {
		t.Fatal(err)
	}
	if names := strings.Join(st.ListenerNames(), ","); names != "http,web" {
		t.Errorf("listener names after the change: %s", names)
	}
	if !strings.Contains(string(st.Read(ServerFile)), "127.0.0.1:8082") {
		t.Error("the new address is not in the file")
	}

	// Removing the last thing in the file removes the file.
	if _, err := st.SaveServer(got.WithoutListener("web")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(st.File(ServerFile)); !os.IsNotExist(err) {
		t.Errorf("the empty server file is still there: %v", err)
	}

	// A site that is on a listener keeps that listener from being removed (the whole configuration is checked).
	root := strings.ReplaceAll(dir, `\`, "/") + "/web"
	if _, err := st.SaveServer(sp.WithoutListener("secure")); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Add(Spec{Name: "on-web.test", Root: root, Listeners: []string{"web"}}, true); err != nil {
		t.Fatal(err)
	}
	var inv *InvalidError
	if _, err := st.SaveServer(ServerSpec{}); !errors.As(err, &inv) {
		t.Errorf("removing a listener that a site uses should be refused: %v", err)
	}
	if got, _, _ := st.Server(); len(got.Listeners) != 1 {
		t.Errorf("the refused change was not undone: %+v", got)
	}
}

func TestListenerValues(t *testing.T) {
	st, _ := newStore(t)
	bad := map[string]ServerSpec{
		"a name with a quote":   {Listeners: []ListenerSpec{{Name: `a"b`, Address: "127.0.0.1:81"}}},
		"an empty name":         {Listeners: []ListenerSpec{{Name: "", Address: "127.0.0.1:81"}}},
		"a name used twice":     {Listeners: []ListenerSpec{{Name: "a", Address: "127.0.0.1:81"}, {Name: "a", Address: "127.0.0.1:82"}}},
		"no port":               {Listeners: []ListenerSpec{{Name: "a", Address: "127.0.0.1"}}},
		"port 0":                {Listeners: []ListenerSpec{{Name: "a", Address: "127.0.0.1:0"}}},
		"port 70000":            {Listeners: []ListenerSpec{{Name: "a", Address: "127.0.0.1:70000"}}},
		"a host with a quote":   {Listeners: []ListenerSpec{{Name: "a", Address: `1"2:80`}}},
		"a name the wizard has": {Listeners: []ListenerSpec{{Name: HTTPSListener, Address: "127.0.0.1:81"}}, HTTPS: &HTTPSSpec{Email: "ops@example.com"}},
	}
	for name, sp := range bad {
		if _, err := st.SaveServer(sp); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if len(st.ListenerNames()) != 1 {
		t.Errorf("a refused change left listeners behind: %v", st.ListenerNames())
	}
	// HTTP/3 without HTTPS is dropped, not kept (it could not work).
	n := NormalizeServer(ServerSpec{Listeners: []ListenerSpec{{Name: "a", Address: "0.0.0.0:80", HTTP3: true}}})
	if n.Listeners[0].HTTP3 {
		t.Error("HTTP/3 stayed on a listener without HTTPS")
	}
	// At most MaxListeners.
	var many []ListenerSpec
	for i := 0; i <= MaxListeners; i++ {
		many = append(many, ListenerSpec{Name: "l" + strings.Repeat("x", i), Address: "127.0.0.1:9000"})
	}
	if err := ValidateServer(ServerSpec{Listeners: many}); err == nil {
		t.Error("too many listeners were accepted")
	}
}

func TestListenerWithProxyProtocol(t *testing.T) {
	st, _ := newStore(t)
	sp := ServerSpec{Listeners: []ListenerSpec{
		{Name: "edge", Address: "0.0.0.0:8081", ProxyProtocol: true, ProxyFrom: []string{" 10.0.2.15 ", "2001:db8:10::/48", ""}},
	}}
	if _, err := st.SaveServer(sp); err != nil {
		var inv *InvalidError
		if errors.As(err, &inv) {
			t.Fatalf("%v %+v", err, inv.Diagnostics)
		}
		t.Fatal(err)
	}
	text := string(st.Read(ServerFile))
	want := "listen \"edge\" {\n    address \"0.0.0.0:8081\"\n    proxy_protocol true\n    proxy_protocol_from [ \"10.0.2.15\", \"2001:db8:10::/48\" ]\n}"
	if !strings.Contains(text, want) {
		t.Errorf("missing %q in\n%s", want, text)
	}
	got, _, err := st.Server()
	if err != nil || !reflect.DeepEqual(got.Listeners[0].ProxyFrom, []string{"10.0.2.15", "2001:db8:10::/48"}) {
		t.Errorf("read back: %+v %v", got, err)
	}
	// Turned off, the list goes too.
	n := NormalizeServer(ServerSpec{Listeners: []ListenerSpec{{Name: "a", Address: "0.0.0.0:80", ProxyFrom: []string{"10.0.0.1"}}}})
	if n.Listeners[0].ProxyFrom != nil {
		t.Error("the list stayed without the PROXY protocol")
	}
	for name, l := range map[string]ListenerSpec{
		"no addresses":   {Name: "a", Address: "0.0.0.0:80", ProxyProtocol: true},
		"everyone":       {Name: "a", Address: "0.0.0.0:80", ProxyProtocol: true, ProxyFrom: []string{"0.0.0.0/0"}},
		"everyone ipv6":  {Name: "a", Address: "0.0.0.0:80", ProxyProtocol: true, ProxyFrom: []string{"::/0"}},
		"not an address": {Name: "a", Address: "0.0.0.0:80", ProxyProtocol: true, ProxyFrom: []string{"lb.example.com"}},
		"a quote":        {Name: "a", Address: "0.0.0.0:80", ProxyProtocol: true, ProxyFrom: []string{`10.0.0.1"`}},
		"twice":          {Name: "a", Address: "0.0.0.0:80", ProxyProtocol: true, ProxyFrom: []string{"10.0.0.1", "10.0.0.1/32"}},
		"a zone":         {Name: "a", Address: "0.0.0.0:80", ProxyProtocol: true, ProxyFrom: []string{"fe80::1%eth0"}},
		"with http3":     {Name: "a", Address: "0.0.0.0:443", HTTPS: true, HTTP3: true, ProxyProtocol: true, ProxyFrom: []string{"10.0.0.1"}},
	} {
		if err := ValidateServer(NormalizeServer(ServerSpec{Listeners: []ListenerSpec{l}})); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}
