package acme

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/libdns/libdns"
)

const r53NS = `xmlns="https://route53.amazonaws.com/doc/2013-04-01/"`

// fakeRoute53 answers the few Route 53 calls the provider makes and records the changes.
type fakeRoute53 struct {
	mu      sync.Mutex
	changes []string // request bodies of ChangeResourceRecordSets
	auth    []string // Authorization headers
	paths   []string // request paths
}

func (f *fakeRoute53) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.auth = append(f.auth, r.Header.Get("Authorization"))
	f.paths = append(f.paths, r.URL.Path)
	w.Header().Set("Content-Type", "text/xml")
	switch {
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/hostedzonesbyname"):
		fmt.Fprintf(w, `<ListHostedZonesByNameResponse %s><HostedZones><HostedZone><Id>/hostedzone/Z123</Id><Name>example.com.</Name><CallerReference>x</CallerReference><Config><PrivateZone>false</PrivateZone></Config></HostedZone></HostedZones><IsTruncated>false</IsTruncated><MaxItems>100</MaxItems></ListHostedZonesByNameResponse>`, r53NS)
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/rrset"):
		sets := "<ResourceRecordSets/>"
		if len(f.changes) > 0 { // what was set is there to be removed
			sets = `<ResourceRecordSets><ResourceRecordSet><Name>_acme-challenge.example.com.</Name><Type>TXT</Type><TTL>60</TTL><ResourceRecords><ResourceRecord><Value>&#34;challenge-value-1&#34;</Value></ResourceRecord></ResourceRecords></ResourceRecordSet></ResourceRecordSets>`
		}
		fmt.Fprintf(w, `<ListResourceRecordSetsResponse %s>%s<IsTruncated>false</IsTruncated><MaxItems>100</MaxItems></ListResourceRecordSetsResponse>`, r53NS, sets)
	case r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/rrset"):
		b, _ := io.ReadAll(r.Body)
		f.changes = append(f.changes, string(b))
		fmt.Fprintf(w, `<ChangeResourceRecordSetsResponse %s><ChangeInfo><Id>/change/C1</Id><Status>INSYNC</Status><SubmittedAt>2026-01-01T00:00:00Z</SubmittedAt></ChangeInfo></ChangeResourceRecordSetsResponse>`, r53NS)
	default:
		http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusNotImplemented)
	}
}

// The route53 provider works from the AWS credentials of the process and sets and removes the TXT record.
func TestRoute53ProviderSetsAndRemovesTheRecord(t *testing.T) {
	fake := &fakeRoute53{}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	none := filepath.Join(t.TempDir(), "none")
	t.Setenv("AWS_ENDPOINT_URL_ROUTE_53", srv.URL)
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIATESTKEY")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test-secret")
	t.Setenv("AWS_SESSION_TOKEN", "")
	t.Setenv("AWS_REGION", "us-east-1")
	t.Setenv("AWS_PROFILE", "")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	t.Setenv("AWS_IGNORE_CONFIGURED_ENDPOINT_URLS", "false")
	t.Setenv("AWS_CA_BUNDLE", "")
	t.Setenv("AWS_CONFIG_FILE", none)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", none)

	d := DNS{Provider: "route53"}
	p, err := d.provider()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	rec := txt("_acme-challenge", "challenge-value-1")
	if _, err := p.AppendRecords(ctx, "example.com.", []libdns.Record{rec}); err != nil {
		t.Fatalf("append: %v", err)
	}
	if _, err := p.DeleteRecords(ctx, "example.com.", []libdns.Record{rec}); err != nil {
		t.Fatalf("delete: %v", err)
	}

	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.changes) != 2 {
		t.Fatalf("%d changes sent, want 2: %q", len(fake.changes), fake.changes)
	}
	if c := fake.changes[0]; !strings.Contains(c, "UPSERT") || !strings.Contains(c, "_acme-challenge.example.com") || !strings.Contains(c, "challenge-value-1") {
		t.Errorf("the first change is not the TXT record being set: %s", c)
	}
	if c := fake.changes[1]; !strings.Contains(c, "DELETE") || !strings.Contains(c, "challenge-value-1") || !strings.Contains(c, "_acme-challenge.example.com.") {
		t.Errorf("the second change is not the record being removed: %s", c)
	}
	posts := 0
	for _, p := range fake.paths {
		if strings.Contains(p, "/hostedzone/Z123/rrset") && !strings.Contains(p, "/hostedzonesbyname") {
			posts++
		}
	}
	if posts < 4 { // two lists and two changes, all against the zone that was found
		t.Errorf("requests: %q", fake.paths)
	}
	for _, a := range fake.auth {
		if !strings.Contains(a, "AKIATESTKEY") {
			t.Errorf("a request was not signed with the process credentials: %q", a)
		}
	}
}

// A configuration the SDK cannot load (a profile that does not exist) is an error of the attempt, not the end of the
// process (the library calls log.Fatalf on it).
func TestRoute53BrokenAWSConfigIsAnErrorNotAnExit(t *testing.T) {
	none := filepath.Join(t.TempDir(), "none")
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIATESTKEY")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test-secret")
	t.Setenv("AWS_REGION", "us-east-1")
	t.Setenv("AWS_PROFILE", "no-such-profile")
	t.Setenv("AWS_CONFIG_FILE", none)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", none)
	d := DNS{Provider: "route53"}
	p, err := d.provider()
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.AppendRecords(context.Background(), "example.com.", []libdns.Record{txt("_acme-challenge", "v")})
	if err == nil || !strings.Contains(err.Error(), "AWS_PROFILE") {
		t.Errorf("err = %v, want a message about the AWS configuration", err)
	}
}
