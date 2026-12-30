package config

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/lajstrom/lajstrom/internal/oci/profile"
)

// RepoNamePattern is the rule for repo names (docs/spec/manifest-profile.md §4.1), also applied
// to registry names and formats so that each is one safe URL and OCI path segment. The
// management API (internal/api) checks repo names with it too. Treat it as read-only.
var RepoNamePattern = regexp.MustCompile(`^[a-z0-9]+(?:[-._][a-z0-9]+)*$`)

// MaxNameLen is the longest repo or registry name, in bytes (docs/spec/manifest-profile.md §4.1).
const MaxNameLen = 64

// IdentitySourcePattern is the rule for the name of a bundle of auth.clientCertificates and of a
// cluster of auth.kubernetes, which the principals cert:<bundle>/<name> and
// k8s:<cluster>/<namespace>/<service account> carry (docs/spec/rbac.md §9), at most
// MaxIdentitySourceLen bytes and never IdentitySourceSPIFFE. Treat it as read-only.
var IdentitySourcePattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// MaxIdentitySourceLen is the longest name of a bundle or a cluster, in bytes.
const MaxIdentitySourceLen = 63

// IdentitySourceSPIFFE is the name no bundle or cluster may have: cert:spiffe://… is the
// principal of a SPIFFE ID.
const IdentitySourceSPIFFE = "spiffe"

// CheckIdentitySource returns nil when name may name a bundle or a cluster (IdentitySourcePattern),
// else what is wrong with it.
func CheckIdentitySource(name string) error {
	switch {
	case len(name) > MaxIdentitySourceLen || !IdentitySourcePattern.MatchString(name):
		return fmt.Errorf("%q is not lowercase letters and digits with single hyphens, at most %d bytes", name, MaxIdentitySourceLen)
	case name == IdentitySourceSPIFFE:
		return fmt.Errorf("%q is reserved for SPIFFE IDs", name)
	}
	return nil
}

// ReservedRepoName says why a repo name that profile.ReservedRepoName names is refused, after the
// quoted name; the management API says the same.
const ReservedRepoName = "ends in blobs, .uploads or .sync, or is index.json, oci-layout, manifests, referrers or " +
	"tags, names that Zot's storage or Harbor's routes keep for themselves (ADR 0017)"

// AtRestNeedsRecipient says why policy.encryption at-rest without a recipient is refused; the
// management API says the same (decided on #114).
const AtRestNeedsRecipient = "at-rest needs at least one recipient, the recovery recipient: " +
	"a public key that decrypts the repo's files if the master key or the KMS key is lost"

// Validate checks c and returns nil or one error per problem, joined with errors.Join. Each
// error starts with the key it is about, e.g. "repos[0].registry: …". Errors never contain
// a password.
func (c *Config) Validate() error {
	var p problems
	c.Server.validate(&p)
	c.Log.validate(&p)
	c.Database.validate(&p)
	c.Ingest.validate(&p)
	c.Reconcile.validate(&p)
	c.Webhooks.validate(&p)
	c.Auth.validate(&p, c.Server)
	c.Keys.validate(&p)
	c.Attachments.validate(&p)
	c.Browse.validate(&p)
	registries := map[string]int{}
	for i, r := range c.Registries {
		key := fmt.Sprintf("registries[%d]", i)
		r.validate(&p, key)
		if first, dup := registries[r.Name]; dup && r.Name != "" {
			p.add(key+".name", "%q is already used by registries[%d]", r.Name, first)
		} else {
			registries[r.Name] = i
		}
	}
	validateNesting(&p, c.Registries)
	c.Policy.validate(&p, c.Registries)
	upstreams := map[string]int{}
	for i, u := range c.Upstreams {
		key := fmt.Sprintf("upstreams[%d]", i)
		u.validate(&p, key)
		if first, dup := upstreams[u.Name]; dup && u.Name != "" {
			p.add(key+".name", "%q is already used by upstreams[%d]", u.Name, first)
		} else {
			upstreams[u.Name] = i
		}
	}
	repos := map[string]int{}
	for i, r := range c.Repos {
		key := fmt.Sprintf("repos[%d]", i)
		r.validate(&p, key)
		if _, ok := registries[r.Registry]; !ok && r.Registry != "" {
			p.add(key+".registry", "%q is not a configured registry", r.Registry)
		}
		r.validateUpstream(&p, key, c.Upstreams, upstreams)
		id := r.Format + "/" + r.Name
		if first, dup := repos[id]; dup {
			p.add(key, "%q is already declared by repos[%d]", id, first)
		} else {
			repos[id] = i
		}
	}
	for i, r := range c.Repos {
		if r.Kind == KindGroup {
			r.validateMembers(&p, fmt.Sprintf("repos[%d]", i), c.Repos, repos)
		}
	}
	return errors.Join(p...)
}

// problems collects validation errors.
type problems []error

func (p *problems) add(key, format string, args ...any) {
	*p = append(*p, fmt.Errorf("%s: %s", key, fmt.Sprintf(format, args...)))
}

func (s Server) validate(p *problems) {
	if s.Listen == "" {
		p.add("server.listen", "must not be empty")
	} else if _, _, err := net.SplitHostPort(s.Listen); err != nil {
		p.add("server.listen", "%q is not host:port", s.Listen)
	}
	s.validateExternalURL(p)
	s.validateFQDN(p)
	if (s.TLS.CertFile == "") != (s.TLS.KeyFile == "") {
		p.add("server.tls", "certFile and keyFile must be set together")
	}
	if s.ShutdownTimeout <= 0 {
		p.add("server.shutdownTimeout", "must be positive")
	}
	if s.MetricsListen != "" {
		if _, _, err := net.SplitHostPort(s.MetricsListen); err != nil {
			p.add("server.metricsListen", "%q is not host:port", s.MetricsListen)
		} else if s.MetricsListen == s.Listen {
			p.add("server.metricsListen", "must not be server.listen: the metrics are never on the public listener")
		}
	}
	s.validateLimits(p)
	for i, e := range s.TrustedProxies {
		if _, err := parsePrefix(e); err != nil {
			p.add(fmt.Sprintf("server.trustedProxies[%d]", i), "%q is not an address or a CIDR prefix", e)
		}
	}
	seen := make(map[string]bool, len(s.CORSOrigins))
	for i, o := range s.CORSOrigins {
		key := fmt.Sprintf("server.corsOrigins[%d]", i)
		switch why := originProblem(o); {
		case why != "":
			p.add(key, "%q %s", o, why)
		case seen[o]:
			p.add(key, "%q is listed twice", o)
		}
		seen[o] = true
	}
}

// originProblem returns why o is not an origin of server.corsOrigins, or "" when it is one: an
// origin exactly as a browser sends it in Origin (RFC 6454 §6.2), https://<host>[:port] in lower
// case ASCII, without a path, a trailing /, a query, a fragment, credentials or the default
// port; http only for a loopback host, a web UI on a developer's machine. A wildcard and null
// are not origins: each origin is listed as it is.
func originProblem(o string) string {
	u, err := url.Parse(o)
	switch {
	case o == "null" || strings.Contains(o, "*"):
		return "is not an origin: list each origin exactly, without a wildcard"
	case err != nil || !bareOrigin(u) || strings.HasSuffix(o, "#"):
		return "is not an origin, https://<host>[:port] without a path or a trailing /"
	case o != strings.ToLower(o) || !isASCII(o):
		return "must be lowercase ASCII, as a browser sends it (an internationalized host in punycode, xn--…)"
	case u.Scheme == "https" && u.Port() == "443", u.Scheme == "http" && u.Port() == "80":
		return "must not name the default port: a browser sends the origin without it"
	case u.Scheme == "http" && !isLoopback(u.Hostname()):
		return "must be https: http is for a loopback host only (localhost, 127.0.0.1, [::1])"
	}
	return ""
}

// bareOrigin reports whether u is an http(s) URL of a scheme, a host and a port alone.
func bareOrigin(u *url.URL) bool {
	return isHTTP(u) && u.User == nil && u.Path == "" && u.RawQuery == "" && !u.ForceQuery && u.Fragment == ""
}

// isASCII reports whether s is printable ASCII.
func isASCII(s string) bool {
	for i := range len(s) {
		if s[i] < 0x21 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// validateLimits checks the bounds of server: none may be negative, and zero means the default or
// no bound, as configuration.md says of each.
func (s Server) validateLimits(p *problems) {
	for _, l := range []struct {
		key      string
		negative bool
	}{
		{"server.shutdownDelay", s.ShutdownDelay < 0},
		{"server.maxManifestSize", s.MaxManifestSize < 0},
		{"server.stallTimeout", s.StallTimeout < 0},
		{"server.maxCreatedAhead", s.MaxCreatedAhead < 0},
		{"server.maxCreatedBehind", s.MaxCreatedBehind < 0},
		{"server.maxConcurrentUploads", s.MaxConcurrentUploads < 0},
		{"server.spoolBudget", s.SpoolBudget < 0},
		{"server.uploadSessions.perRepo", s.UploadSessions.PerRepo < 0},
		{"server.uploadSessions.perPrincipal", s.UploadSessions.PerPrincipal < 0},
	} {
		if l.negative {
			p.add(l.key, "must not be negative")
		}
	}
}

// validateExternalURL checks server.externalURL (docs/spec/http-routing.md §1): Lajstrom owns
// the whole host and clients see it over TLS only, so https://<host>[:port] without a path,
// query or fragment; http only for a loopback host, behind server.insecureHTTP. It is required
// but for the dev stack (server.insecureHTTP): without it the token's audience and the realm
// come from the request's Host, which the client chooses (#248).
func (s Server) validateExternalURL(p *problems) {
	const key = "server.externalURL"
	if s.ExternalURL == "" {
		if !s.InsecureHTTP {
			p.add(key, "must be set to the URL clients use, https://<host>[:port]: it is the realm and the audience of the bearer tokens; "+
				"only the dev stack, with server.insecureHTTP: true, may leave it empty")
		}
		return
	}
	u, err := url.Parse(s.ExternalURL)
	switch {
	case err != nil || !isHTTP(u):
		p.add(key, "must be an absolute URL, https://<host>[:port]")
	case u.User != nil:
		p.add(key, "must not contain credentials")
	case (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "":
		p.add(key, "must be https://<host>[:port]: no path, query or fragment is allowed, Lajstrom owns the whole host")
	case u.Scheme == "http" && !s.InsecureHTTP:
		p.add(key, "must be https: clients see Lajstrom over TLS only; http is for the dev stack on a loopback host, with server.insecureHTTP: true")
	case u.Scheme == "http" && !isLoopback(u.Hostname()):
		p.add(key, "http is for a loopback host only (localhost, 127.0.0.1, ::1), even with server.insecureHTTP")
	}
}

// dnsLabel is a label of a DNS name: letters, digits and hyphens, neither first nor last, at
// most 63 bytes (RFC 1035), lower case.
var dnsLabel = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)

// validateFQDN checks server.fqdn.domain (docs/spec/http-routing.md §1.1): a DNS name in lower
// case, not an address, without a scheme, a port, a trailing dot or a wildcard. The mode needs
// server.externalURL, whose scheme and port the URLs of a repo host take; with an http one, the
// domain is localhost, whose subdomains are loopback (RFC 6761), so that plain HTTP stays on
// loopback.
func (s Server) validateFQDN(p *problems) {
	const key = "server.fqdn.domain"
	d := s.FQDN.Domain
	if d == "" {
		return
	}
	labels := strings.Split(d, ".")
	valid := len(d) <= 253 && net.ParseIP(d) == nil
	for _, l := range labels {
		valid = valid && dnsLabel.MatchString(l)
	}
	u, err := url.Parse(s.ExternalURL)
	switch {
	case !valid:
		p.add(key, "%q is not a DNS name: lowercase labels of letters, digits and hyphens between dots, without a scheme, a port, "+
			"a trailing dot or a *, such as art.example.com", d)
	case s.ExternalURL == "" || err != nil:
		p.add(key, "needs server.externalURL: the URLs of a repo host take its scheme and port")
	case u.Scheme == "http" && d != "localhost":
		p.add(key, "must be localhost with an http server.externalURL: plain HTTP is for loopback only, and the subdomains of "+
			"localhost are loopback")
	}
}

// isLoopback reports whether host is localhost or a loopback address.
func isLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// PlainHTTPBeyondLoopback reports whether server.insecureHTTP is on while server.listen takes
// plain HTTP from beyond the host: no server.tls, and a listen host that is not loopback (an
// empty host is every interface; a name other than localhost counts as not loopback). Basic
// credentials then cross the network in clear text, so serve warns (#746). Validate cannot
// refuse it: a container listens on :8080 behind a port published on loopback.
func (s Server) PlainHTTPBeyondLoopback() bool {
	if !s.InsecureHTTP || s.TLS.CertFile != "" {
		return false
	}
	host, _, err := net.SplitHostPort(s.Listen)
	return err == nil && !isLoopback(host)
}

// TrustedPrefixes returns server.trustedProxies as prefixes, a bare address as /32 or /128,
// IPv4-mapped IPv6 as IPv4 (ADR 0011). It fails on an entry that Validate refuses.
func (s Server) TrustedPrefixes() ([]netip.Prefix, error) {
	out := make([]netip.Prefix, 0, len(s.TrustedProxies))
	for i, e := range s.TrustedProxies {
		pfx, err := parsePrefix(e)
		if err != nil {
			return nil, fmt.Errorf("server.trustedProxies[%d]: %w", i, err)
		}
		out = append(out, pfx)
	}
	return out, nil
}

// parsePrefix parses a CIDR prefix, or a bare address as the prefix of that one host. The
// prefix is masked, and an IPv4-mapped IPv6 one is turned into IPv4.
func parsePrefix(s string) (netip.Prefix, error) {
	if !strings.Contains(s, "/") {
		a, err := netip.ParseAddr(s)
		if err != nil {
			return netip.Prefix{}, err
		}
		a = a.Unmap().WithZone("")
		return netip.PrefixFrom(a, a.BitLen()), nil
	}
	pfx, err := netip.ParsePrefix(s)
	if err != nil {
		return netip.Prefix{}, err
	}
	if a := pfx.Addr(); a.Is4In6() {
		if pfx.Bits() < 96 {
			return netip.Prefix{}, fmt.Errorf("%q: an IPv4-mapped prefix shorter than /96", s)
		}
		pfx = netip.PrefixFrom(a.Unmap(), pfx.Bits()-96)
	}
	return pfx.Masked(), nil
}

func (r Reconcile) validate(p *problems) {
	if r.Interval < 0 {
		p.add("reconcile.interval", "must not be negative")
	}
	if r.GraceAge < 0 {
		p.add("reconcile.graceAge", "must not be negative")
	}
}

func (w Webhooks) validate(p *problems) {
	switch {
	case w.Timeout < 0:
		p.add("webhooks.timeout", "must not be negative")
	case w.Timeout > MaxWebhookTimeout:
		p.add("webhooks.timeout", "at most %s, so that an attempt ends before its claim goes stale", MaxWebhookTimeout)
	}
	if w.MaxAttempts < 1 {
		p.add("webhooks.maxAttempts", "must be at least 1")
	}
	if w.Retention <= 0 {
		p.add("webhooks.retention", "must be positive")
	}
	if w.Workers < 0 {
		p.add("webhooks.workers", "must not be negative")
	}
	for i, h := range w.AllowedHosts {
		if _, err := netip.ParseAddr(h); err != nil && (h == "" || strings.ContainsAny(h, "/:@?# \t")) {
			p.add(fmt.Sprintf("webhooks.allowedHosts[%d]", i), "%q is not a host name or an address: no scheme, port or path", h)
		}
	}
}

func (l Log) validate(p *problems) {
	switch l.Level {
	case "debug", "info", "warn", "error":
	default:
		p.add("log.level", "%q is not debug, info, warn or error", l.Level)
	}
	if l.Format != "text" && l.Format != "json" {
		p.add("log.format", "%q is not text or json", l.Format)
	}
}

// validate checks the driver, and that the DSN has the form of the driver's
// (docs/configuration.md): a DSN of the other engine reaches the driver as a file name or a
// parse error that names neither key (#718). The DSN is never quoted: it can hold a password.
func (d Database) validate(p *problems) {
	const key = "database.dsn"
	switch d.Driver {
	case "sqlite":
		switch {
		case d.DSN == "":
			p.add(key, "must not be empty")
		case postgresURL(d.DSN) || postgresKeywords.MatchString(d.DSN):
			p.add(key, "is a Postgres DSN, and database.driver is sqlite: set database.driver: postgres (LAJSTROM_DATABASE_DRIVER), "+
				"or a SQLite file, file:/var/lib/lajstrom/lajstrom.db")
		}
	case "postgres":
		switch {
		case d.DSN == "":
			p.add(key, "must be set with database.driver postgres, which has no default: a postgres:// URL or host=… dbname=…, "+
				"best in LAJSTROM_DATABASE_DSN, which keeps the password out of the file")
		case strings.HasPrefix(d.DSN, "file:") || d.DSN == ":memory:":
			p.add(key, "is a SQLite DSN, and database.driver is postgres: set a postgres:// URL (LAJSTROM_DATABASE_DSN), "+
				"or database.driver: sqlite")
		case !postgresURL(d.DSN) && !strings.Contains(d.DSN, "="):
			p.add(key, "is neither a postgres:// URL nor keyword/value pairs, host=db dbname=lajstrom, as database.driver postgres needs; "+
				"a SQLite file needs database.driver: sqlite")
		}
	default:
		p.add("database.driver", "%q is not sqlite or postgres", d.Driver)
		if d.DSN == "" {
			p.add(key, "must not be empty")
		}
	}
}

// postgresURL reports whether dsn is a URL that pgx reads, postgres:// or postgresql://.
func postgresURL(dsn string) bool {
	return strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://")
}

// postgresKeywords matches a DSN of keyword/value pairs that starts with one of the connection
// keywords of libpq, host=db dbname=lajstrom: never the name of a SQLite file one means.
var postgresKeywords = regexp.MustCompile(`^\s*(host|hostaddr|port|dbname|user|password|sslmode|service|connect_timeout)\s*=`)

// validate checks the keys section. The master key itself is not read here: serve and admin
// key read the file of keys.masterKeyFile or the variable keys.masterKeyEnv names; Load checks
// that not both are set.
func (k Keys) validate(p *problems) {
	if k.Algorithm != KeysAlgorithmEd25519 && k.Algorithm != KeysAlgorithmRSA4096 {
		p.add("keys.algorithm", "%q is not %s or %s", k.Algorithm, KeysAlgorithmEd25519, KeysAlgorithmRSA4096)
	}
	if k.RetireGrace < 0 {
		p.add("keys.retireGrace", "must not be negative")
	}
	if k.TokenAlgorithm != KeysTokenES256 && k.TokenAlgorithm != KeysTokenEdDSA {
		p.add("keys.tokenAlgorithm", "%q is not %s or %s", k.TokenAlgorithm, KeysTokenES256, KeysTokenEdDSA)
	}
	if k.KMS != "" {
		if _, err := ParseKMSKey(k.KMS); err != nil {
			p.add("keys.kms", "%v", err)
		}
	}
	seen := map[string]bool{}
	for i, e := range k.MasterKeyKMS {
		key := fmt.Sprintf("keys.masterKeyKMS[%d]", i)
		switch {
		case !masterKeyID.MatchString(e.ID):
			p.add(key+".id", "%q is not the id of a master key: 16 lowercase hexadecimal digits, as lajstrom admin key wrap "+
				"printed it", e.ID)
		case seen[e.ID]:
			p.add(key+".id", "%s is named twice", e.ID)
		}
		seen[e.ID] = true
		if _, err := ParseMasterKMSKey(e.KMS); err != nil {
			p.add(key+".kms", "%v", err)
		}
	}
}

// masterKeyID is the form of the id of a master key: 16 lowercase hexadecimal digits.
var masterKeyID = regexp.MustCompile(`^[0-9a-f]{16}$`)

func (r Registry) validate(p *problems, key string) {
	validName(p, key+".name", r.Name)
	if r.Type != "generic" && r.Type != "ecr" && r.Type != "harbor" {
		p.add(key+".type", "%q is not generic, ecr or harbor", r.Type)
	}
	r.validateURL(p, key)
	if !validPrefix(r.Prefix) {
		p.add(key+".prefix", `must not start with "/" and must end with "/" when set`)
	} else {
		validatePrefixGrammar(p, key+".prefix", r.Prefix)
	}
	if r.Timeout < 0 {
		p.add(key+".timeout", "must not be negative")
	}
	if r.Capabilities.MaxBlobSize < 0 {
		p.add(key+".capabilities.maxBlobSize", "must not be negative")
	}
	if r.Capabilities.MaxNameDepth < 0 {
		p.add(key+".capabilities.maxNameDepth", "must not be negative")
	}
	r.Capabilities.validateConsistency(p, key+".capabilities")
	if r.Uploads.ChunkSize < 0 || r.Uploads.ChunkSize > MaxUploadChunkSize {
		p.add(key+".uploads.chunkSize", "must be between 0 (the vendor table's) and %d bytes (256 MiB)", MaxUploadChunkSize)
	}
	a := r.Auth
	if (a.Username == "") != (a.PasswordEnv == "") {
		p.add(key+".auth", "username and passwordEnv must be set together")
	}
	if a.PasswordEnv != "" && a.Password == "" {
		p.add(key+".auth.passwordEnv", "environment variable %q is not set or empty", a.PasswordEnv)
	}
	r.validateTokenRealmHosts(p, key)
	r.validateECR(p, key)
	r.validateHarbor(p, key)
}

// validateURL checks url: the registry's base URL, http(s)://<host>[:port] (a trailing / is
// allowed), as the generic provider takes it. The URL is never quoted in errors: it could
// carry credentials.
func (r Registry) validateURL(p *problems, key string) {
	u, err := url.Parse(r.URL)
	switch {
	case err != nil || !isHTTP(u):
		p.add(key+".url", "must be an absolute http(s) URL")
	case u.User != nil:
		p.add(key+".url", "must not contain credentials; use auth")
	case strings.Trim(u.Path, "/") != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "":
		p.add(key+".url", "must be the registry's base URL, http(s)://<host>[:port], with no path, query or fragment: "+
			"the API is at /v2/ of the host%s", pathHint(u.Path, key+".prefix"))
	}
}

// pathHint is what to do with the path of a registry URL, after the error: leave out /v2, which
// Lajstrom adds itself, and put the rest, a project or an owner such as the myorg of
// https://ghcr.io/myorg, in the prefix key. The path alone is quoted: the query could carry a
// token.
func pathHint(path, prefixKey string) string {
	var hint string
	path = strings.Trim(path, "/")
	if rest, ok := strings.CutPrefix(path, "v2"); ok && (rest == "" || rest[0] == '/') {
		hint, path = "; leave /v2 out, Lajstrom adds it", strings.TrimLeft(rest, "/")
	}
	if path != "" {
		hint += fmt.Sprintf("; a project or an owner goes in %s: %q", prefixKey, path+"/")
	}
	return hint
}

func (i Ingest) validate(p *problems) {
	if i.ClaimTTL < 0 {
		p.add("ingest.claimTTL", "must not be negative")
	}
	if i.VisibilityTimeout < 0 {
		p.add("ingest.visibilityTimeout", "must not be negative")
	}
}

// validateConsistency checks consistency and consistencyBound below key.
func (o CapabilityOverrides) validateConsistency(p *problems, key string) {
	switch o.Consistency {
	case "", ConsistencyStrong, ConsistencyEventual:
	default:
		p.add(key+".consistency", "%q is not %s or %s", o.Consistency, ConsistencyStrong, ConsistencyEventual)
	}
	switch {
	case o.ConsistencyBound < 0:
		p.add(key+".consistencyBound", "must not be negative")
	case o.ConsistencyBound > 0 && o.Consistency == ConsistencyStrong:
		p.add(key+".consistencyBound", "a strongly consistent registry has no lag: leave it out, or set consistency: eventual")
	}
}

// validateNesting refuses two registries on one URL, the same scheme, host and port, whose
// instance prefixes nest: one is the other or begins with it, the empty prefix included. The
// OCI names below the longer prefix are names below the shorter one too, so a repo on one
// registry would write and read a repo on the other (threat model P-1). Each pair is reported
// once, at the later registry, with both names. A registry whose URL or prefix is invalid is
// left out: Registry.validate reports it.
func validateNesting(p *problems, regs []Registry) {
	type place struct {
		origin, prefix string
		i              int
	}
	var seen []place
	for i, r := range regs {
		origin, ok := registryOrigin(r.URL)
		if !ok || !validPrefix(r.Prefix) {
			continue
		}
		for _, s := range seen {
			if s.origin == origin && (strings.HasPrefix(r.Prefix, s.prefix) || strings.HasPrefix(s.prefix, r.Prefix)) {
				p.add(fmt.Sprintf("registries[%d].prefix", i),
					"%q of registry %q nests with %q of registry %q (registries[%d]) on the same URL: a repository of one would be a repository of the other",
					r.Prefix, r.Name, s.prefix, regs[s.i].Name, s.i)
			}
		}
		seen = append(seen, place{origin: origin, prefix: r.Prefix, i: i})
	}
}

// registryOrigin is the scheme, host and port of a registry URL, lower-cased, the port written
// out when the URL leaves the default of its scheme, and the root dot of the host dropped.
func registryOrigin(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || !isHTTP(u) || u.User != nil {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	port := u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[scheme]
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	return scheme + "://" + net.JoinHostPort(host, port), true
}

// validPrefix reports whether prefix is a valid registries[].prefix: empty, or not starting with
// "/" and ending with "/".
func validPrefix(prefix string) bool {
	return prefix == "" || (!strings.HasPrefix(prefix, "/") && strings.HasSuffix(prefix, "/"))
}

// reservedPrefixComponent says why a component of a registries[].prefix that
// profile.ReservedComponent names is refused, after the quoted component.
const reservedPrefixComponent = "ends in blobs, .uploads or .sync, or is index.json, oci-layout, manifests or referrers, " +
	"names that Zot's storage or Harbor's routes keep for themselves (ADR 0017)"

// validatePrefixGrammar checks the components of prefix, a registries[].prefix of validPrefix,
// against the grammar of the OCI names Lajstrom writes (ADR 0017): every name on the registry
// starts with the prefix, so a component that breaks a rule breaks every name. Each component
// keeps to the 1.0 grammar, which Gitea and Forgejo check (RepoNamePattern), and is no
// profile.ReservedComponent; and no component tags comes before one that starts with list
// (profile.PackagePath). The component after the prefix is a format, which never starts with
// list.
func validatePrefixGrammar(p *problems, key, prefix string) {
	if prefix == "" {
		return
	}
	parts := strings.Split(strings.TrimSuffix(prefix, "/"), "/")
	for _, c := range parts {
		switch {
		case !RepoNamePattern.MatchString(c):
			p.add(key, "%q: component %q must be lowercase letters and digits separated by single '.', '_' or '-' "+
				"(ADR 0017, which Gitea and Forgejo check)", prefix, c)
		case profile.ReservedComponent(c):
			p.add(key, "%q: component %q %s", prefix, c, reservedPrefixComponent)
		}
	}
	if profile.PackagePath(parts...) != strings.Join(parts, "/") {
		p.add(key, "%q: a component tags before one that starts with list is the tag list to Harbor's routes (ADR 0017)", prefix)
	}
}

// validateECR checks the keys of type ecr: its own, and no auth.
func (r Registry) validateECR(p *problems, key string) {
	switch {
	case r.Type == "ecr":
		if r.Auth.Username != "" || r.Auth.PasswordEnv != "" {
			p.add(key+".auth", "must be empty for type ecr: the credentials come from the AWS SDK's default chain")
		}
		r.ECR.validate(p, key+".ecr")
	case !r.ECR.IsZero():
		p.add(key+".ecr", "is only for type ecr")
	}
}

// validateHarbor checks the keys of type harbor: a prefix, whose first component is the project.
// The grammar of the prefix (validatePrefixGrammar) is that of a Harbor project name.
func (r Registry) validateHarbor(p *problems, key string) {
	switch {
	case r.Type == "harbor":
		if r.Prefix == "" {
			p.add(key+".prefix", "must be set for type harbor: its first component is the Harbor project, e.g. \"lajstrom/\"")
		}
	case !r.Harbor.IsZero():
		p.add(key+".harbor", "is only for type harbor")
	}
}

// The values of registries[].ecr.imageTagMutability and .encryption; "" is the first of each.
var (
	ecrMutabilities = []string{"IMMUTABLE", "IMMUTABLE_WITH_EXCLUSION", "MUTABLE", "MUTABLE_WITH_EXCLUSION"}
	ecrEncryptions  = []string{"AES256", "KMS", "KMS_DSSE"}
)

func (e ECR) validate(p *problems, key string) {
	if e.Endpoint != "" {
		if u, err := url.Parse(e.Endpoint); err != nil || !isHTTP(u) || u.User != nil {
			p.add(key+".endpoint", "must be an absolute http(s) URL without credentials")
		}
	}
	e.validateMutability(p, key)
	if e.Encryption != "" && !slices.Contains(ecrEncryptions, e.Encryption) {
		p.add(key+".encryption", "%q is not one of %s", e.Encryption, strings.Join(ecrEncryptions, ", "))
	}
	if e.KMSKey != "" && !strings.HasPrefix(e.Encryption, "KMS") {
		p.add(key+".kmsKey", "needs encryption KMS or KMS_DSSE")
	}
}

// validateMutability checks imageTagMutability and its exclusion filters.
func (e ECR) validateMutability(p *problems, key string) {
	if e.ImageTagMutability != "" && !slices.Contains(ecrMutabilities, e.ImageTagMutability) {
		p.add(key+".imageTagMutability", "%q is not one of %s", e.ImageTagMutability, strings.Join(ecrMutabilities, ", "))
	}
	exclusion := strings.HasSuffix(e.ImageTagMutability, "_WITH_EXCLUSION")
	switch {
	case exclusion && len(e.ImageTagMutabilityExclusions) == 0:
		p.add(key+".imageTagMutabilityExclusions", "must name a filter with %s", e.ImageTagMutability)
	case !exclusion && len(e.ImageTagMutabilityExclusions) > 0:
		p.add(key+".imageTagMutabilityExclusions", "needs an imageTagMutability that ends in _WITH_EXCLUSION")
	}
	if slices.Contains(e.ImageTagMutabilityExclusions, "") {
		p.add(key+".imageTagMutabilityExclusions", "must not contain an empty filter")
	}
}

func (r Repo) validate(p *problems, key string) {
	validName(p, key+".name", r.Name)
	if profile.ReservedRepoName(r.Name) {
		p.add(key+".name", "%q %s", r.Name, ReservedRepoName)
	}
	validName(p, key+".format", r.Format)
	switch {
	case r.Kind == KindGroup && r.Registry != "":
		p.add(key+".registry", "a group has none; its members' registries hold what it serves")
	case r.Kind == KindGroup && r.Policy != nil:
		p.add(key+".policy", "a group has none; its members' policies apply")
	case r.Kind != KindGroup && r.Registry == "":
		p.add(key+".registry", "must not be empty")
	}
	r.validateEncryption(p, key)
}

// validateEncryption refuses policy.encryption at-rest without a recipient, as the API does
// (docs/api.md, the policy keys), so that such a repo stops the configuration's load rather than
// its bootstrap. The other keys of the policy are the API's to check, when the bootstrap creates
// the repo.
func (r Repo) validateEncryption(p *problems, key string) {
	enc, _ := r.Policy["encryption"].(map[string]any)
	if mode, _ := enc["mode"].(string); mode != "at-rest" {
		return
	}
	if list, _ := enc["recipients"].([]any); len(list) == 0 {
		p.add(key+".policy.encryption.recipients", "%s", AtRestNeedsRecipient)
	}
}

// validateUpstream checks the kind of a repo and its upstream against the configuration: a
// proxy has an upstream that names a configured one of its format, another kind has none; a
// group has a group, another kind has none. The other keys of the upstream (TTLs, offline,
// allow, deny) are the API's to check, when the bootstrap creates the repo
// (docs/spec/proxy-and-group.md §2.5).
func (r Repo) validateUpstream(p *problems, key string, upstreams []Upstream, byName map[string]int) {
	kind := r.Kind
	if kind == "" {
		kind = KindHosted
	}
	if kind != KindGroup && r.Group != nil {
		p.add(key+".group", "only a group repo has one, not a %s repo", kind)
	}
	switch kind {
	case KindHosted, KindGroup:
		if r.Upstream != nil {
			p.add(key+".upstream", "only a proxy repo has one, not a %s repo", kind)
		}
		return
	case KindProxy:
	default:
		p.add(key+".kind", "%q is not %s, %s or %s", r.Kind, KindHosted, KindProxy, KindGroup)
		return
	}
	if r.Upstream == nil {
		p.add(key+".upstream", "a proxy repo must name one of upstreams[].name")
		return
	}
	name, ok := r.Upstream["name"].(string)
	i, configured := byName[name]
	switch {
	case !ok || name == "":
		p.add(key+".upstream.name", "must be one of upstreams[].name")
	case !configured:
		p.add(key+".upstream.name", "%q is not a configured upstream", name)
	case upstreams[i].Format != r.Format && r.Format != "":
		p.add(key+".upstream.name", "%q serves %s, not %s", name, upstreams[i].Format, r.Format)
	}
}

// maxMembers bounds group.members (docs/spec/proxy-and-group.md §2.3).
const maxMembers = 16

// validateMembers checks the members of the group r against the repos of the configuration
// (byID: <format>/<name> to its index): a list of 1 to 16 names, none twice, none a group and at
// most one hosted among those the configuration declares, but in a group of oci repos, whose
// routes say which hosted member serves a path, and of apt repos, whose members are all hosted. A member it does not declare may be in the
// control plane already: the bootstrap checks it there, as it checks merge and an oci group's
// routes (docs/spec/proxy-and-group.md §12.1).
func (r Repo) validateMembers(p *problems, key string, repos []Repo, byID map[string]int) {
	raw, ok := r.Group["members"].([]any)
	if r.Group == nil || !ok || len(raw) == 0 || len(raw) > maxMembers {
		p.add(key+".group.members", "must name 1 to %d repos of format %s", maxMembers, r.Format)
		return
	}
	seen, hosted := map[string]int{}, -1
	for i, v := range raw {
		field := fmt.Sprintf("%s.group.members[%d]", key, i)
		name, ok := v.(string)
		if !ok || name == "" {
			p.add(field, "must be the name of a repo")
			continue
		}
		if first, dup := seen[name]; dup {
			p.add(field, "%q is already group.members[%d]", name, first)
			continue
		}
		seen[name] = i
		if j, declared := byID[r.Format+"/"+name]; declared {
			hosted = memberKind(p, field, name, repos[j].Kind, i, hosted, r.Format == FormatOCI || r.Format == FormatAPT)
		}
	}
}

// memberKind checks the kind of the declared member name, the i-th, and returns the index of
// the hosted member so far: hosted, or i when it is the first. With severalHosted, as in a group
// of oci repos, a second hosted member is no problem.
func memberKind(p *problems, field, name, kind string, i, hosted int, severalHosted bool) int {
	switch {
	case kind == KindGroup:
		p.add(field, "%q is a group; a group is not a member", name)
	case kind != "" && kind != KindHosted:
	case hosted >= 0 && severalHosted:
	case hosted >= 0:
		p.add(field, "%q is a second hosted member, after group.members[%d]", name, hosted)
	default:
		return i
	}
	return hosted
}

func (u Upstream) validate(p *problems, key string) {
	validName(p, key+".name", u.Name)
	validName(p, key+".format", u.Format)
	// The URL is never quoted in errors, as a registry's.
	switch v, err := url.Parse(u.URL); {
	case err != nil || !isHTTP(v):
		p.add(key+".url", "must be an absolute http(s) URL")
	case v.User != nil:
		p.add(key+".url", "must not contain credentials; use auth")
	case v.RawQuery != "" || v.ForceQuery || v.Fragment != "":
		p.add(key+".url", "must not have a query or a fragment")
	}
	if u.Timeout < 0 {
		p.add(key+".timeout", "must not be negative")
	}
	if u.RevalidateTimeout < 0 {
		p.add(key+".revalidateTimeout", "must not be negative")
	}
	if u.MaxMetadataSize < 0 {
		p.add(key+".maxMetadataSize", "must not be negative")
	}
	u.validateSumDB(p, key)
	u.validateAuth(p, key)
	u.validateOCI(p, key)
}

func (u Upstream) validateSumDB(p *problems, key string) {
	if u.SumDB == "" {
		return
	}
	if u.Format != FormatGo {
		p.add(key+".sumdb", "only an upstream of format %s has it", FormatGo)
		return
	}
	// Not quoted, as the URL.
	if v, err := url.Parse(u.SumDB); err != nil || !isHTTP(v) || v.User != nil || v.RawQuery != "" || v.ForceQuery || v.Fragment != "" {
		p.add(key+".sumdb", "must be an absolute http(s) URL without credentials, a query or a fragment")
	}
}

// validateAuth checks the credentials of an upstream: a token file alone, a username with one
// of passwordFile and passwordEnv, whose variable must be set, or a cloud credential alone.
func (u Upstream) validateAuth(p *problems, key string) {
	a := u.Auth
	if a.ECR != nil || a.GCP != nil {
		u.validateCloud(p, key)
		return
	}
	password := a.PasswordFile != "" || a.PasswordEnv != ""
	switch {
	case a.TokenFile != "" && (a.Username != "" || password):
		p.add(key+".auth", "tokenFile is a bearer token: not with username, passwordFile or passwordEnv")
	case a.PasswordFile != "" && a.PasswordEnv != "":
		p.add(key+".auth", "passwordFile and passwordEnv are two places for one password: set one")
	case (a.Username == "") == password:
		p.add(key+".auth", "username and passwordFile or passwordEnv must be set together")
	case a.PasswordEnv != "" && a.Password == "":
		p.add(key+".auth.passwordEnv", "environment variable %q is not set or empty", a.PasswordEnv)
	}
}

// validateCloud checks a cloud credential, auth.ecr or auth.gcp: an oci upstream's, and the only
// key of auth.
func (u Upstream) validateCloud(p *problems, key string) {
	a, field := u.Auth, key+".auth.ecr"
	if a.ECR == nil {
		field = key + ".auth.gcp"
	}
	switch {
	case a.ECR != nil && a.GCP != nil:
		p.add(key+".auth", "ecr and gcp are two cloud credentials: set one")
	case u.Format != FormatOCI:
		p.add(field, "only an upstream of format %s has it", FormatOCI)
	case a.Username != "" || a.PasswordFile != "" || a.PasswordEnv != "" || a.TokenFile != "":
		p.add(field, "is the upstream's credential: not with username, passwordFile, passwordEnv or tokenFile")
	}
	if a.ECR != nil && a.ECR.Endpoint != "" {
		if v, err := url.Parse(a.ECR.Endpoint); err != nil || !isHTTP(v) || v.User != nil {
			p.add(field+".endpoint", "must be an absolute http(s) URL without credentials")
		}
	}
}

// validateOCI checks what only an oci upstream has: a URL without a path, the registry's root,
// and its tokenRealmHosts; another format has neither those nor dockerHub and
// revalidateTimeout.
func (u Upstream) validateOCI(p *problems, key string) {
	if u.Format != FormatOCI {
		if len(u.TokenRealmHosts) > 0 {
			p.add(key+".tokenRealmHosts", "only an upstream of format %s has them", FormatOCI)
		}
		if u.DockerHub != nil {
			p.add(key+".dockerHub", "only an upstream of format %s has it", FormatOCI)
		}
		if u.RevalidateTimeout != 0 {
			p.add(key+".revalidateTimeout", "only an upstream of format %s has it", FormatOCI)
		}
		if u.MaxConcurrentTransits != nil {
			p.add(key+".maxConcurrentTransits", "only an upstream of format %s has it", FormatOCI)
		}
		return
	}
	if n := u.MaxConcurrentTransits; n != nil && *n < -1 {
		p.add(key+".maxConcurrentTransits", "must be -1 (no cap), 0 (no transit) or more")
	}
	if v, err := url.Parse(u.URL); err == nil && isHTTP(v) && strings.Trim(v.Path, "/") != "" {
		p.add(key+".url", "an upstream of format %s is the registry's root, without a path: the API is at /v2/ of the host", FormatOCI)
	}
	for i, h := range u.TokenRealmHosts {
		if !validHost(h) {
			p.add(fmt.Sprintf("%s.tokenRealmHosts[%d]", key, i), "%q is not a host name or an IP address: no scheme, port, path or wildcard", h)
		}
	}
}

// Insecure reports whether the upstream is reached over plain http, which serve warns about:
// what it serves is not authenticated.
func (u Upstream) Insecure() bool {
	v, err := url.Parse(u.URL)
	return err == nil && v.Scheme == "http"
}

func validName(p *problems, key, name string) {
	switch {
	case name == "":
		p.add(key, "must not be empty")
	case len(name) > MaxNameLen || !RepoNamePattern.MatchString(name):
		p.add(key, "%q must be lowercase letters and digits separated by single '.', '_' or '-', at most %d characters", name, MaxNameLen)
	}
}

// validateTokenRealmHosts checks that each of tokenRealmHosts is a host name or an IP address.
func (r Registry) validateTokenRealmHosts(p *problems, key string) {
	for i, h := range r.TokenRealmHosts {
		if !validHost(h) {
			p.add(fmt.Sprintf("%s.tokenRealmHosts[%d]", key, i), "%q is not a host name or an IP address: no scheme, port, path or wildcard", h)
		}
	}
}

// hostLabel is one label of a DNS host name: letters, digits and inner hyphens, at most 63.
var hostLabel = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)

// validHost reports whether h is what the host of a URL may be, without a port: an IP address
// without a zone, or a host name of labels separated by single dots, at most 253 characters,
// without a root dot.
func validHost(h string) bool {
	if a, err := netip.ParseAddr(h); err == nil {
		return a.Zone() == ""
	}
	if h == "" || len(h) > 253 {
		return false
	}
	for l := range strings.SplitSeq(h, ".") {
		if !hostLabel.MatchString(l) {
			return false
		}
	}
	return true
}

func isHTTP(u *url.URL) bool {
	return (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

func (a Auth) validate(p *problems, s Server) {
	if a.Bootstrap.TTL <= 0 {
		p.add("auth.bootstrap.ttl", "must be positive")
	}
	if a.DeployTokens.MaxTTL < 0 {
		p.add("auth.deployTokens.maxTTL", "must not be negative; 0 bounds nothing")
	}
	if d := a.DisableInactiveUsersAfter; d != 0 && d < MinInactiveUsersAfter {
		p.add("auth.disableInactiveUsersAfter", "must be 0, which disables nobody, or at least 24h; 2160h is 90 days")
	}
	if a.ServiceAccounts.MaxTokenTTL < 0 {
		p.add("auth.serviceAccounts.maxTokenTTL", "must not be negative; 0 bounds nothing")
	}
	if o := a.ServiceAccounts.OnOwnerDisabled; o != OwnerFlag && o != OwnerDisable {
		p.add("auth.serviceAccounts.onOwnerDisabled", "%q is not flag or disable", o)
	}
	if a.Approval != ApprovalNone && a.Approval != ApprovalSecondAdmin {
		p.add("auth.approval", "%q is not %s or %s", a.Approval, ApprovalNone, ApprovalSecondAdmin)
	}
	if a.Login.TokenLifetime <= 0 || a.Login.TokenLifetime > MaxLoginTokenLifetime {
		p.add("auth.login.tokenLifetime", "must be positive and at most 24h: a token for longer is a personal access token the person makes")
	}
	if i := a.Login.IdleTimeout; i != 0 && (i < MinLoginIdleTimeout || i >= a.Login.TokenLifetime) {
		p.add("auth.login.idleTimeout", "must be 0 (off), or at least %s and less than auth.login.tokenLifetime (%s)",
			MinLoginIdleTimeout, a.Login.TokenLifetime)
	}
	a.Lockout.validate(p)
	a.Passwords.validate(p)
	a.OIDC.validate(p, s)
	a.ClientCertificates.validate(p, s)
	a.Kubernetes.validate(p, s)
	a.CI.validate(p, s)
}

// validate checks auth.lockout.duration: 0, or from MinLockoutDuration to MaxLockoutDuration.
func (l Lockout) validate(p *problems) {
	if d := l.Duration; d != 0 && (d < MinLockoutDuration || d > MaxLockoutDuration) {
		p.add("auth.lockout.duration", "must be 0, which locks nothing, or from 5m to 24h; 30m for PCI DSS 8.3.4")
	}
}

// validate checks auth.passwords.minLength: from DefaultMinPasswordLength to MaxMinPasswordLength.
func (pw Passwords) validate(p *problems) {
	if n := pw.MinLength; n < DefaultMinPasswordLength || n > MaxMinPasswordLength {
		p.add("auth.passwords.minLength", "must be from %d to %d characters; 12 for PCI DSS 8.3.6", DefaultMinPasswordLength,
			MaxMinPasswordLength)
	}
}

// validate checks auth.kubernetes (docs/spec/rbac.md §9): each cluster's unique name, its issuer
// as auth.oidc.issuer's and unique, and an audience, its own or server.externalURL.
func (k Kubernetes) validate(p *problems, s Server) {
	names, issuers := map[string]bool{}, map[string]bool{}
	for i, c := range k.Clusters {
		key := fmt.Sprintf("auth.kubernetes.clusters[%d]", i)
		if err := CheckIdentitySource(c.Name); err != nil {
			p.add(key+".name", "%s", err)
		} else if names[c.Name] {
			p.add(key+".name", "%q names another cluster too", c.Name)
		}
		names[c.Name] = true
		u, err := url.Parse(c.Issuer)
		switch {
		case err != nil || !isHTTP(u) || u.RawQuery != "" || u.Fragment != "":
			p.add(key+".issuer", "must be an absolute http(s) URL without a query")
		case u.Scheme != "https" && !s.InsecureHTTP:
			p.add(key+".issuer", "must be https (http only with server.insecureHTTP)")
		case issuers[c.Issuer]:
			p.add(key+".issuer", "%q is another cluster's issuer", c.Issuer)
		}
		issuers[c.Issuer] = true
		if c.AudienceOr(s.ExternalURL) == "" {
			p.add(key+".audience", "must be set when server.externalURL is empty")
		}
	}
}

// trustDomainPattern is the rule of a SPIFFE trust domain (SPIFFE ID §2.1).
var trustDomainPattern = regexp.MustCompile(`^[a-z0-9._-]+$`)

// headerName is the rule of an HTTP field name (RFC 9110 §5.1).
var headerName = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]+$")

// validate checks auth.clientCertificates (docs/spec/rbac.md §9): each bundle's unique name, its
// file, its identity and, for spiffe, a trust domain no other bundle has; the forwarded header
// a field name, with a bundle and server.trustedProxies, from which alone it is read.
func (c ClientCertificates) validate(p *problems, s Server) {
	names, domains := map[string]bool{}, map[string]bool{}
	for i, b := range c.Bundles {
		key := fmt.Sprintf("auth.clientCertificates.bundles[%d]", i)
		if err := CheckIdentitySource(b.Name); err != nil {
			p.add(key+".name", "%s", err)
		} else if names[b.Name] {
			p.add(key+".name", "%q names another bundle too", b.Name)
		}
		names[b.Name] = true
		if b.CAFile == "" {
			p.add(key+".caFile", "must be set")
		}
		switch b.Identity {
		case "", CertIdentitySPIFFE:
			switch {
			case !trustDomainPattern.MatchString(b.TrustDomain):
				p.add(key+".trustDomain", "must be a SPIFFE trust domain, lowercase letters, digits, ., - and _")
			case domains[b.TrustDomain]:
				p.add(key+".trustDomain", "%q is another bundle's: one bundle per trust domain", b.TrustDomain)
			}
			domains[b.TrustDomain] = true
		case CertIdentityCN, CertIdentityDNS:
			if b.TrustDomain != "" {
				p.add(key+".trustDomain", "is for a spiffe bundle only")
			}
		default:
			p.add(key+".identity", "%q is not spiffe, cn or dns", b.Identity)
		}
	}
	if h := c.ForwardedHeader; h != "" {
		switch {
		case !headerName.MatchString(h):
			p.add("auth.clientCertificates.forwardedHeader", "%q is not a header name", h)
		case len(c.Bundles) == 0:
			p.add("auth.clientCertificates.forwardedHeader", "needs a bundle to verify the certificate against")
		case len(s.TrustedProxies) == 0:
			p.add("auth.clientCertificates.forwardedHeader", "is read from server.trustedProxies only: list the edge there")
		}
	}
}

// validate checks auth.oidc when its issuer is set (docs/spec/rbac.md §8): an absolute issuer
// without a query, https unless server.insecureHTTP; a client id and the file of its secret;
// server.externalURL, the base of the redirect URI; a user name claim; a lifetime of at most a
// year; a refresh interval that is 0, or from 1m to less than the lifetime (#1282).
func (o OIDC) validate(p *problems, s Server) {
	if o.Issuer == "" {
		return
	}
	u, err := url.Parse(o.Issuer)
	switch {
	case err != nil || !isHTTP(u) || u.RawQuery != "" || u.Fragment != "":
		p.add("auth.oidc.issuer", "must be an absolute http(s) URL without a query")
	case u.Scheme != "https" && !s.InsecureHTTP:
		p.add("auth.oidc.issuer", "must be https (http only with server.insecureHTTP)")
	}
	if o.ClientID == "" {
		p.add("auth.oidc.clientID", "must be set when auth.oidc.issuer is")
	}
	if o.ClientSecretFile == "" {
		p.add("auth.oidc.clientSecretFile", "must be set when auth.oidc.issuer is")
	}
	if s.ExternalURL == "" {
		p.add("server.externalURL", "must be set for auth.oidc: the redirect URI is <externalURL>/-/oidc/callback")
	}
	if o.UsernameClaim == "" {
		p.add("auth.oidc.usernameClaim", "must not be empty")
	}
	if o.TokenLifetime <= 0 || o.TokenLifetime > MaxOIDCTokenLifetime {
		p.add("auth.oidc.tokenLifetime", "must be positive and at most 8760h (a year)")
	}
	o.Refresh.validate(p, o.TokenLifetime)
	mfaValues(p, "auth.oidc.mfa.amr", o.MFA.AMR, MaxMFAAMRValue)
	mfaValues(p, "auth.oidc.mfa.acr", o.MFA.ACR, MaxMFAACRValue)
}

// validate checks auth.oidc.refresh.interval (#1282): 0, which is off, or from
// MinOIDCRefreshInterval to less than lifetime, auth.oidc.tokenLifetime.
func (r OIDCRefresh) validate(p *problems, lifetime time.Duration) {
	if i := r.Interval; i != 0 && (i < MinOIDCRefreshInterval || i >= lifetime) {
		p.add("auth.oidc.refresh.interval", "must be 0 (off), or at least %s and less than auth.oidc.tokenLifetime (%s); "+
			"15m for PCI DSS 8.2.5", MinOIDCRefreshInterval, lifetime)
	}
}

// mfaValues checks the values of the list key of auth.oidc.mfa: each not empty and at most max
// bytes, the longest that a sign-in keeps, so that each can match one (docs/spec/rbac.md §10).
func mfaValues(p *problems, key string, values []string, maxLen int) {
	for i, v := range values {
		if v == "" || len(v) > maxLen {
			p.add(fmt.Sprintf("%s[%d]", key, i), "must be 1 to %d bytes", maxLen)
		}
	}
}
