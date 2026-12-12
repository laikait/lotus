package acme

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"sync/atomic"

	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/libdns/libdns"
	"github.com/libdns/route53"
)

// route53Provider is libdns/route53 behind a check of the AWS configuration. The library calls log.Fatalf when the
// configuration cannot be loaded (an AWS_PROFILE that does not exist, a broken shared file), which would end the whole
// server on the first challenge; here that becomes an error of the one attempt. The check and the library's own load
// are two reads: a file that disappears between them still ends the process (a documented, narrow limit).
type route53Provider struct {
	p  *route53.Provider
	ok atomic.Bool // the configuration loaded once: later calls (cleanup too) go straight to the library
}

func newRoute53() *route53Provider {
	// A logger of its own: the library fills in a nil one without locking, which races when challenges start together.
	return &route53Provider{p: &route53.Provider{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}}
}

func (r *route53Provider) check(ctx context.Context) error {
	if r.ok.Load() {
		return nil
	}
	if _, err := config.LoadDefaultConfig(ctx); err != nil {
		return fmt.Errorf("route53: the AWS configuration cannot be loaded (check AWS_PROFILE and the shared config files of the LOTUS account): %w", err)
	}
	r.ok.Store(true)
	return nil
}

func (r *route53Provider) AppendRecords(ctx context.Context, zone string, recs []libdns.Record) ([]libdns.Record, error) {
	if err := r.check(ctx); err != nil {
		return nil, err
	}
	return r.p.AppendRecords(ctx, zone, recs)
}

func (r *route53Provider) DeleteRecords(ctx context.Context, zone string, recs []libdns.Record) ([]libdns.Record, error) {
	if err := r.check(ctx); err != nil {
		return nil, err
	}
	return r.p.DeleteRecords(ctx, zone, recs)
}
