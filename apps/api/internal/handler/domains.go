package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/belune-hq/belune/internal/depwait"
	"github.com/belune-hq/belune/internal/instances"
	"github.com/belune-hq/belune/internal/netshare"
	"github.com/belune-hq/belune/internal/proxy"
	"github.com/belune-hq/belune/internal/server/middleware"
	"github.com/belune-hq/belune/internal/service"
	"github.com/belune-hq/belune/internal/store/generated"
)

// hostnameRegex validates RFC 1123 hostnames. Each label is 1–63 alphanumeric characters
// or internal hyphens; the full name must have at least one dot (or be "localhost").
var hostnameRegex = regexp.MustCompile(`^(([a-zA-Z0-9]([a-zA-Z0-9\-]{0,61}[a-zA-Z0-9])?\.)+[a-zA-Z]{2,}|localhost)$`)

// uuidToString converts a pgtype.UUID to its string representation.
func uuidToString(u pgtype.UUID) string {
	return uuid.UUID(u.Bytes).String()
}

var validFeatureTypes = map[string]bool{
	"basic_auth":   true,
	"redirect":     true,
	"headers":      true,
	"ip_allowlist": true,
	"rate_limit":   true,
}

var validSSLModes = map[string]bool{
	"automatic":               true,
	"custom":                  true,
	"off":                     true,
	proxy.SSLModeDNSChallenge: true,
}

// validateSSLMode returns a user-facing reason when the mode is not one of the
// four. Whether this Caddy can SERVE dns_challenge is a separate question,
// answered by checkDNSChallenge, because it depends on state and on who asks.
func validateSSLMode(mode string) string {
	if !validSSLModes[mode] {
		return "invalid ssl_mode: must be automatic, custom, dns_challenge, or off"
	}
	return ""
}

// coerceForceHTTPS stores the truth for a TLS-off domain: there is no HTTPS
// listener to redirect to, so the flag is false. A coercion, not a rejection, so
// no existing caller breaks. Caddy already ignores the flag for ssl_mode=off
// (routes.go), which is why legacy rows holding true are inert, not wrong in
// routing — only the stored value and what the UI said about it were.
func coerceForceHTTPS(sslMode string, forceHTTPS bool) bool {
	return forceHTTPS && sslMode != proxy.SSLModeOff
}

// validDomainHostname accepts an RFC 1123 hostname, or "*." followed by one. The
// wildcard form is syntactically valid here and rejected by wildcardNeedsDNS
// unless the domain uses the DNS challenge: Let's Encrypt issues wildcards over
// DNS-01 only, so anywhere else the domain would sit on "pending" for ever.
func validDomainHostname(hostname string) bool {
	return hostnameRegex.MatchString(strings.TrimPrefix(hostname, "*."))
}

// wildcardNeedsDNS returns a reason when a wildcard hostname is paired with a
// mode that cannot issue for it.
func wildcardNeedsDNS(hostname, sslMode string) string {
	if strings.HasPrefix(hostname, "*.") && sslMode != proxy.SSLModeDNSChallenge {
		return "wildcard hostnames need the DNS challenge: set ssl_mode to dns_challenge and choose a DNS provider"
	}
	return ""
}

// checkDNSChallenge applies the rules for the resolved dns_challenge state and
// returns the HTTP status and reason for a refusal, or 0.
//
// Only a CHANGE is gated — entering the mode, or switching provider. A save that
// leaves both alone (the dashboard re-sends every field on every edit) must not
// start failing because the proxy is mid-restart, nor because the row predates
// the withdrawal and has no provider; the reconciler degrades such a domain
// visibly instead. This is the enable-time gate; the reconciler is the other.
//
// Admin only: the provider's token can edit every zone it covers, so letting a
// project member point a domain at it lets them obtain a certificate for any name
// there.
func (h *Handler) checkDNSChallenge(r *http.Request, hostname, sslMode string, providerID pgtype.UUID, stored *generated.Domain) (int, string) {
	if sslMode != proxy.SSLModeDNSChallenge {
		return 0, ""
	}
	// The hostname is part of "unchanged": it is the input that decides WHICH names
	// the credential issues for. Left out, a member could rename an admin's
	// dns_challenge domain to "*.zone.com" and have the whole zone issued.
	unchanged := stored != nil &&
		stored.SslMode == proxy.SSLModeDNSChallenge &&
		stored.DnsProviderID == providerID &&
		stored.Hostname == hostname
	if unchanged {
		return 0, ""
	}
	if middleware.RoleFromContext(r.Context()) != "admin" {
		return http.StatusForbidden, "only an administrator can use the DNS challenge, because it issues with a DNS credential that can edit whole zones"
	}
	if !providerID.Valid {
		return http.StatusBadRequest, "the DNS challenge needs dns_provider_id: choose the provider that manages this domain's DNS"
	}
	prov, err := h.dnsProviderSvc.Get(r.Context(), providerID)
	if err != nil {
		return http.StatusBadRequest, "dns_provider_id does not match a DNS provider"
	}

	caps := h.capabilitySet(r)
	// "Could not ask" and "does not have it" send the operator different places,
	// so they are never merged into one message.
	if !caps.Known() {
		return http.StatusServiceUnavailable, "Belune could not reach the proxy to check it supports the DNS challenge. Try again in a moment."
	}
	module := proxy.DNSProviders[prov.Provider].Module
	if !caps.Has(module) {
		return http.StatusBadRequest, fmt.Sprintf(
			"this proxy does not include the %s module. The DNS challenge needs the Belune Caddy image (BELUNE_CADDY_IMAGE); the stock caddy image has no DNS provider modules.", module)
	}
	return 0, ""
}

// resolveDNSProviderID decides which provider a write stores. A request that is
// not in dns_challenge mode clears it, like certificate_id leaves custom; one in
// that mode keeps the stored provider when it omits the field, so an unrelated
// edit cannot detach it.
func resolveDNSProviderID(sslMode string, requested *string, stored pgtype.UUID) (pgtype.UUID, error) {
	if sslMode != proxy.SSLModeDNSChallenge {
		return pgtype.UUID{}, nil
	}
	if requested == nil {
		return stored, nil
	}
	if *requested == "" {
		return pgtype.UUID{}, nil
	}
	var id pgtype.UUID
	if err := id.Scan(*requested); err != nil {
		return pgtype.UUID{}, fmt.Errorf("invalid dns_provider_id")
	}
	return id, nil
}

// normalizeDomainPath puts a public path prefix into the one shape the database
// and Caddy both expect: rooted, and without a trailing slash unless it is the
// root itself.
//
// The empty string is the case that matters. `domains.path` is NOT NULL with a
// DEFAULT of '/', but sqlc always sends the column explicitly, so an unset field
// arrives as ” — which is not a default, it is a check-constraint violation at
// insert time. Every caller goes through here so that cannot happen.
func normalizeDomainPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return "/"
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	if p != "/" {
		p = strings.TrimRight(p, "/")
	}
	return p
}

// A path prefix is matched literally by Caddy, so it may contain only what can
// legitimately appear in a URL path. No wildcards in particular: the route
// builder derives "/api" and "/api/*" itself, so an operator who wrote the star
// would end up with "/api/*/*", which matches nothing they expect.
var domainPathRegex = regexp.MustCompile(`^/[A-Za-z0-9\-._~/]*$`)

// validateDomainPath returns a human reason an already-normalised path is
// unusable, or "" if it is fine.
func validateDomainPath(p string) string {
	if len(p) > 255 {
		return "path is too long (maximum 255 characters)"
	}
	if !domainPathRegex.MatchString(p) {
		return "path must start with / and may contain only letters, digits and - . _ ~ / — no wildcards or query strings"
	}
	if strings.Contains(p, "//") {
		return "path must not contain an empty segment (//)"
	}
	return ""
}

// normalizeInternalPath shapes the prefix prepended before the request reaches
// the app. Empty means "prepend nothing", which is what every domain did before
// this existed — so unlike the public path, empty is legitimate here and must NOT
// become "/": prepending a bare "/" would rewrite "/users" into "//users".
func normalizeInternalPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" || p == "/" {
		return ""
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return strings.TrimRight(p, "/")
}

// validateInternalPath returns a human reason an already-normalised internal path
// is unusable, or "".
func validateInternalPath(p string) string {
	if p == "" {
		return ""
	}
	if len(p) > 255 {
		return "internal path is too long (maximum 255 characters)"
	}
	if !domainPathRegex.MatchString(p) {
		return "internal path must start with / and may contain only letters, digits and - . _ ~ / — no wildcards or query strings"
	}
	if strings.Contains(p, "//") {
		return "internal path must not contain an empty segment (//)"
	}
	return ""
}

// checkHostTLSAgreement rejects a domain whose TLS choice contradicts the other
// paths already served on the same hostname, returning a human reason or "".
//
// Every path on a hostname is served by one certificate — Caddy selects it by
// SNI, which knows nothing about paths — so "shop.com/ is automatic but
// shop.com/api is off" is not a configuration, it is a contradiction. The
// reconciler warns and keeps the first when it meets this, but a warning in a log
// nobody reads is a poor substitute for refusing to create the state at all.
//
// excludeID skips the row being updated, which would otherwise conflict with
// itself.
func (h *Handler) checkHostTLSAgreement(ctx context.Context, hostname, sslMode string, certID, dnsProviderID, excludeID pgtype.UUID) string {
	siblings, err := h.queries.ListDomainsByHostname(ctx, hostname)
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

//apidoc:tag applications/domains
//apidoc:title Get Domains
//apidoc:order 1
func (h *Handler) ListDomains(w http.ResponseWriter, r *http.Request) {
	applicationID := chi.URLParam(r, "applicationId")
	var applicationUUID pgtype.UUID
	if err := applicationUUID.Scan(applicationID); err != nil {
		writeError(w, http.StatusBadRequest, "invalid application id")
		return
	}

	if !h.canAccessApplication(r, applicationUUID) {
		writeError(w, http.StatusForbidden, "access denied")
		return
	}

	domains, err := h.queries.ListDomainsByApplicationWithFeatures(r.Context(), applicationUUID)
	if err != nil {
		writeServerError(w, r, "failed to list domains", err)
		return
	}

	notApplied := h.notAppliedByRoute()
	out := make([]domainListItem, len(domains))
	for i, d := range domains {
		out[i] = domainListItem{
			ListDomainsByApplicationWithFeaturesRow: d,
			NotApplied:                              notApplied[routeKey{d.Hostname, d.Path}],
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// Two wrappers, one per sqlc row type, rather than converting one row into the
// other: a column added to domains later would otherwise be dropped from one
// response silently, and the SQL comment on GetDomainWithFeatures exists to keep
// the two shapes identical. Embedding keeps the row's fields promoted inline, so
// the wire shape only gains not_applied.
type domainListItem struct {
	generated.ListDomainsByApplicationWithFeaturesRow
	NotApplied []notAppliedFeature `json:"not_applied,omitempty"`
}

type domainDetail struct {
	generated.GetDomainWithFeaturesRow
	NotApplied []notAppliedFeature `json:"not_applied,omitempty"`
}

// notAppliedFeature is a configured feature the proxy reconciler is serving a
// domain WITHOUT. Present only for a condition that has outlasted the grace
// period in notAppliedByRoute.
type notAppliedFeature struct {
	FeatureType string    `json:"feature_type"`
	Reason      string    `json:"reason"`
	Since       time.Time `json:"since"`
}

type routeKey struct{ hostname, path string }

// minNotAppliedGrace is the shortest a degradation must persist before it is
// reported, however short the reconcile interval is. Erring long is free: the
// condition this reports is permanent in the case that matters, so a minute of
// silence costs nothing, while reporting a blip claims something untrue.
const minNotAppliedGrace = time.Minute

// notAppliedByRoute reports what the reconciler observed it had to strip,
// because it is the only component that knows what was actually pushed to Caddy.
// The capability probe cannot say: it reads unknown for ever behind a proxy
// Belune cannot exec into, and a warning on "unknown" would fire for every
// operator during every update, when Caddy is briefly unprobeable.
//
// Time is the filter. Only a degradation older than two reconcile intervals is
// reported, which a restart-time blip (self-heals in seconds) never reaches and
// a permanent one always does. A pass count would not do: the 3s lost-config
// probe can fire two passes seconds apart during one restart.
//
// GET /api/maintenance/proxy deliberately stays UNFILTERED: it is the debugging
// view, and an operator who went looking should see the raw state.
//
// Callers look up only the hostname+path of rows they are already returning, so
// the install-wide list never leaks another project's hostnames.
func (h *Handler) notAppliedByRoute() map[routeKey][]notAppliedFeature {
	if h.reconciler == nil {
		return nil
	}
	st := h.reconciler.Status()
	// ⚠️ Floored, because a zero IntervalSeconds would make the grace period zero
	// and report every transient degradation at once — and zero is what an
	// unconfigured or stubbed reconciler reports. That is the unsafe direction
	// (a Caddy restarting during an update would light up every feature it
	// briefly could not confirm) and it is the same zero-value trap as a rate
	// limit's max_events, which this feature exists to guard against.
	grace := max(2*time.Duration(st.IntervalSeconds)*time.Second, minNotAppliedGrace)
	now := time.Now()

	var out map[routeKey][]notAppliedFeature
	for _, d := range st.Degraded {
		if now.Sub(d.Since) < grace {
			continue
		}
		if out == nil {
			out = map[routeKey][]notAppliedFeature{}
		}
		k := routeKey{d.Hostname, d.Path}
		out[k] = append(out[k], notAppliedFeature{FeatureType: d.Feature, Reason: d.Reason, Since: d.Since})
	}
	return out
}

// GetDomain returns one domain in the same shape ListDomains returns it.
//
// Exists for the polling case a list does not serve well: tls_status moves
// unknown -> pending -> active on its own schedule, so a script that adds a
// domain and waits for TLS has to re-read that one row. Without this it must
// fetch every domain on the application and filter, on every poll.
//
// Access is canAccessDomain, which resolves the DOMAIN's own owner rather than
// trusting the {applicationId} in the path — the same check UpdateDomain and
// RemoveDomain use.
//
//apidoc:tag applications/domains
//apidoc:title Get Domain
//apidoc:description One domain, in the shape the list returns. Useful for polling `tls_status`, which moves from `pending` to `active` on its own once a certificate issues.
//apidoc:order 2
func (h *Handler) GetDomain(w http.ResponseWriter, r *http.Request) {
	domainID := chi.URLParam(r, "domainId")
	var domainUUID pgtype.UUID
	if err := domainUUID.Scan(domainID); err != nil {
		writeError(w, http.StatusBadRequest, "invalid domain id")
		return
	}

	if !h.canAccessDomain(r, domainUUID) {
		writeError(w, http.StatusForbidden, "access denied")
		return
	}

	domain, err := h.queries.GetDomainWithFeatures(r.Context(), domainUUID)
	if err != nil {
		writeError(w, http.StatusNotFound, "domain not found")
		return
	}

	writeJSON(w, http.StatusOK, domainDetail{
		GetDomainWithFeaturesRow: domain,
		NotApplied:               h.notAppliedByRoute()[routeKey{domain.Hostname, domain.Path}],
	})
}

type addDomainRequest struct {
	Hostname      string `json:"hostname"`
	Path          string `json:"path,omitempty"`
	StripPath     bool   `json:"strip_path,omitempty"`
	InternalPath  string `json:"internal_path,omitempty"`
	SSLEnabled    bool   `json:"ssl_enabled"`
	ContainerPort *int32 `json:"container_port,omitempty"`
	ForceHTTPS    *bool  `json:"force_https,omitempty"`
	SSLMode       string `json:"ssl_mode,omitempty"`
	SSLProvider   string `json:"ssl_provider,omitempty"`
	CertificateID string `json:"certificate_id,omitempty"`
	// DNSProviderID selects the DNS provider for ssl_mode=dns_challenge.
	DNSProviderID  *string         `json:"dns_provider_id,omitempty"`
	AdvancedConfig json.RawMessage `json:"advanced_config,omitempty"`
}

//apidoc:tag applications/domains
//apidoc:title Create Domain
//apidoc:order 3
func (h *Handler) AddDomain(w http.ResponseWriter, r *http.Request) {
	applicationID := chi.URLParam(r, "applicationId")
	var applicationUUID pgtype.UUID
	if err := applicationUUID.Scan(applicationID); err != nil {
		writeError(w, http.StatusBadRequest, "invalid application id")
		return
	}

	if !h.canAccessApplication(r, applicationUUID) {
		writeError(w, http.StatusForbidden, "access denied")
		return
	}

	if app, err := h.queries.GetApplication(r.Context(), applicationUUID); err == nil && app.RunMode == depwait.RunModeJob {
		writeError(w, http.StatusBadRequest, depwait.JobRefusal("domains"))
		return
	}

	var req addDomainRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	if req.Hostname == "" {
		writeError(w, http.StatusBadRequest, "hostname is required")
		return
	}
	if !validDomainHostname(req.Hostname) {
		writeError(w, http.StatusBadRequest, "invalid hostname format")
		return
	}

	// Defaults
	sslMode := "automatic"
	if req.SSLMode != "" {
		if reason := validateSSLMode(req.SSLMode); reason != "" {
			writeError(w, http.StatusBadRequest, reason)
			return
		}
		sslMode = req.SSLMode
	}
	if reason := wildcardNeedsDNS(req.Hostname, sslMode); reason != "" {
		writeError(w, http.StatusBadRequest, reason)
		return
	}
	forceHTTPS := req.SSLEnabled
	if req.ForceHTTPS != nil {
		forceHTTPS = *req.ForceHTTPS
	}
	forceHTTPS = coerceForceHTTPS(sslMode, forceHTTPS)

	certUUID, err := parseCertificateID(sslMode, req.CertificateID)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	dnsProviderID, err := resolveDNSProviderID(sslMode, req.DNSProviderID, pgtype.UUID{})
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if status, reason := h.checkDNSChallenge(r, req.Hostname, sslMode, dnsProviderID, nil); reason != "" {
		writeError(w, status, reason)
		return
	}

	path := normalizeDomainPath(req.Path)
	if reason := validateDomainPath(path); reason != "" {
		writeError(w, http.StatusBadRequest, reason)
		return
	}
	internalPath := normalizeInternalPath(req.InternalPath)
	if reason := validateInternalPath(internalPath); reason != "" {
		writeError(w, http.StatusBadRequest, reason)
		return
	}
	if reason := h.checkHostTLSAgreement(r.Context(), req.Hostname, sslMode, certUUID, dnsProviderID, pgtype.UUID{}); reason != "" {
		writeError(w, http.StatusBadRequest, reason)
		return
	}

	params := generated.CreateDomainParams{
		ApplicationID:  applicationUUID,
		Hostname:       req.Hostname,
		SslEnabled:     req.SSLEnabled,
		ForceHttps:     forceHTTPS,
		SslMode:        sslMode,
		SslProvider:    pgtype.Text{String: req.SSLProvider, Valid: req.SSLProvider != ""},
		CertificateID:  certUUID,
		DnsProviderID:  dnsProviderID,
		AdvancedConfig: req.AdvancedConfig,
		Path:           path,
		StripPath:      req.StripPath,
		InternalPath:   internalPath,
	}
	domainPort, err := service.ValidateDomainContainerPort(req.ContainerPort)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	params.ContainerPort = domainPort

	domain, err := h.createDomainRecord(r.Context(), applicationID, applicationUUID, params)
	if err != nil {
		var refusal *netshare.RefusalError
		if errors.As(err, &refusal) {
			writeError(w, http.StatusBadRequest, refusal.Error())
			return
		}
		if errors.Is(err, errDomainConflict) {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		if errors.Is(err, errDomainProxyFailed) {
			writeServerError(w, r, "failed to configure proxy for domain", err)
			return
		}
		if errors.Is(err, errDomainResolveFailed) {
			writeServerError(w, r, "failed to resolve project", err)
			return
		}
		writeServerError(w, r, "failed to add domain", err)
		return
	}

	h.audit(r, "add_domain", "domain", uuidToString(domain.ID), map[string]any{"hostname": req.Hostname})

	writeJSON(w, http.StatusCreated, domain)
}

type updateDomainRequest struct {
	Hostname string `json:"hostname"`
	// Pointers, so "field absent" and "field set to root" stay distinguishable. A
	// client that does not know about paths must leave a domain's path alone, not
	// silently move it back to the root.
	Path         *string `json:"path,omitempty"`
	StripPath    *bool   `json:"strip_path,omitempty"`
	InternalPath *string `json:"internal_path,omitempty"`
	// Pointers for the same reason: UpdateDomain writes both unconditionally, and
	// a bool decodes an absent field as false, so omitting them used to switch a
	// domain's TLS flag and HTTPS redirect off.
	SSLEnabled    *bool  `json:"ssl_enabled"`
	ContainerPort *int32 `json:"container_port,omitempty"`
	ForceHTTPS    *bool  `json:"force_https"`
	SSLMode       string `json:"ssl_mode"`
	SSLProvider   string `json:"ssl_provider,omitempty"`
	CertificateID string `json:"certificate_id,omitempty"`
	// DNSProviderID: absent keeps the stored provider, "" detaches it.
	DNSProviderID  *string         `json:"dns_provider_id,omitempty"`
	AdvancedConfig json.RawMessage `json:"advanced_config,omitempty"`
}

//apidoc:tag applications/domains
//apidoc:title Update Domain
//apidoc:order 4
func (h *Handler) UpdateDomain(w http.ResponseWriter, r *http.Request) {
	domainID := chi.URLParam(r, "domainId")
	var domainUUID pgtype.UUID
	if err := domainUUID.Scan(domainID); err != nil {
		writeError(w, http.StatusBadRequest, "invalid domain id")
		return
	}

	if !h.canAccessDomain(r, domainUUID) {
		writeError(w, http.StatusForbidden, "access denied")
		return
	}

	var req updateDomainRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	if req.Hostname == "" {
		writeError(w, http.StatusBadRequest, "hostname is required")
		return
	}
	if !validDomainHostname(req.Hostname) {
		writeError(w, http.StatusBadRequest, "invalid hostname format")
		return
	}
	if req.SSLMode != "" {
		if reason := validateSSLMode(req.SSLMode); reason != "" {
			writeError(w, http.StatusBadRequest, reason)
			return
		}
	}
	// Fetch existing domain to detect hostname changes, and to fall back for
	// every field the request omits.
	oldDomain, err := h.queries.GetDomain(r.Context(), domainUUID)
	if err != nil {
		writeError(w, http.StatusNotFound, "domain not found")
		return
	}

	// ⚠️ An omitted ssl_mode falls back to the STORED mode, not to
	// "automatic". Defaulting it here used to silently downgrade TLS on a PUT
	// that only meant to change something else: a domain on "off" (TLS
	// terminated in front of Belune) started an ACME request that could not
	// validate, and a domain on "custom" (a Cloudflare Origin CA cert) had its
	// certificate_id cleared, stopped serving the uploaded certificate, and
	// began requesting one for a hostname that resolves to Cloudflare. Both
	// are documented, supported configurations.
	//
	// parseCertificateID is below the fallback for the same reason: with the
	// mode resolved from storage, "custom with no certificate_id passed" means
	// "keep the certificate it already has", not "reject the request".
	sslMode := oldDomain.SslMode
	if req.SSLMode != "" {
		sslMode = req.SSLMode
	}
	certUUID := oldDomain.CertificateID
	if req.CertificateID != "" || req.SSLMode != "" {
		certUUID, err = parseCertificateID(sslMode, req.CertificateID)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	if sslMode != proxy.SSLModeCustom {
		// Leaving a stale id behind would make a later switch back to custom
		// silently serve a certificate the caller never re-specified.
		certUUID = pgtype.UUID{}
	}
	// Resolved the same way as the certificate: the stored provider is kept when
	// the request omits it, and cleared on leaving the mode so a later switch back
	// cannot pick up a credential nobody re-chose.
	dnsProviderID, err := resolveDNSProviderID(sslMode, req.DNSProviderID, oldDomain.DnsProviderID)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if reason := wildcardNeedsDNS(req.Hostname, sslMode); reason != "" {
		writeError(w, http.StatusBadRequest, reason)
		return
	}
	if status, reason := h.checkDNSChallenge(r, req.Hostname, sslMode, dnsProviderID, &oldDomain); reason != "" {
		writeError(w, status, reason)
		return
	}

	path, stripPath := oldDomain.Path, oldDomain.StripPath
	internalPath := oldDomain.InternalPath
	if req.Path != nil {
		path = normalizeDomainPath(*req.Path)
		if reason := validateDomainPath(path); reason != "" {
			writeError(w, http.StatusBadRequest, reason)
			return
		}
	}
	if req.StripPath != nil {
		stripPath = *req.StripPath
	}
	if req.InternalPath != nil {
		internalPath = normalizeInternalPath(*req.InternalPath)
		if reason := validateInternalPath(internalPath); reason != "" {
			writeError(w, http.StatusBadRequest, reason)
			return
		}
	}
	// Excludes this row: a domain must not be found to contradict itself.
	// ⚠️ sslMode, not req.SSLMode: the resolved mode is what will be written,
	// and an omitted field is "" — which every sibling row mismatches, so the
	// request got refused for disagreeing with the mode it was about to keep.
	if reason := h.checkHostTLSAgreement(r.Context(), req.Hostname, sslMode, certUUID, dnsProviderID, domainUUID); reason != "" {
		writeError(w, http.StatusBadRequest, reason)
		return
	}

	// ⚠️ Every column UpdateDomain writes falls back to storage when the request
	// omits it. This statement has wiped ssl_mode (v0.1.20) and container_port
	// (v0.1.23), each time while a sibling field sat unprotected beside it, so the
	// audit here is of the WHOLE statement: ssl_enabled and force_https (a bool
	// decodes absent as false), ssl_provider, ssl_credentials_encrypted (never
	// written by any request — passing nothing sent NULL), and advanced_config.
	sslEnabled, forceHTTPS := oldDomain.SslEnabled, oldDomain.ForceHttps
	if req.SSLEnabled != nil {
		sslEnabled = *req.SSLEnabled
	}
	if req.ForceHTTPS != nil {
		forceHTTPS = *req.ForceHTTPS
	}
	forceHTTPS = coerceForceHTTPS(sslMode, forceHTTPS)
	sslProvider := oldDomain.SslProvider
	if req.SSLProvider != "" {
		sslProvider = pgtype.Text{String: req.SSLProvider, Valid: true}
	}
	advancedConfig := oldDomain.AdvancedConfig
	if len(req.AdvancedConfig) > 0 {
		advancedConfig = req.AdvancedConfig
	}

	params := generated.UpdateDomainParams{
		ID:                      domainUUID,
		Hostname:                req.Hostname,
		SslEnabled:              sslEnabled,
		ForceHttps:              forceHTTPS,
		SslMode:                 sslMode,
		SslProvider:             sslProvider,
		SslCredentialsEncrypted: oldDomain.SslCredentialsEncrypted,
		CertificateID:           certUUID,
		DnsProviderID:           dnsProviderID,
		AdvancedConfig:          advancedConfig,
		// Carried over unless the request says otherwise. The update statement
		// writes path unconditionally, so defaulting here would quietly move a
		// domain back to the root every time anyone edited its port or TLS mode.
		Path:         path,
		StripPath:    stripPath,
		InternalPath: internalPath,
	}
	// ⚠️ The same fallback rule as path and ssl_mode above, and for the same
	// reason: UpdateDomain writes container_port unconditionally, so an
	// omitting PUT must carry the stored override forward. Defaulting here
	// sent the domain back to the resolved port, so editing a domain's TLS
	// mode silently dropped a per-domain port and the route started pointing
	// at the application's own port instead.
	//
	// nil means absent and keeps the stored value; an explicit 0 still
	// clears, which is how a caller removes an override.
	params.ContainerPort = oldDomain.ContainerPort
	if req.ContainerPort != nil {
		domainPort, err := service.ValidateDomainContainerPort(req.ContainerPort)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		params.ContainerPort = domainPort
	}

	owner, err := h.queries.GetApplication(r.Context(), oldDomain.ApplicationID)
	if err != nil {
		writeServerError(w, r, "failed to read application", err)
		return
	}
	if writePortRefusal(w, r, netshare.CheckChange(r.Context(), h.queries, owner, func(m *netshare.Member) {
		for i := range m.Domains {
			if m.Domains[i].ID == domainUUID {
				m.Domains[i].ContainerPort = params.ContainerPort
				m.Domains[i].Hostname = params.Hostname
			}
		}
	})) {
		return
	}

	domain, err := h.queries.UpdateDomain(r.Context(), params)
	if err != nil {
		writeServerError(w, r, "failed to update domain", err)
		return
	}

	// Policies first, route after: see syncDNSPolicies. Also when LEAVING the mode,
	// so the policy stops naming a hostname it no longer issues for.
	if oldDomain.SslMode == proxy.SSLModeDNSChallenge || sslMode == proxy.SSLModeDNSChallenge {
		h.syncDNSPolicies(r.Context())
	}

	// Rebuild proxy route: remove old hostname (which may equal new), then
	// AddRoute below installs the fresh config. Failure here is logged but
	// non-fatal — a stale route is preferable to a 500 on the update endpoint.
	if err := h.proxy.RemoveRoute(r.Context(), oldDomain.Hostname, oldDomain.Path); err != nil {
		slog.Warn("update domain: failed to remove stale proxy route", "hostname", oldDomain.Hostname, "path", oldDomain.Path, "error", err)
	}

	// Resolve container name and port for the proxy route
	row, err := h.queries.GetApplicationWithProjectSlug(r.Context(), domain.ApplicationID)
	if err != nil {
		slog.Error("failed to resolve application for proxy update", "error", err)
		writeJSON(w, http.StatusOK, domain)
		return
	}

	port := proxy.ResolveUpstreamPort(params.ContainerPort, row.ContainerPort)

	// Load route features for this domain
	features := h.loadRouteFeatures(r, domainUUID)
	cert := h.domainCertificate(r.Context(), domain)

	// Resolved BEFORE touching Caddy: AddRoute removes any existing route first, so
	// a failure after that point would leave the domain with no route at all. On a
	// resolve failure the live route is left exactly as it is.
	containerNames, resolveErr := instances.RoutableContainerNames(r.Context(), h.queries, domain.ApplicationID)
	if resolveErr != nil {
		slog.Error("failed to resolve container for proxy route; live route left untouched", "hostname", req.Hostname, "error", resolveErr)
	} else if err := h.proxy.AddRoute(r.Context(), proxy.RouteConfig{
		Hostname:       req.Hostname,
		Upstreams:      proxy.UpstreamURLs(port, containerNames...),
		TLS:            sslEnabled,
		ForceHTTPS:     forceHTTPS,
		SSLMode:        sslMode,
		SSLProvider:    sslProvider.String,
		CertPEM:        cert.CertPEM,
		KeyPEM:         cert.KeyPEM,
		Features:       features,
		AdvancedConfig: advancedConfig,
	}); err != nil {
		slog.Error("failed to update proxy route", "hostname", req.Hostname, "error", err)
	}

	h.enqueueTLSProbe(domainID)

	h.audit(r, "update_domain", "domain", domainID, map[string]any{"hostname": req.Hostname})

	writeJSON(w, http.StatusOK, domain)
}

// parseCertificateID validates the certificate selection against the SSL mode.
// Only ssl_mode=custom serves an uploaded certificate, and it cannot do so
// without one; any other mode clears the reference, so a domain switched away
// from custom stops pinning a certificate against deletion.
func parseCertificateID(sslMode, certificateID string) (pgtype.UUID, error) {
	var id pgtype.UUID
	if sslMode != proxy.SSLModeCustom {
		return id, nil
	}
	if certificateID == "" {
		return id, fmt.Errorf("ssl_mode custom requires certificate_id")
	}
	if err := id.Scan(certificateID); err != nil {
		return pgtype.UUID{}, fmt.Errorf("invalid certificate_id")
	}
	return id, nil
}

// domainCertificate returns the decrypted PEM pair a domain serves. A lookup or
// decrypt failure is logged and treated as "no certificate": SetupTLS then
// reports a TLS failure for that hostname rather than failing the whole request
// and leaving the domain unrouted.
func (h *Handler) domainCertificate(ctx context.Context, domain generated.Domain) proxy.HostCertificate {
	cert, err := proxy.ResolveCertificate(ctx, h.queries, h.cfg.Keyring, domain)
	if err != nil {
		slog.Error("failed to resolve domain certificate", "hostname", domain.Hostname, "error", err)
	}
	return cert
}

// loadRouteFeatures fetches route features from DB and converts to proxy.RouteFeature slice.
func (h *Handler) loadRouteFeatures(r *http.Request, domainID pgtype.UUID) []proxy.RouteFeature {
	dbFeatures, err := h.queries.ListRouteFeaturesByDomain(r.Context(), domainID)
	if err != nil {
		slog.Warn("failed to load route features", "domain_id", domainID, "error", err)
		return nil
	}
	var features []proxy.RouteFeature
	for _, f := range dbFeatures {
		features = append(features, proxy.RouteFeature{
			Type:    f.FeatureType,
			Config:  json.RawMessage(f.Config),
			Enabled: f.Enabled,
		})
	}
	return features
}

// --- Route Feature CRUD ---

//apidoc:tag applications/domains
//apidoc:title Get Route Features
//apidoc:order 6
func (h *Handler) ListRouteFeatures(w http.ResponseWriter, r *http.Request) {
	domainID := chi.URLParam(r, "domainId")
	var domainUUID pgtype.UUID
	if err := domainUUID.Scan(domainID); err != nil {
		writeError(w, http.StatusBadRequest, "invalid domain id")
		return
	}

	if !h.canAccessDomain(r, domainUUID) {
		writeError(w, http.StatusForbidden, "access denied")
		return
	}

	features, err := h.queries.ListRouteFeaturesByDomain(r.Context(), domainUUID)
	if err != nil {
		writeServerError(w, r, "failed to list route features", err)
		return
	}

	writeJSON(w, http.StatusOK, features)
}

type upsertRouteFeatureRequest struct {
	FeatureType string          `json:"feature_type"`
	Config      json.RawMessage `json:"config"`
	Enabled     bool            `json:"enabled"`
}

//apidoc:tag applications/domains
//apidoc:title Upsert Route Feature
//apidoc:order 7
func (h *Handler) UpsertRouteFeature(w http.ResponseWriter, r *http.Request) {
	domainID := chi.URLParam(r, "domainId")
	var domainUUID pgtype.UUID
	if err := domainUUID.Scan(domainID); err != nil {
		writeError(w, http.StatusBadRequest, "invalid domain id")
		return
	}

	if !h.canAccessDomain(r, domainUUID) {
		writeError(w, http.StatusForbidden, "access denied")
		return
	}

	var req upsertRouteFeatureRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	if !validFeatureTypes[req.FeatureType] {
		writeError(w, http.StatusBadRequest, "invalid feature_type: must be basic_auth, redirect, headers, ip_allowlist, or rate_limit")
		return
	}

	// ⛔ What is STORED is the normalised config, never req.Config. Parsing only
	// validates and its result is discarded, so storing what arrived would write a
	// basic_auth plaintext password to Postgres, return it from every later read,
	// and hand it to the route builder. NormalizeFeatureConfig hashes a password,
	// leaves a supplied hash exactly as it came, and returns every other type
	// byte-for-byte; the normalised form is then validated like any stored config.
	//
	// The saved row is passed along for every type and used only by basic_auth, so
	// that re-saving an existing config is never judged as if it were new.
	var storedConfig json.RawMessage
	if stored, ok := h.storedRouteFeature(r, domainUUID, req.FeatureType, pgtype.UUID{}); ok {
		storedConfig = stored.Config
	}
	config, err := proxy.NormalizeFeatureConfig(req.FeatureType, req.Config, storedConfig)
	if err != nil {
		if errors.Is(err, proxy.ErrHashFailed) {
			writeServerError(w, r, "failed to hash the basic_auth password", err)
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if _, err := proxy.ParseFeatureConfig(req.FeatureType, config); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	// Gate 1: refuse to enable a feature the running Caddy provably cannot serve.
	// It is UX, not protection — the reconciler's degradation is what keeps a
	// domain serving — so it fires only when the probe SAW the module set and the
	// module is not in it. An unknown probe (Caddy restarting) allows the write:
	// refusing legitimate work because Caddy blinked is worse than no gate.
	// Disabling is never refused, and neither list nor delete is gated, so an
	// operator who moves to a Caddy without the module can still clean up.
	if module := proxy.RequiredModule(req.FeatureType); module != "" && req.Enabled {
		if set := h.capabilitySet(r); set.Known() && !set.Has(module) {
			writeError(w, http.StatusBadRequest, req.FeatureType+" cannot be enabled: it needs the Caddy module "+module+
				", which the running Caddy does not have. Any "+req.FeatureType+" settings already saved for this or other domains stay stored and apply once the module is available (use the Belune Caddy image)")
			return
		}
	}

	feature, err := h.queries.UpsertRouteFeature(r.Context(), generated.UpsertRouteFeatureParams{
		DomainID:    domainUUID,
		FeatureType: req.FeatureType,
		Config:      config,
		Enabled:     req.Enabled,
	})
	if err != nil {
		writeServerError(w, r, "failed to upsert route feature", err)
		return
	}

	h.auditRouteFeature(r, "upsert_route_feature", domainUUID, uuidToString(feature.ID), feature.FeatureType, feature.Enabled)

	// Rebuild proxy route with updated features
	h.rebuildDomainRoute(r, domainUUID)

	writeJSON(w, http.StatusOK, feature)
}

// storedRouteFeature returns the saved row for a domain, by type or (when id is
// valid) by id. The second result is false when there is none.
func (h *Handler) storedRouteFeature(r *http.Request, domainID pgtype.UUID, featureType string, id pgtype.UUID) (generated.DomainRouteFeature, bool) {
	rows, err := h.queries.ListRouteFeaturesByDomain(r.Context(), domainID)
	if err != nil {
		return generated.DomainRouteFeature{}, false
	}
	for _, f := range rows {
		if (id.Valid && f.ID == id) || (!id.Valid && f.FeatureType == featureType) {
			return f, true
		}
	}
	return generated.DomainRouteFeature{}, false
}

// auditRouteFeature records a route feature being set, changed or removed. Turning
// basic auth or an allowlist on or off on a public route is exactly the event that
// should leave a trace.
//
// ⛔ The details name the hostname, the type and whether it is on, and never the
// config. For basic_auth that is a hash today and a plaintext password in the
// request that produced it; the audit log records key NAMES and never values for
// this reason, and the config is the one place here a secret could escape.
func (h *Handler) auditRouteFeature(r *http.Request, action string, domainID pgtype.UUID, featureID, featureType string, enabled bool) {
	details := map[string]any{"feature_type": featureType, "enabled": enabled}
	if domain, err := h.queries.GetDomain(r.Context(), domainID); err == nil {
		details["hostname"] = domain.Hostname
	}
	h.audit(r, action, "route_feature", featureID, details)
}

//apidoc:tag applications/domains
//apidoc:title Delete Route Feature
//apidoc:order 8
func (h *Handler) DeleteRouteFeature(w http.ResponseWriter, r *http.Request) {
	featureID := chi.URLParam(r, "featureId")
	var featureUUID pgtype.UUID
	if err := featureUUID.Scan(featureID); err != nil {
		writeError(w, http.StatusBadRequest, "invalid feature id")
		return
	}

	domainID := chi.URLParam(r, "domainId")
	var domainUUID pgtype.UUID
	if err := domainUUID.Scan(domainID); err != nil {
		writeError(w, http.StatusBadRequest, "invalid domain id")
		return
	}

	if !h.canAccessDomain(r, domainUUID) {
		writeError(w, http.StatusForbidden, "access denied")
		return
	}

	// ⚠️ Keyed on the domain as well as the feature — see the query. The gate
	// above authorizes the {domainId} in the path; nothing tied this
	// {featureId} to it, so a caller could name a domain it may reach and ANY
	// feature id and delete it. That is a cross-project destructive write: it
	// strips an ip_allowlist or basic_auth control off another project's live
	// public route. Reproduced with a project-pinned token before this.
	//
	// 404 on no rows, so "belongs to another domain" and "does not exist" are
	// the same answer — the id is the only thing protecting it.

	// Read before deleting: the row is gone afterwards, and the audit entry should
	// say WHAT was removed, not just that something was.
	before, _ := h.storedRouteFeature(r, domainUUID, "", featureUUID)

	deleted, err := h.queries.DeleteRouteFeature(r.Context(), generated.DeleteRouteFeatureParams{
		ID:       featureUUID,
		DomainID: domainUUID,
	})
	if err != nil {
		writeServerError(w, r, "failed to delete route feature", err)
		return
	}
	if deleted == 0 {
		writeError(w, http.StatusNotFound, "route feature not found")
		return
	}

	h.auditRouteFeature(r, "delete_route_feature", domainUUID, featureID, before.FeatureType, before.Enabled)

	// Rebuild proxy route with updated features
	h.rebuildDomainRoute(r, domainUUID)

	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// rebuildDomainRoute removes and re-adds the proxy route for a domain with current config + features.
func (h *Handler) rebuildDomainRoute(r *http.Request, domainID pgtype.UUID) {
	domain, err := h.queries.GetDomain(r.Context(), domainID)
	if err != nil {
		slog.Warn("rebuildDomainRoute: failed to get domain", "error", err)
		return
	}

	row, err := h.queries.GetApplicationWithProjectSlug(r.Context(), domain.ApplicationID)
	if err != nil {
		slog.Warn("rebuildDomainRoute: failed to resolve application", "error", err)
		return
	}

	port := proxy.ResolveUpstreamPort(domain.ContainerPort, row.ContainerPort)

	features := h.loadRouteFeatures(r, domainID)
	cert := h.domainCertificate(r.Context(), domain)

	// Resolved before the removal below, never after: remove-then-fail would leave
	// the domain with no route at all.
	containerNames, err := instances.RoutableContainerNames(r.Context(), h.queries, domain.ApplicationID)
	if err != nil {
		slog.Error("rebuildDomainRoute: failed to resolve container; live route left untouched", "hostname", domain.Hostname, "path", domain.Path, "error", err)
		return
	}

	if err := h.proxy.RemoveRoute(r.Context(), domain.Hostname, domain.Path); err != nil {
		slog.Warn("rebuildDomainRoute: failed to remove proxy route", "hostname", domain.Hostname, "path", domain.Path, "error", err)
	}
	if err := h.proxy.AddRoute(r.Context(), proxy.RouteConfig{
		Hostname:       domain.Hostname,
		Path:           domain.Path,
		StripPath:      domain.StripPath,
		Upstreams:      proxy.UpstreamURLs(port, containerNames...),
		TLS:            domain.SslEnabled,
		ForceHTTPS:     domain.ForceHttps,
		SSLMode:        domain.SslMode,
		SSLProvider:    domain.SslProvider.String,
		CertPEM:        cert.CertPEM,
		KeyPEM:         cert.KeyPEM,
		Features:       features,
		AdvancedConfig: domain.AdvancedConfig,
	}); err != nil {
		slog.Warn("rebuildDomainRoute: failed to add proxy route", "hostname", domain.Hostname, "error", err)
	}
}

//apidoc:tag applications/domains
func (h *Handler) RemoveDomain(w http.ResponseWriter, r *http.Request) {
	domainID := chi.URLParam(r, "domainId")
	var domainUUID pgtype.UUID
	if err := domainUUID.Scan(domainID); err != nil {
		writeError(w, http.StatusBadRequest, "invalid domain id")
		return
	}

	// Owner-only: shared access grants full operational use of the project's
	// domains, but not the right to remove one.
	if !h.isDomainOwner(r, domainUUID) {
		writeError(w, http.StatusForbidden, "access denied")
		return
	}

	// Fetch domain to get hostname for proxy removal
	domain, err := h.queries.GetDomain(r.Context(), domainUUID)
	if err != nil {
		writeError(w, http.StatusNotFound, "domain not found")
		return
	}

	// Remove Caddy proxy route first — if it fails, don't delete from DB
	if err := h.proxy.RemoveRoute(r.Context(), domain.Hostname, domain.Path); err != nil {
		slog.Error("failed to remove proxy route for domain", "hostname", domain.Hostname, "path", domain.Path, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to remove proxy route for domain")
		return
	}

	// Delete from database
	if err := h.queries.DeleteDomain(r.Context(), domainUUID); err != nil {
		writeServerError(w, r, "failed to remove domain", err)
		return
	}

	if domain.SslMode == proxy.SSLModeDNSChallenge {
		h.syncDNSPolicies(r.Context())
	}

	h.audit(r, "remove_domain", "domain", domainID, map[string]any{"hostname": domain.Hostname})

	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// These let createDomainRecord and ProvisionDomain report the failures their
// callers must distinguish without knowing anything about HTTP.
var (
	errDomainConflict = errors.New("domain conflict")
	// errDomainResolveFailed keeps "failed to resolve project" distinguishable
	// from "failed to add domain", which the extraction had collapsed into one
	// message.
	errDomainResolveFailed = errors.New("resolve project failed")
	// errDomainTLSDisagreement carries checkHostTLSAgreement's reason out to a
	// non-HTTP caller, which needs to report it as a refusal rather than a
	// failure.
	errDomainTLSDisagreement = errors.New("tls mode disagreement")
	errDomainProxyFailed     = errors.New("proxy configuration failed")
)

// createDomainRecord inserts a domain and adds its proxy route, rolling the
// insert back if the route cannot be configured — a row with no route is a
// domain the dashboard shows and nothing serves.
//
// Shared by the REST endpoint and the MCP create_domain tool so the route and
// the row cannot disagree about a domain's existence. Extracted rather than
// duplicated because 19 domain tests across five files cover this path, so a
// mistake here surfaces immediately.
func (h *Handler) createDomainRecord(ctx context.Context, applicationID string, applicationUUID pgtype.UUID, params generated.CreateDomainParams) (generated.Domain, error) {
	// Here, not in AddDomain: the MCP tool reaches the insert through this function.
	app, err := h.queries.GetApplication(ctx, applicationUUID)
	if err != nil {
		return generated.Domain{}, fmt.Errorf("%w: %v", errDomainResolveFailed, err)
	}
	if err := netshare.CheckChange(ctx, h.queries, app, func(m *netshare.Member) {
		m.Domains = append(m.Domains, generated.Domain{Hostname: params.Hostname, ContainerPort: params.ContainerPort})
	}); err != nil {
		return generated.Domain{}, err
	}

	domain, err := h.queries.CreateDomain(ctx, params)
	if err != nil {
		// (hostname, path) is unique. Adding shop.com/api twice is a mistake
		// the caller can fix, so say what happened rather than returning
		// something that reads as "the server is broken".
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			// ⚠️ A typed error, not fmt.Errorf("%w: ...", errDomainConflict).
			// The wrapped form puts the sentinel's own text in Error(), and
			// AddDomain writes that straight to the client — which changed a
			// published 409 body to "domain conflict: shop.com is already
			// configured". This keeps errors.Is working and the message clean.
			return generated.Domain{}, &domainConflictError{
				msg: fmt.Sprintf("%s%s is already configured",
					params.Hostname, strings.TrimSuffix(params.Path, "/")),
			}
		}
		return generated.Domain{}, fmt.Errorf("insert domain: %w", err)
	}

	row, err := h.queries.GetApplicationWithProjectSlug(ctx, applicationUUID)
	if err != nil {
		return generated.Domain{}, fmt.Errorf("%w: %v", errDomainResolveFailed, err)
	}

	port := proxy.ResolveUpstreamPort(params.ContainerPort, row.ContainerPort)
	cert := h.domainCertificate(ctx, domain)
	containerNames, err := instances.RoutableContainerNames(ctx, h.queries, applicationUUID)
	if err != nil {
		return generated.Domain{}, fmt.Errorf("%w: %v", errDomainResolveFailed, err)
	}

	if domain.SslMode == proxy.SSLModeDNSChallenge {
		h.syncDNSPolicies(ctx)
	}

	if err := h.proxy.AddRoute(ctx, proxy.RouteConfig{
		Hostname:       params.Hostname,
		Upstreams:      proxy.UpstreamURLs(port, containerNames...),
		TLS:            params.SslEnabled,
		ForceHTTPS:     params.ForceHttps,
		SSLMode:        params.SslMode,
		CertPEM:        cert.CertPEM,
		KeyPEM:         cert.KeyPEM,
		AdvancedConfig: params.AdvancedConfig,
	}); err != nil {
		slog.Error("failed to add proxy route for domain", "hostname", params.Hostname, "containers", containerNames, "error", err)
		if delErr := h.queries.DeleteDomain(ctx, domain.ID); delErr != nil {
			slog.Error("failed to rollback domain insert after proxy failure", "domain_id", domain.ID, "error", delErr)
		}
		return generated.Domain{}, errDomainProxyFailed
	}

	// Probe immediately so the TLS badge settles within seconds instead of
	// showing "unknown" until the next sweep.
	h.enqueueTLSProbe(uuidToString(domain.ID))

	return domain, nil
}

// ProvisionDomain adds a hostname to an application for a caller outside this
// package, currently the MCP create_domain tool.
//
// ⚠️ TLS is deliberately OFF, and not a parameter. Requesting a certificate is
// the one thing a domain write does that leaves the install: it makes the
// server talk to Let's Encrypt, which keeps per-account state, and a hostname
// that does not resolve here yet burns that hostname's failed-validation
// budget (5 per hour) — so the certificate that *should* work cannot retry for
// up to an hour. A person adding a domain in the dashboard has just decided
// where DNS points; a tool call has not. Off keeps Belune from serving the
// hostname over HTTPS, and turning TLS on stays a deliberate second step.
//
// ⚠️⚠️ It does NOT currently guarantee that no certificate is requested, and
// this comment used to claim it did. proxy.AddRoute does not set Caddy's
// automatic-HTTPS skip list; only the reconciler does, and it considers
// domains of RUNNING applications only (reconciler.go, `app.Status !=
// ApplicationRunning` -> continue). So a domain added to an application that
// has not been deployed yet has automatic TLS armed in Caddy with nothing to
// turn it off until that application first runs. Observed on a dev stack: the
// route was added, Caddy logged "enabling automatic TLS certificate
// management" for the hostname, and an explicit reconcile did not add it to
// the skip list. Pre-existing and identical through the REST endpoint — this
// tool only makes it easy to reach. Recorded in the backlog.
//
// Everything else is left at its default too: root path, no strip, the
// application's own container port. A path-prefixed route, a custom
// certificate or an advanced Caddy config are deliberate configurations, not
// things to assemble from a conversation.
func (h *Handler) ProvisionDomain(ctx context.Context, applicationID pgtype.UUID, hostname string) (generated.Domain, error) {
	if !hostnameRegex.MatchString(hostname) {
		return generated.Domain{}, errors.New("invalid hostname format")
	}
	// ⚠️ The same agreement check AddDomain applies, and it has to be here
	// because it sits outside createDomainRecord. Every path on one hostname
	// shares a certificate, so a hostname already served with TLS cannot gain
	// an "off" row beside it — a state REST refuses and this path would
	// otherwise have written in one tool call, with no tool to undo it.
	if reason := h.checkHostTLSAgreement(ctx, hostname, proxy.SSLModeOff, pgtype.UUID{}, pgtype.UUID{}, pgtype.UUID{}); reason != "" {
		return generated.Domain{}, fmt.Errorf("%w: %s", errDomainTLSDisagreement, reason)
	}
	return h.createDomainRecord(ctx, uuidToString(applicationID), applicationID, generated.CreateDomainParams{
		ApplicationID: applicationID,
		Hostname:      hostname,
		SslEnabled:    false,
		ForceHttps:    false,
		SslMode:       proxy.SSLModeOff,
		Path:          normalizeDomainPath(""),
		StripPath:     false,
		InternalPath:  normalizeInternalPath(""),
	})
}

// DomainConflict reports whether an error from ProvisionDomain is the
// (hostname, path) uniqueness violation rather than a real failure. Exported
// so a caller can turn it into its own kind of refusal without importing the
// sentinel.
func (h *Handler) DomainConflict(err error) bool { return errors.Is(err, errDomainConflict) }

// DomainTLSDisagreement reports whether a ProvisionDomain error is the
// shared-certificate rule rather than a real failure, so a caller can pass the
// reason through as its own refusal.
func (h *Handler) DomainTLSDisagreement(err error) bool {
	return errors.Is(err, errDomainTLSDisagreement)
}

// domainConflictError carries the (hostname, path) uniqueness message as its
// own text while still matching errDomainConflict, so a caller can both
// recognise the kind and show the reason without the sentinel's words leaking
// into a published response body.
type domainConflictError struct{ msg string }

func (e *domainConflictError) Error() string        { return e.msg }
func (e *domainConflictError) Is(target error) bool { return target == errDomainConflict }
