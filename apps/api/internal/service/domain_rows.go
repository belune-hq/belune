package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/belune-hq/belune/internal/netshare"
	"github.com/belune-hq/belune/internal/proxy"
	"github.com/belune-hq/belune/internal/store/generated"
)

// DomainTakenError is a (hostname, path) that is already configured.
type DomainTakenError struct{ msg string }

func (e *DomainTakenError) Error() string { return e.msg }

// CreateDomainRow checks and inserts one domain of app. It writes NO proxy route:
// that is the caller's, or the application's next deploy.
func CreateDomainRow(ctx context.Context, q *generated.Queries, app generated.Application, params generated.CreateDomainParams) (generated.Domain, error) {
	if err := netshare.CheckChange(ctx, q, app, func(m *netshare.Member) {
		m.Domains = append(m.Domains, generated.Domain{Hostname: params.Hostname, ContainerPort: params.ContainerPort})
	}); err != nil {
		return generated.Domain{}, err
	}
	domain, err := q.CreateDomain(ctx, params)
	if err != nil {
		// (hostname, path) is unique. Adding shop.com/api twice is a mistake
		// the caller can fix, so say what happened rather than returning
		// something that reads as "the server is broken".
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return generated.Domain{}, &DomainTakenError{msg: fmt.Sprintf("%s%s is already configured",
				params.Hostname, strings.TrimSuffix(params.Path, "/"))}
		}
		return generated.Domain{}, fmt.Errorf("insert domain: %w", err)
	}
	return domain, nil
}

// HostTLSDisagreement says why hostname cannot take this TLS mode beside the
// domains already on it, or "".
func HostTLSDisagreement(ctx context.Context, q *generated.Queries, hostname, sslMode string, certID, dnsProviderID, excludeID pgtype.UUID) string {
	siblings, err := q.ListDomainsByHostname(ctx, hostname)
	if err != nil {
		// Not worth failing the request over — the reconciler still guards it.
		slog.Warn("domains: failed to check hostname TLS agreement", "hostname", hostname, "error", err)
		return ""
	}
	for _, s := range siblings {
		if excludeID.Valid && s.ID == excludeID {
			continue
		}
		if s.SslMode != sslMode {
			return fmt.Sprintf(
				"%s is already served with TLS mode %q on path %s. Every path on one hostname shares a certificate, so they must all use the same mode.",
				hostname, s.SslMode, s.Path,
			)
		}
		if sslMode == proxy.SSLModeDNSChallenge && s.DnsProviderID != dnsProviderID {
			return fmt.Sprintf(
				"%s already uses a different DNS provider on path %s. Every path on one hostname shares a certificate, so they must use the same provider.",
				hostname, s.Path,
			)
		}
		if sslMode == proxy.SSLModeCustom && s.CertificateID != certID {
			return fmt.Sprintf(
				"%s already serves a different certificate on path %s. Every path on one hostname shares a certificate.",
				hostname, s.Path,
			)
		}
	}
	return ""
}
