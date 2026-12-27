package netalias

import (
	"net"
	"net/url"
	"slices"
	"strings"
)

// DomainEnv switches bundled service names to dotted ones. The shipped compose
// file sets it, next to the network aliases that answer to those names.
const DomainEnv = "BELUNE_PLATFORM_DOMAIN"

// Bundled are the compose services Belune or Caddy dials by name.
var Bundled = []string{"postgres", "redis", "caddy", "crowdsec", "buildkit", "belune"}

// Qualifier rewrites a bundled service's bare name to <name>.<Domain>.
//
// A bare name falls through to a project network while the platform container
// is down, and reaches whichever user container holds it. A dotted one gets no
// answer. The rewrite is static on purpose: a lookup made while the service is
// still starting would fall back to the bare name.
type Qualifier struct {
	Domain string
	// Changed collects the names that were rewritten, for the startup log.
	Changed []string
}

// NewQualifier returns a Qualifier; with an empty domain it changes nothing.
func NewQualifier(domain string) *Qualifier {
	return &Qualifier{Domain: strings.ToLower(strings.Trim(strings.TrimSpace(domain), "."))}
}

// Host qualifies a bare host, leaving anything but an exact bundled name alone.
func (q *Qualifier) Host(host string) string {
	name := strings.ToLower(strings.TrimSuffix(host, "."))
	if q.Domain == "" || !slices.Contains(Bundled, name) {
		return host
	}
	if !slices.Contains(q.Changed, name) {
		q.Changed = append(q.Changed, name)
	}
	return name + "." + q.Domain
}

func (q *Qualifier) hostPort(address string) string {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return q.Host(address)
	}
	if qualified := q.Host(host); qualified != host {
		return net.JoinHostPort(qualified, port)
	}
	return address
}

// hostList qualifies each element of a comma-separated list.
func (q *Qualifier) hostList(list string, each func(string) string) string {
	parts := strings.Split(list, ",")
	for i, part := range parts {
		parts[i] = each(part)
	}
	return strings.Join(parts, ",")
}

// Address qualifies a URL, host:port or bare host. Port, userinfo, path and
// query are kept; an address with no bundled name is returned as it came.
func (q *Qualifier) Address(address string) string {
	if q.Domain == "" || address == "" {
		return address
	}
	if !strings.Contains(address, "://") {
		if strings.ContainsAny(address, "/@") {
			return address
		}
		return q.hostPort(address)
	}
	u, err := url.Parse(address)
	if err != nil || u.Scheme == "unix" {
		return address
	}
	host := q.hostList(u.Host, q.hostPort)
	if host == u.Host {
		return address
	}
	u.Host = host
	return u.String()
}

type span struct {
	start, end int
	text       string
}

func splice(s string, spans []span) string {
	for i := len(spans) - 1; i >= 0; i-- {
		s = s[:spans[i].start] + spans[i].text + s[spans[i].end:]
	}
	return s
}

// Postgres qualifies the hosts of a connection string, URL or keyword/value,
// including fallback hosts. Only the host text is touched: the string is also
// what the migration runner reads, so it cannot be replaced by a parsed config.
// Both walks follow pgx's own parser.
func (q *Qualifier) Postgres(dsn string) string {
	if q.Domain == "" {
		return dsn
	}
	for _, scheme := range []string{"postgresql://", "postgres://"} {
		if strings.HasPrefix(dsn, scheme) {
			return splice(dsn, q.urlHostSpans(dsn, len(scheme)))
		}
	}
	return splice(dsn, q.keywordHostSpans(dsn))
}

// encodedHosts qualifies a percent-encoded host list, or reports no change.
func (q *Qualifier) encodedHosts(raw string) (string, bool) {
	decoded, err := url.PathUnescape(raw)
	if err != nil {
		return "", false
	}
	qualified := q.hostList(decoded, q.Host)
	return qualified, qualified != decoded
}

func (q *Qualifier) urlHostSpans(dsn string, pos int) []span {
	var spans []span
	// Userinfo ends at the first '@' that comes before any '/'.
	if i := strings.IndexAny(dsn[pos:], "@/"); i >= 0 && dsn[pos+i] == '@' {
		pos += i + 1
	}
	// next is the offset of the first of chars at or after pos, or the end.
	next := func(chars string) int {
		if i := strings.IndexAny(dsn[pos:], chars); i >= 0 {
			return pos + i
		}
		return len(dsn)
	}
	for pos < len(dsn) {
		if dsn[pos] == '[' { // an IPv6 literal is not a name
			pos = next("]")
			pos = next(":/?,")
		} else {
			end := next(":/?,")
			if qualified, changed := q.encodedHosts(dsn[pos:end]); changed {
				spans = append(spans, span{pos, end, qualified})
			}
			pos = end
		}
		if pos < len(dsn) && dsn[pos] == ':' {
			pos = next("/?,")
		}
		if pos >= len(dsn) || dsn[pos] != ',' {
			break
		}
		pos++
	}
	// A ?host= parameter overrides the authority.
	pos = next("?")
	for pos < len(dsn) {
		pos++ // the '?' or '&'
		end := next("&")
		if key, value, ok := strings.Cut(dsn[pos:end], "="); ok {
			if decoded, err := url.PathUnescape(key); err == nil && decoded == "host" {
				if qualified, changed := q.encodedHosts(value); changed {
					spans = append(spans, span{end - len(value), end, qualified})
				}
			}
		}
		pos = end
	}
	return spans
}

const dsnSpace = " \t\n\r\v\f"

var (
	dsnUnescape = strings.NewReplacer(`\\`, `\`, `\'`, `'`)
	dsnEscape   = strings.NewReplacer(`\`, `\\`, `'`, `\'`)
)

func (q *Qualifier) keywordHostSpans(dsn string) []span {
	var spans []span
	pos := 0
	skipSpace := func() {
		for pos < len(dsn) && strings.IndexByte(dsnSpace, dsn[pos]) >= 0 {
			pos++
		}
	}
	for skipSpace(); pos < len(dsn); skipSpace() {
		eq := strings.IndexByte(dsn[pos:], '=')
		if eq < 0 {
			break
		}
		key := strings.Trim(dsn[pos:pos+eq], dsnSpace)
		pos += eq + 1
		skipSpace()
		start := pos
		quoted := pos < len(dsn) && dsn[pos] == '\''
		if quoted {
			pos++
		}
		for pos < len(dsn) {
			c := dsn[pos]
			if quoted && c == '\'' || !quoted && strings.IndexByte(dsnSpace, c) >= 0 {
				break
			}
			if c == '\\' {
				pos++
			}
			pos++
		}
		pos = min(pos, len(dsn))
		value := dsn[start:pos]
		if quoted {
			value = strings.TrimPrefix(value, "'")
			pos = min(pos+1, len(dsn))
		}
		if key != "host" {
			continue
		}
		value = dsnUnescape.Replace(value)
		if qualified := q.hostList(value, q.Host); qualified != value {
			spans = append(spans, span{start, pos, "'" + dsnEscape.Replace(qualified) + "'"})
		}
	}
	return spans
}
