package config

import (
	"strings"
	"testing"
)

// A site log in the audit file would write lines the audit log neither limits nor counts.
func TestAuditLogMustNotBeASiteLog(t *testing.T) {
	site := func(log string) string {
		return `site "a.test" {
  root "/x"
  logs {
    ` + log + `
  }
}
`
	}
	const audit = `audit_log "/var/log/lotus/audit.jsonl"` + "\n"
	for name, tc := range map[string]struct {
		body string
		bad  bool
	}{
		"own file":            {body: audit + site(`access "/var/log/lotus/a.log"`)},
		"the access log":      {body: audit + site(`access "/var/log/lotus/audit.jsonl"`), bad: true},
		"the error log":       {body: audit + site(`error "/var/log/lotus/./audit.jsonl"`), bad: true},
		"no audit log at all": {body: site(`access "/var/log/lotus/audit.jsonl"`)},
	} {
		res, diags := Check("main.conf", optsFor(map[string]string{"main.conf": cfg(tc.body)}))
		switch {
		case tc.bad && (res != nil || !strings.Contains(format(diags), "is also a log file of site")):
			t.Errorf("%s: not refused (res=%v):\n%s", name, res != nil, format(diags))
		case !tc.bad && res == nil:
			t.Errorf("%s: refused:\n%s", name, format(diags))
		}
	}
}
