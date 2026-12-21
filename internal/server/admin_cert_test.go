package server

import (
	"crypto/tls"
	"testing"

	"github.com/laikait/lotus/internal/config/model"
)

func TestAdminDomainIsAnAutomaticName(t *testing.T) {
	cfg := &model.Config{Admin: &model.Admin{Address: "0.0.0.0:7080", Domain: "panel.example.com"}}
	if !usesACME(cfg) {
		t.Error("an admin domain does not start the certificate manager")
	}
	if got := acmeNames(cfg); len(got) != 1 || got[0] != "panel.example.com" {
		t.Errorf("names: %v", got)
	}
	if usesACME(&model.Config{Admin: &model.Admin{Address: "127.0.0.1:7080"}}) {
		t.Error("an admin without a domain started the manager")
	}
}

// Without a manager, or for any other name, the admin answers with its certificate file: AdminCertificate says so with nil.
func TestAdminCertificateIsOnlyForItsDomain(t *testing.T) {
	s := &Server{}
	for _, name := range []string{"panel.example.com", "", "other.example.com"} {
		c, err := s.AdminCertificate("panel.example.com", &tls.ClientHelloInfo{ServerName: name})
		if c != nil || err != nil {
			t.Errorf("%q with no manager: %v %v", name, c, err)
		}
	}
	if c, err := s.AdminCertificate("", &tls.ClientHelloInfo{ServerName: "panel.example.com"}); c != nil || err != nil {
		t.Errorf("no domain: %v %v", c, err)
	}
}
