package config

import (
	"fmt"
	"net/url"
	"strings"
	"time"
)

// Config is the whole configuration file. The YAML keys are camelCase, as in
// docs/spec/layout.md §6; docs/configuration.md describes every key.
type Config struct {
	Server      Server      `yaml:"server"`
	Log         Log         `yaml:"log"`
	Audit       Audit       `yaml:"audit"`
	Database    Database    `yaml:"database"`
	Registries  []Registry  `yaml:"registries"`
	Upstreams   []Upstream  `yaml:"upstreams"`
	Ingest      Ingest      `yaml:"ingest"`
	Reconcile   Reconcile   `yaml:"reconcile"`
	Auth        Auth        `yaml:"auth"`
	Keys        Keys        `yaml:"keys"`
	Attachments Attachments `yaml:"attachments"`
	Browse      Browse      `yaml:"browse"`
	Webhooks    Webhooks    `yaml:"webhooks"`
	Policy      Policy      `yaml:"policy"`
	Repos       []Repo      `yaml:"repos"`
}

// Server configures the HTTP server.
type Server struct {
	// Listen is the TCP address to listen on, host:port; ":8080" listens on every interface.
	Listen string `yaml:"listen"`
	// ExternalURL is the base of every absolute URL Lajstrom renders (docs/spec/http-routing.md
	// §1): https://<host>[:port], no path, query or fragment; http only for a loopback host with
	// InsecureHTTP. Required but for the dev stack (InsecureHTTP), where the realm and the
	// audience of the bearer tokens then come from the request's Host (#248).
	ExternalURL string `yaml:"externalURL"`
	// InsecureHTTP allows an http ExternalURL on a loopback host, for the dev stack: clients see
	// Lajstrom over TLS only everywhere else.
	InsecureHTTP bool `yaml:"insecureHTTP"`
	// TLS makes Lajstrom terminate TLS itself, for a single host; empty when TLS terminates at
	// the edge.
	TLS TLS `yaml:"tls"`
	// FQDN is the FQDN mode, a host per repo (docs/spec/http-routing.md §1.1); off when its
	// Domain is empty.
	FQDN FQDN `yaml:"fqdn"`
	// ShutdownTimeout bounds the graceful shutdown: in-flight requests get this long to finish.
	ShutdownTimeout time.Duration `yaml:"shutdownTimeout"`
	// ShutdownDelay is how long the server keeps serving after the signal, not ready and with
	// keep-alives off, before the listener closes and ShutdownTimeout begins: the time the edge
	// needs to stop sending to it. Zero closes the listener at once; negative is invalid.
	ShutdownDelay time.Duration `yaml:"shutdownDelay"`
	// MaxManifestSize is the largest manifest a PUT to /v2 may carry, in bytes; the facade reads
	// a manifest into memory. Load sets DefaultMaxManifestSize; zero means the default too,
	// negative is invalid.
	MaxManifestSize int64 `yaml:"maxManifestSize"`
	// MaxCreatedAhead and MaxCreatedBehind bound org.opencontainers.image.created of a version
	// pushed to /v2: at most this far after and before the server's clock, else the manifest is
	// refused (a version's publish time, which retention reads). Load sets
	// DefaultMaxCreatedAhead and DefaultMaxCreatedBehind; zero means the default too, negative
	// is invalid.
	MaxCreatedAhead  time.Duration `yaml:"maxCreatedAhead"`
	MaxCreatedBehind time.Duration `yaml:"maxCreatedBehind"`
	// MetricsListen is the address of the metrics listener, host:port: GET /metrics, and
	// /debug/pprof/ with Pprof (docs/spec/http-routing.md §5). Never the public host; empty
	// turns it off.
	MetricsListen string `yaml:"metricsListen"`
	// Pprof serves /debug/pprof/ on the metrics listener.
	Pprof bool `yaml:"pprof"`
	// StallTimeout is how long a request body or a response may make no progress, no byte read
	// from the client or taken by it, before the connection is closed. A transfer of any
	// length passes while it moves. Zero turns it off; negative is invalid.
	StallTimeout time.Duration `yaml:"stallTimeout"`
	// MaxConcurrentUploads is how many uploads (POST, PUT and PATCH to the frontends and /v2)
	// one replica runs at once; the next one is answered 503 with Retry-After. Load sets
	// DefaultMaxConcurrentUploads; zero in the file means no limit; negative is invalid.
	MaxConcurrentUploads int `yaml:"maxConcurrentUploads"`
	// SpoolBudget is how many bytes the spooled /v2 chunks of registries[].uploads.
	// spoolUnknownLength may hold at once on one replica, of every registry; a chunk that would
	// pass it is answered 503 with Retry-After (#427). Zero means no budget; negative is invalid.
	SpoolBudget int64 `yaml:"spoolBudget"`
	// UploadSessions bounds the live /v2 upload sessions of one principal on one replica.
	UploadSessions UploadSessions `yaml:"uploadSessions"`
	// TrustedProxies are the peers whose X-Forwarded-For is believed, as CIDR prefixes; a bare
	// address is one host (ADR 0011). Empty: the peer of the connection is the client.
	TrustedProxies []string `yaml:"trustedProxies"`
	// CORSOrigins are the origins of a web UI that reads /api/v1 from another origin
	// (docs/spec/http-routing.md §4, #949), each exactly as a browser sends it in Origin:
	// https://<host>[:port] in lower case, http only for a loopback host. Empty: same origin only.
	CORSOrigins []string `yaml:"corsOrigins"`
}

// UploadSessions bounds the live upload sessions of /v2 that one principal holds on one replica
// (docs/spec/http-routing.md §2, #246): a session is live while a request on it runs and for 5
// minutes after the last one ended. Load sets the defaults; zero in the file means no bound;
// negative is invalid.
type UploadSessions struct {
	// PerRepo bounds the live sessions of a principal in one repo.
	PerRepo int `yaml:"perRepo"`
	// PerPrincipal bounds the live sessions of a principal in all repos.
	PerPrincipal int `yaml:"perPrincipal"`
}

// TLS is the certificate of the listener when Lajstrom terminates TLS itself. Both files are
// PEM; set both or neither.
type TLS struct {
	// CertFile is the certificate chain, the server's certificate first.
	CertFile string `yaml:"certFile"`
	// KeyFile is the private key of the certificate.
	KeyFile string `yaml:"keyFile"`
}

// FQDN configures the FQDN mode (docs/spec/http-routing.md §1.1).
type FQDN struct {
	// Domain is the DNS name below which every repo also has a host, <repo>.<domain> and
	// <repo>.<format>.<domain>, served as the path form of the repo. Empty turns the mode off.
	Domain string `yaml:"domain"`
}

// Log configures the process logger. The --log-level and --log-format flags override it.
type Log struct {
	// Level is debug, info, warn or error.
	Level string `yaml:"level"`
	// Format is text or json.
	Format string `yaml:"format"`
}

// Audit configures the export of the audit log (docs/spec/rbac.md §5, #1278).
type Audit struct {
	// Log writes every audit row as a log line on standard error once its change commits, msg
	// audit at info whatever log.level says. A key of its own, not of log, so that a change of
	// it is a config.change row.
	Log bool `yaml:"log"`
}

// Database selects the index database (docs/spec/index-schema.md).
type Database struct {
	// Driver is sqlite or postgres.
	Driver string `yaml:"driver"`
	// DSN is the data source name of the driver, e.g. file:lajstrom.db or postgres://…. Load
	// sets DefaultDatabaseDSN for sqlite when it is empty; postgres has no default.
	DSN string `yaml:"dsn"`
}

// Registry is one backend OCI registry; repos refer to it by Name.
type Registry struct {
	// Name identifies the registry in repos[].registry.
	Name string `yaml:"name"`
	// Type is generic (distribution, Zot, Harbor, GHCR), ecr or harbor.
	Type string `yaml:"type"`
	// URL is the registry's base URL, http(s)://<host>[:port], without a path, a query or a
	// fragment: a project or an owner goes in Prefix.
	URL string `yaml:"url"`
	// Prefix is the instance prefix prepended to every OCI repository name, e.g. "art/";
	// empty for none. Only the provider sees it (docs/spec/http-routing.md §2).
	Prefix string `yaml:"prefix"`
	// Auth holds Lajstrom's own credentials for the registry.
	Auth RegistryAuth `yaml:"auth"`
	// TokenRealmHosts are the host names, besides the registry's own, that the token realm of
	// its bearer challenge may be on, so that the credentials go there: exact names or IP
	// addresses, no port and no wildcard. A realm on one of them must be https. The generic
	// provider adds the hosts of its vendor table for the registries it knows by host name
	// (GitLab.com, Docker Hub).
	TokenRealmHosts []string `yaml:"tokenRealmHosts"`
	// Timeout bounds one request up to the response headers: dial, TLS handshake and the wait
	// for the headers. It does not bound streaming a body. Load sets DefaultRegistryTimeout
	// when it is zero; negative is invalid.
	Timeout time.Duration `yaml:"timeout"`
	// Retries is the maximum number of retries of a failed idempotent request (429, 5xx but
	// 501 and 505, timeouts, connections refused, reset or closed without an answer; never
	// another 4xx), and of a blob upload from content that can be rewound, as a whole. Load
	// sets DefaultRegistryRetries when it is zero; negative disables retries.
	Retries int `yaml:"retries"`
	// Capabilities overrides what probing finds, for backends that lie or cannot be probed.
	Capabilities CapabilityOverrides `yaml:"capabilities"`
	// Referrers is how the referrers of a manifest are kept in the registry.
	Referrers RegistryReferrers `yaml:"referrers"`
	// Uploads changes how the chunks of a /v2 upload are sent to the registry.
	Uploads RegistryUploads `yaml:"uploads"`
	// ECR configures a registry of type ecr; it must stay empty for the other types.
	ECR ECR `yaml:"ecr"`
	// Harbor configures a registry of type harbor; it must stay empty for the other types.
	Harbor Harbor `yaml:"harbor"`
}

// Harbor configures a registry of type harbor (internal/provider/harbor,
// docs/registries/harbor.md). The project is the first component of Prefix, which type harbor
// requires; the credentials are Auth's, a robot account's, for /v2 and for Harbor's REST API.
type Harbor struct {
	// CreateProject creates the project, private and with Harbor's default quota, when it does
	// not exist. Harbor lets only a system robot with the permission project:create (or an
	// administrator) create one; without it the project must exist.
	CreateProject bool `yaml:"createProject"`
}

// IsZero reports whether h sets nothing, as for a registry of another type.
func (h Harbor) IsZero() bool { return !h.CreateProject }

// ECR configures a registry of type ecr (internal/provider/ecr, docs/registries/ecr.md): where
// its API is and how the repositories Lajstrom creates are set up. The credentials come from
// the AWS SDK's default chain (environment, shared profile, web identity as with IRSA, the
// instance or task role), never from the file: registries[].auth stays empty.
type ECR struct {
	// Region is the AWS region of the registry. Empty: the region in the URL's host
	// (<account>.dkr.ecr.<region>.amazonaws.com), else the SDK's (AWS_REGION, the profile).
	Region string `yaml:"region"`
	// Endpoint replaces the endpoint of the ECR API, an http(s) URL: a VPC endpoint, or a mock
	// such as moto in the tests. Empty: the SDK's endpoint for the region.
	Endpoint string `yaml:"endpoint"`
	// ImageTagMutability of the repositories Lajstrom creates: IMMUTABLE (empty means it),
	// IMMUTABLE_WITH_EXCLUSION, MUTABLE or MUTABLE_WITH_EXCLUSION.
	ImageTagMutability string `yaml:"imageTagMutability"`
	// ImageTagMutabilityExclusions are the wildcard filters of a *_WITH_EXCLUSION mutability,
	// such as "sha256-*"; required with one, not allowed with the others.
	ImageTagMutabilityExclusions []string `yaml:"imageTagMutabilityExclusions"`
	// Encryption of the repositories Lajstrom creates: AES256 (empty means it), KMS or
	// KMS_DSSE.
	Encryption string `yaml:"encryption"`
	// KMSKey is the KMS key of KMS or KMS_DSSE encryption, an ARN, ID or alias; empty is the
	// AWS managed key of ECR.
	KMSKey string `yaml:"kmsKey"`
	// ForceDelete makes a repository delete remove a repository that still holds images;
	// without it, ECR refuses that delete.
	ForceDelete bool `yaml:"forceDelete"`
}

// IsZero reports whether e sets nothing, as for a registry of another type.
func (e ECR) IsZero() bool {
	return e.Region == "" && e.Endpoint == "" && e.ImageTagMutability == "" && len(e.ImageTagMutabilityExclusions) == 0 &&
		e.Encryption == "" && e.KMSKey == "" && !e.ForceDelete
}

// CapabilityOverrides are the capabilities a registry configuration sets by hand. A set value
// replaces what the provider found by probing; an unset one (nil, or 0 for MaxBlobSize) leaves
// it. The fields are those of provider.Capabilities.
type CapabilityOverrides struct {
	// CreateOnPush: pushing to a new repository creates it.
	CreateOnPush *bool `yaml:"createOnPush"`
	// Referrers: the backend serves the OCI referrers API; false makes the provider use the
	// sha256-<digest> tag schema without asking.
	Referrers *bool `yaml:"referrers"`
	// Catalog: the backend lists repositories; false makes ListRepositories unsupported
	// without probing, for backends whose _catalog is missing or useless.
	Catalog *bool `yaml:"catalog"`
	// DeleteManifest: manifests can be deleted.
	DeleteManifest *bool `yaml:"deleteManifest"`
	// ImmutableTags: the backend itself refuses to re-point a tag.
	ImmutableTags *bool `yaml:"immutableTags"`
	// BlobRedirect: blob downloads may redirect; false makes OpenBlob follow every redirect
	// and stream, so that a client never gets a URL of the backend.
	BlobRedirect *bool `yaml:"blobRedirect"`
	// MaxBlobSize is the largest blob the backend accepts, in bytes; 0 leaves it unset.
	MaxBlobSize int64 `yaml:"maxBlobSize"`
	// Consistency is the backend's read-after-write model, ConsistencyStrong or
	// ConsistencyEventual; empty leaves it unset.
	Consistency string `yaml:"consistency"`
	// ConsistencyBound is the longest lag measured on an eventual backend, from the 2xx of a
	// write until every read sees it (lajstrom registry probe); 0 leaves it unset. Must not be
	// negative, nor set with consistency strong.
	ConsistencyBound time.Duration `yaml:"consistencyBound"`
	// MaxNameDepth is the most components the backend takes in a repository name below the
	// instance prefix; 0 leaves it unset. Must not be negative.
	MaxNameDepth int `yaml:"maxNameDepth"`
	// TagsFoldCase: the backend stores a tag lower-cased and resolves tags without case, as
	// Gitea and Forgejo do, whose vendor table entries set it.
	TagsFoldCase *bool `yaml:"tagsFoldCase"`
	// BuildRoutes: the backend creates no repository whose name ends in a build route,
	// …/build, …/build/<x> or …/build/<x>/logs|status (Quay since quay/quay@77b369a); a
	// publish of a new package so named is refused before anything is pushed. The vendor
	// table sets it for Quay; false turns it off for a Quay that creates such names.
	BuildRoutes *bool `yaml:"buildRoutes"`
}

// The models of registries[].capabilities.consistency.
const (
	ConsistencyStrong   = "strong"
	ConsistencyEventual = "eventual"
)

// RegistryReferrers is how the provider keeps the referrers of a manifest in the registry
// (docs/configuration.md, registries).
type RegistryReferrers struct {
	// AlwaysTag writes the sha256-<digest> tag-schema index of a subject on every referrer push
	// also where the registry has the referrers API, and lists referrers from both: insurance
	// against a garbage collector that deletes the referrers no tag names (#326).
	AlwaysTag bool `yaml:"alwaysTag"`
}

// RegistryUploads is how the provider sends the chunks of a /v2 upload session to a registry
// (docs/configuration.md, Uploads).
type RegistryUploads struct {
	// SpoolUnknownLength spools a chunk of unknown length into a session that already holds
	// bytes to a temporary file for its one request, to send it with Content-Range, for the
	// registries that refuse it streamed: Gitea and Forgejo (400), JFrog (416). Off by default:
	// Lajstrom runs on ephemeral disks, and nothing on /v2 writes to disk unless the operator
	// asks for it (#425).
	SpoolUnknownLength bool `yaml:"spoolUnknownLength"`
	// ChunkSize is the size of the chunks, each a PATCH, of the uploads that Lajstrom streams
	// into the registry itself (ADR 0014); 0 takes the vendor table's: 4 MiB on GHCR, else
	// 8 MiB. Must not be negative nor above MaxUploadChunkSize.
	ChunkSize int `yaml:"chunkSize"`
}

// MaxUploadChunkSize bounds registries[].uploads.chunkSize, 256 MiB: what one upload holds in
// memory at most (provider.NewChunkedWriter).
const MaxUploadChunkSize = 256 << 20

// RegistryAuth holds the credentials Lajstrom uses towards a registry. The password never
// comes from the file: PasswordEnv names the environment variable that holds it, and Load
// copies its value into Password. String and GoString leave the password out, and so does
// JSON encoding.
type RegistryAuth struct {
	// Username is the user name for HTTP Basic or token authentication.
	Username string `yaml:"username"`
	// Password is the resolved value of PasswordEnv. It cannot be set in the file.
	Password string `yaml:"-" json:"-"`
	// PasswordEnv is the name of the environment variable that holds the password.
	PasswordEnv string `yaml:"passwordEnv"`
}

// String describes a without the password.
func (a RegistryAuth) String() string {
	return fmt.Sprintf("{username: %q, passwordEnv: %q}", a.Username, a.PasswordEnv)
}

// GoString implements fmt.GoStringer for %#v, without the password.
func (a RegistryAuth) GoString() string {
	return fmt.Sprintf("config.RegistryAuth{Username:%q, PasswordEnv:%q}", a.Username, a.PasswordEnv)
}

// Upstream is a registry that proxy repos of one format serve and keep what they fetched from
// (docs/spec/proxy-and-group.md §2.1, ADR 0013). It is the operator's, like a Registry: a proxy
// repo names it by Name, and the management API never takes its URL or its credentials.
type Upstream struct {
	// Name identifies the upstream in repos[].upstream.name; the grammar of registry names.
	Name string `yaml:"name"`
	// Format is the plugin whose proxy repos it serves; serve checks that the plugin has the
	// kind proxy.
	Format string `yaml:"format"`
	// URL is the base of every request, http(s), with a path or not; no credentials, query or
	// fragment. http is accepted, with a warning at start.
	URL string `yaml:"url"`
	// Auth holds Lajstrom's own credentials for the upstream, as files that serve reads at start.
	Auth UpstreamAuth `yaml:"auth"`
	// Timeout bounds the wait for the response headers (connecting and TLS at most 10 s each)
	// and every wait for the next bytes of a body. Load sets DefaultUpstreamTimeout when it is
	// zero; negative is invalid.
	Timeout time.Duration `yaml:"timeout"`
	// Retries is the number of retries of a request, as for a registry. Load sets
	// DefaultUpstreamRetries when it is zero; negative disables retries.
	Retries int `yaml:"retries"`
	// RevalidateTimeout bounds, whole, the HEAD with which an oci upstream is asked for a tag
	// whose cached row expired: one attempt, no retries, and on a failure or no answer within
	// it the row is served as it is (docs/spec/proxy-and-group.md §11.4). A tag without a row
	// keeps Timeout and Retries. Load sets DefaultUpstreamRevalidateTimeout on an oci upstream
	// when it is zero; negative is invalid, and refused on another format.
	RevalidateTimeout time.Duration `yaml:"revalidateTimeout"`
	// MaxMetadataSize is the largest document the upstream may answer for one name, in bytes;
	// a larger one is not cached. Load sets DefaultUpstreamMaxMetadataSize when it is zero;
	// negative is invalid.
	MaxMetadataSize int64 `yaml:"maxMetadataSize"`
	// SumDB is the URL of the checksum database whose requests the proxy repos of a go upstream
	// answer from there, the database's name being the URL without its scheme; see ChecksumDB.
	// Refused on another format.
	SumDB string `yaml:"sumdb"`
	// TokenRealmHosts are an oci upstream's host names, besides its own, that the realm of its
	// bearer challenge may be on, over https, as Registry.TokenRealmHosts
	// (docs/spec/proxy-and-group.md §11.1). Refused on another format.
	TokenRealmHosts []string `yaml:"tokenRealmHosts"`
	// DockerHub says that an oci upstream is Docker Hub or a mirror of it: a path of one
	// component is library/<path> (§11.7). Nil means DockerHubHost of the URL; see
	// IsDockerHub. Refused on another format.
	DockerHub *bool `yaml:"dockerHub"`
	// MaxConcurrentTransits caps an oci upstream's transits of one blob on a replica: the
	// requests that do not hold the blob's claim, streamed from the upstream to their client
	// while its copy into the backend runs (§11.8). Nil or -1 is no cap, 0 turns transit off;
	// below -1 is invalid. Refused on another format.
	MaxConcurrentTransits *int `yaml:"maxConcurrentTransits"`
}

// FormatOCI is the format of an upstream that oci proxy repos pull through from: a registry of
// the distribution API (ADR 0018), which no plugin serves.
const FormatOCI = "oci"

// FormatGo is the format of the upstreams that have a checksum database (docs/spec/
// http-routing.md, go).
const FormatGo = "go"

// FormatAPT is the format whose groups have hosted members only, any number of them: its plugin
// renders a group's documents from their versions (docs/spec/proxy-and-group.md §8.6).
const FormatAPT = "apt"

// ChecksumDB returns the URL of the go upstream's checksum database: SumDB, or
// https://sum.golang.org for the public proxy, proxy.golang.org, which does not answer for the
// database itself. "" is an upstream that is asked below its own URL.
func (u Upstream) ChecksumDB() string {
	if u.SumDB != "" || u.Format != FormatGo {
		return u.SumDB
	}
	if v, err := url.Parse(u.URL); err == nil && strings.EqualFold(strings.TrimSuffix(v.Hostname(), "."), "proxy.golang.org") {
		return "https://sum.golang.org"
	}
	return ""
}

// DockerHubHost reports whether host is Docker Hub's registry: registry-1.docker.io or
// docker.io, the hosts of the vendor table's realm auth.docker.io.
func DockerHubHost(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	return host == "registry-1.docker.io" || host == "docker.io"
}

// IsDockerHub reports whether the oci upstream u is Docker Hub or a mirror of it: DockerHub
// when it is set, else whether the URL's host is Docker Hub's.
func (u Upstream) IsDockerHub() bool {
	if u.DockerHub != nil {
		return *u.DockerHub
	}
	v, err := url.Parse(u.URL)
	return err == nil && u.Format == FormatOCI && DockerHubHost(v.Hostname())
}

// UpstreamAuth names where Lajstrom's credentials for an upstream are: HTTP Basic with
// Username and PasswordFile or PasswordEnv, a bearer token with TokenFile, or on an oci upstream
// a cloud's credential, ECR or GCP. Load resolves PasswordEnv; serve reads the files, at start, as it
// reads keys.masterKeyFile.
type UpstreamAuth struct {
	// Username is the user of HTTP Basic, with PasswordFile or PasswordEnv.
	Username string `yaml:"username"`
	// PasswordFile is the file that holds the password of Username.
	PasswordFile string `yaml:"passwordFile"`
	// PasswordEnv is the name of the environment variable that holds the password of Username.
	PasswordEnv string `yaml:"passwordEnv"`
	// Password is the resolved value of PasswordEnv. It cannot be set in the file.
	Password string `yaml:"-"`
	// TokenFile is the file that holds a bearer token (Authorization: Bearer), npm's
	// _authToken. Not with Username.
	TokenFile string `yaml:"tokenFile"`
	// ECR, set (ecr: {}), takes an oci upstream's credential from Amazon ECR: the authorization
	// token of the AWS SDK's credentials, replaced before it expires
	// (docs/spec/proxy-and-group.md §11.1). Not with the other keys.
	ECR *UpstreamECR `yaml:"ecr"`
	// GCP, set (gcp: {}), takes an oci upstream's credential from the GCP metadata server: an
	// access token of the workload's service account, replaced before it expires
	// (docs/spec/proxy-and-group.md §11.1). Not with the other keys.
	GCP *UpstreamGCP `yaml:"gcp"`
}

// UpstreamECR is upstreams[].auth.ecr: where an oci upstream on ECR gets its token.
type UpstreamECR struct {
	// Region is the region of the ECR API that gives the token. Empty: the region in the URL's
	// host, else the SDK's (AWS_REGION, the profile).
	Region string `yaml:"region"`
	// Endpoint replaces the endpoint of the ECR API, an http(s) URL: a VPC endpoint, or moto in
	// the tests. Empty: the SDK's for the region.
	Endpoint string `yaml:"endpoint"`
}

// String describes e.
func (e UpstreamECR) String() string {
	return fmt.Sprintf("{region: %q, endpoint: %q}", e.Region, e.Endpoint)
}

// UpstreamGCP is upstreams[].auth.gcp, which has no keys: the metadata server's host comes from
// GCE_METADATA_HOST, as Google's libraries read it.
type UpstreamGCP struct{}

// String describes g.
func (UpstreamGCP) String() string { return "{}" }

// String describes a without the password.
func (a UpstreamAuth) String() string {
	return fmt.Sprintf("{username: %q, passwordFile: %q, passwordEnv: %q, tokenFile: %q, ecr: %v, gcp: %v}", a.Username, a.PasswordFile,
		a.PasswordEnv, a.TokenFile, a.ECR, a.GCP)
}

// GoString implements fmt.GoStringer for %#v, without the password.
func (a UpstreamAuth) GoString() string {
	return fmt.Sprintf("config.UpstreamAuth{Username:%q, PasswordFile:%q, PasswordEnv:%q, TokenFile:%q, ECR:%v, GCP:%v}", a.Username,
		a.PasswordFile, a.PasswordEnv, a.TokenFile, a.ECR, a.GCP)
}

// Ingest configures the write path (internal/ingest).
type Ingest struct {
	// ClaimTTL is how long a publish's claim on a tag holds off a publish of other bytes to the
	// same tag; a claim older than this is stale, and the next publish takes it over
	// (docs/spec/index-schema.md, Coordination). It must outlast a manifest PUT and one index
	// transaction, not the blob uploads, which come before the claim. Must not be negative.
	ClaimTTL time.Duration `yaml:"claimTTL"`
	// VisibilityTimeout is how long a publish reads back what it pushed until the registry
	// serves it, before it answers 503 (the visibility barrier, docs/registries/README.md,
	// Consistency), twice that for a referrer; a registry's capabilities.consistencyBound
	// raises it. Must not be negative; zero means the default.
	VisibilityTimeout time.Duration `yaml:"visibilityTimeout"`
}

// Reconcile configures the reconcile loop: a reindex of every repo with prune, run by serve
// on a schedule (docs/operations.md, Reconcile), and what every prune keeps.
type Reconcile struct {
	// Interval is the time between two runs on one replica; the first comes after a random
	// part of it. 0 turns the loop off. Must not be negative.
	Interval time.Duration `yaml:"interval"`
	// GraceAge is how long after ingest wrote a row, or a run last saw its manifest in the
	// registry, prune keeps the row whatever the registry answers: the read-after-write lag of
	// the registry and of what is between (docs/spec/guarantees.md, INV-5). It holds for the
	// loop, lajstrom reindex and the API's reindex. 0 means the default; must not be negative.
	GraceAge time.Duration `yaml:"graceAge"`
}

// Webhooks configures the delivery of webhooks on this replica (docs/spec/webhooks.md §4).
type Webhooks struct {
	// AllowedHosts are dialed as they are: over http, and at addresses that are not public.
	// Any other host only over https at public addresses (egress.Guard).
	AllowedHosts []string `yaml:"allowedHosts"`
	// Timeout bounds one attempt; zero means the default, and it must not be negative nor more
	// than MaxWebhookTimeout.
	Timeout time.Duration `yaml:"timeout"`
	// MaxAttempts is how many attempts a delivery gets before it is failed; at least 1.
	MaxAttempts int `yaml:"maxAttempts"`
	// Retention is the age past which a delivery-log row is deleted; must be positive.
	Retention time.Duration `yaml:"retention"`
	// Workers is the number of deliveries in flight on this replica; 0 turns delivery off here.
	// Must not be negative.
	Workers int `yaml:"workers"`
}

// Auth configures authentication (docs/spec/rbac.md).
type Auth struct {
	// AnonymousRead is the server-wide switch for anonymous read: when false, no repo is
	// readable without credentials, whatever its own anonymousRead (RBAC, issue #45).
	AnonymousRead bool `yaml:"anonymousRead"`
	// DisableInactiveUsersAfter disables a user who has not authenticated for this long, at its
	// next authentication (docs/spec/rbac.md §1, Inactive users; #1283). Zero, the default,
	// disables nobody; otherwise at least MinInactiveUsersAfter.
	DisableInactiveUsersAfter time.Duration `yaml:"disableInactiveUsersAfter"`
	// LocalPasswords is whether a local user's password is a credential (docs/spec/rbac.md §1,
	// Local passwords; #1280); true by default. false refuses every password, on every route that
	// takes one, and sets none: people log in through OIDC, which serve then requires.
	LocalPasswords bool `yaml:"localPasswords"`
	// Lockout locks a local user's password after wrong passwords in a row (docs/spec/rbac.md §1,
	// Local passwords; #1280).
	Lockout Lockout `yaml:"lockout"`
	// Passwords are the rules of a local user's password and its change at first use
	// (docs/spec/rbac.md §1, Local passwords; #1281).
	Passwords Passwords `yaml:"passwords"`
	// Bootstrap is the one-time token that makes the first admin (docs/auth.md, Bootstrap).
	Bootstrap Bootstrap `yaml:"bootstrap"`
	// OIDC is the OIDC login (docs/spec/rbac.md §8, #69); off while its issuer is empty.
	OIDC OIDC `yaml:"oidc"`
	// ClientCertificates are the CAs whose client certificates are a credential of /v2/token
	// (docs/spec/rbac.md §9, #1019); off while it has no bundle.
	ClientCertificates ClientCertificates `yaml:"clientCertificates"`
	// Kubernetes are the clusters whose service-account tokens are a credential of /v2/token
	// (docs/spec/rbac.md §9, KEP-4412); off while it has no cluster.
	Kubernetes Kubernetes `yaml:"kubernetes"`
	// DeployTokens is the policy of the deploy tokens (docs/spec/rbac.md §1, #1286).
	DeployTokens DeployTokens `yaml:"deployTokens"`
	// ServiceAccounts is the policy of the service accounts (docs/spec/rbac.md §1, #1020).
	ServiceAccounts ServiceAccounts `yaml:"serviceAccounts"`
	// Login is the sign-in of a web UI, POST /api/v1/login (docs/spec/rbac.md §10, #70).
	Login Login `yaml:"login"`
	// CI is token exchange for CI (docs/spec/rbac.md §11, #937); off while it has no issuer.
	CI CI `yaml:"ci"`
	// Admin is the admin mode (docs/spec/rbac.md §12, #1276).
	Admin Admin `yaml:"admin"`
	// Approval is who approves the changes that grant the most, made through the API
	// (docs/spec/rbac.md §13, #1285): ApprovalNone, the default, makes every change at once;
	// ApprovalSecondAdmin makes an admin binding, a binding on */* and a deploy token over a mask
	// with write requests that an admin other than the requester approves. The command line makes
	// them at once whatever it says.
	Approval string `yaml:"approval"`
	// RequireReason makes a reason required with every change of the control plane
	// (docs/spec/rbac.md §13, #1285): changeReason through the API, 400 without it, and --reason
	// or LAJSTROM_REASON on the command line, exit status 2 without it. A person's own tokens and
	// password, the bootstrap and the writes of artifacts need none. false by default: a reason is
	// taken when given.
	RequireReason bool `yaml:"requireReason"`
}

// The values of auth.approval (docs/spec/rbac.md §13).
const (
	// ApprovalNone makes every change at once, as before #1285.
	ApprovalNone = "none"
	// ApprovalSecondAdmin makes the changes that grant the most requests for a second admin.
	ApprovalSecondAdmin = "second-admin"
)

// Admin configures the admin role (docs/spec/rbac.md §12).
type Admin struct {
	// RequireMFA is the admin mode: an admin binding counts only for the token of a web UI's
	// sign-in through OIDC whose ID token shows a second factor (auth.oidc.mfa); passwords,
	// personal access tokens and service accounts' tokens keep their other bindings. false by
	// default; true for PCI DSS 8.4.1. serve refuses it without auth.oidc.issuer.
	RequireMFA bool `yaml:"requireMFA"`
}

// Lockout configures the lockout of local passwords (docs/spec/rbac.md §1, Local passwords).
type Lockout struct {
	// Duration is how long 10 wrong passwords in a row lock a user's password, counted in the
	// index across the replicas. Zero, the default, counts nothing and locks nothing; otherwise
	// from MinLockoutDuration to MaxLockoutDuration. It does nothing while LocalPasswords is false.
	Duration time.Duration `yaml:"duration"`
}

// Passwords configures the rules of a local user's password and its change at first use
// (docs/spec/rbac.md §1, Local passwords; #1281). The rules count when a password is set: a
// password set before keeps working until it is changed. None of it does anything while
// LocalPasswords is false.
type Passwords struct {
	// MinLength is the fewest characters of a password, counted as Unicode code points;
	// DefaultMinPasswordLength by default, from it to MaxMinPasswordLength. 12 for PCI DSS 8.3.6.
	MinLength int `yaml:"minLength"`
	// RequireLettersAndDigits requires a letter (Unicode category L) and a digit (Nd) of any
	// script in a password; false by default, true for PCI DSS 8.3.6.
	RequireLettersAndDigits bool `yaml:"requireLettersAndDigits"`
	// ChangeAtFirstUse makes every password that is not the user's own change, an admin's create
	// or new password and the bootstrap's, one the user must change before anything else; false by
	// default, true for PCI DSS 8.3.5.
	ChangeAtFirstUse bool `yaml:"changeAtFirstUse"`
}

// DefaultMinPasswordLength and MaxMinPasswordLength bound auth.passwords.minLength: 8 is the
// length a password always had, and 128 more than any rule asks.
const (
	DefaultMinPasswordLength = 8
	MaxMinPasswordLength     = 128
)

// MinLockoutDuration and MaxLockoutDuration bound auth.lockout.duration when it is not zero: a
// shorter lock hardly slows a guess, and a longer one is an outage that whoever knows a user name
// can cause. 30m is PCI DSS 8.3.4's.
const (
	MinLockoutDuration = 5 * time.Minute
	MaxLockoutDuration = 24 * time.Hour
)

// Kubernetes configures Kubernetes service-account tokens as a credential of /v2/token
// (docs/spec/rbac.md §9).
type Kubernetes struct {
	// Clusters are the clusters, each with its own issuer. Empty takes no token.
	Clusters []KubernetesCluster `yaml:"clusters"`
}

// KubernetesCluster is a cluster of auth.kubernetes.
type KubernetesCluster struct {
	// Name is the cluster's name, in the principal k8s:<name>/<namespace>/<service account>
	// (CheckIdentitySource).
	Name string `yaml:"name"`
	// Issuer is the service-account issuer, the exact iss of the cluster's tokens; https, http
	// only with server.insecureHTTP.
	Issuer string `yaml:"issuer"`
	// Audience is what a token's aud must contain; empty is server.externalURL without a
	// trailing slash (KubernetesCluster.AudienceOr).
	Audience string `yaml:"audience"`
	// CAFile is a PEM file of the CAs of the issuer's TLS certificate, read by serve at start;
	// empty uses the system's roots.
	CAFile string `yaml:"caFile"`
}

// AudienceOr returns the cluster's audience, or externalURL without a trailing slash when it has
// none.
func (k KubernetesCluster) AudienceOr(externalURL string) string {
	if k.Audience != "" {
		return k.Audience
	}
	return strings.TrimSuffix(externalURL, "/")
}

// ClientCertificates configures client certificates as a credential of /v2/token
// (docs/spec/rbac.md §9).
type ClientCertificates struct {
	// Bundles are the CAs, tried in their order: the first that verifies a certificate decides.
	// Empty reads no certificate.
	Bundles []CertBundle `yaml:"bundles"`
	// ForwardedHeader is the header in which the edge forwards the client certificate it
	// received, read only when the peer is in server.trustedProxies: XForwardedClientCert as
	// Envoy writes it, any other name a URL-escaped PEM or base64 DER. Empty reads none.
	ForwardedHeader string `yaml:"forwardedHeader"`
}

// CertBundle is a bundle of auth.clientCertificates: CAs, and which name of a certificate they
// verify is its principal.
type CertBundle struct {
	// Name is the bundle's name, in the principal cert:<name>/<CN or DNS name>
	// (CheckIdentitySource).
	Name string `yaml:"name"`
	// CAFile is a PEM file of CA certificates, read by serve at start.
	CAFile string `yaml:"caFile"`
	// Identity is CertIdentitySPIFFE (the default, also for ""), CertIdentityCN or
	// CertIdentityDNS.
	Identity string `yaml:"identity"`
	// TrustDomain is the SPIFFE trust domain of a spiffe bundle; empty for the others.
	TrustDomain string `yaml:"trustDomain"`
}

// The identities of a bundle of auth.clientCertificates (docs/spec/rbac.md §9).
const (
	// CertIdentitySPIFFE takes the one URI SAN of the leaf, a SPIFFE ID of the bundle's trust
	// domain.
	CertIdentitySPIFFE = "spiffe"
	// CertIdentityCN takes the leaf's subject CN.
	CertIdentityCN = "cn"
	// CertIdentityDNS takes the leaf's first DNS SAN.
	CertIdentityDNS = "dns"
)

// XForwardedClientCert is the header of Envoy and Istio, read as Envoy writes it when it is
// auth.clientCertificates.forwardedHeader.
const XForwardedClientCert = "X-Forwarded-Client-Cert"

// DeployTokens configures the deploy tokens, of a repo and over a mask (docs/spec/rbac.md §1).
type DeployTokens struct {
	// MaxTTL bounds the lifetime of a deploy token, through the API and on the command line: a
	// token created without an expiry expires at it, and one asked to expire later is refused. It
	// counts at the creation: a token created before keeps its expiry, or none. 0, the default,
	// bounds nothing, and a token created without an expiry then never expires. Must not be
	// negative.
	MaxTTL time.Duration `yaml:"maxTTL"`
}

// ServiceAccounts configures the service accounts: users of kind service, for systems, which
// authenticate with their personal access tokens only (docs/spec/rbac.md §1).
type ServiceAccounts struct {
	// MaxTokenTTL bounds the lifetime of a service account's personal access token, instead of
	// the year of a person's: a token created without an expiry expires at it, and one asked to
	// expire later is refused. DefaultServiceTokenTTL when the file leaves it out; 0 bounds
	// nothing, and a token created without an expiry then never expires. Must not be negative.
	MaxTokenTTL time.Duration `yaml:"maxTokenTTL"`
	// OnOwnerDisabled is what disabling a user owner does to its service accounts: OwnerFlag (the
	// default) nothing but the users API's ownerDisabled, OwnerDisable disables its enabled
	// service accounts with it. Enabling the owner again enables none of them.
	OnOwnerDisabled string `yaml:"onOwnerDisabled"`
}

// MinInactiveUsersAfter is the least auth.disableInactiveUsersAfter that is not zero: a day, so
// that a unit mistyped (90m for 90 days) does not disable everyone who stops for lunch.
const MinInactiveUsersAfter = 24 * time.Hour

// DefaultServiceTokenTTL is the default of auth.serviceAccounts.maxTokenTTL: 365 days.
const DefaultServiceTokenTTL = 365 * 24 * time.Hour

// The values of auth.serviceAccounts.onOwnerDisabled.
const (
	// OwnerFlag leaves the service accounts of a disabled owner enabled, marked ownerDisabled.
	OwnerFlag = "flag"
	// OwnerDisable disables the enabled service accounts of an owner when the owner is disabled.
	OwnerDisable = "disable"
)

// Login configures POST /api/v1/login (docs/spec/rbac.md §10).
type Login struct {
	// TokenLifetime is the lifetime of the personal access token a sign-in answers;
	// DefaultLoginTokenLifetime when the file leaves it out, at most MaxLoginTokenLifetime.
	TokenLifetime time.Duration `yaml:"tokenLifetime"`
	// IdleTimeout is how long the token of a sign-in may go unused before it is refused and
	// revoked (docs/spec/rbac.md §10, #1277); zero, the default, is off. Otherwise at least
	// MinLoginIdleTimeout and less than TokenLifetime: 15m for PCI DSS 8.2.8.
	IdleTimeout time.Duration `yaml:"idleTimeout"`
}

// Bounds of auth.login.tokenLifetime: a web UI's token is short-lived, and one for longer is a
// personal access token the person makes.
const (
	DefaultLoginTokenLifetime = 12 * time.Hour
	MaxLoginTokenLifetime     = 24 * time.Hour
)

// MinLoginIdleTimeout is the least auth.login.idleTimeout that is not off: the last use of a
// token is recorded to the minute, so a bound near that would refuse a token in use.
const MinLoginIdleTimeout = 5 * time.Minute

// OIDC configures the OIDC login (docs/spec/rbac.md §8): one IdP, whose relying party Lajstrom
// is, a confidential client with the redirect URI <server.externalURL>/-/oidc/callback.
type OIDC struct {
	// Issuer is the IdP's issuer, the exact iss of its tokens: https, http only with
	// server.insecureHTTP. Empty turns OIDC off.
	Issuer string `yaml:"issuer"`
	// ClientID is the client's id at the IdP.
	ClientID string `yaml:"clientID"`
	// ClientSecretFile is the path of a file that holds the client's secret, mounted from a
	// secret; env LAJSTROM_AUTH_OIDC_CLIENT_SECRET_FILE. serve reads it, never Load.
	ClientSecretFile string `yaml:"clientSecretFile"`
	// Scopes are the scopes asked for; openid is sent whatever this says. DefaultOIDCScopes when
	// the file leaves it out.
	Scopes []string `yaml:"scopes"`
	// UsernameClaim names the claim of the name of a user made at its first login;
	// DefaultOIDCUsernameClaim when the file leaves it out.
	UsernameClaim string `yaml:"usernameClaim"`
	// GroupsClaim names the claim of the groups; DefaultOIDCGroupsClaim when the file leaves it
	// out, and "" for no groups.
	GroupsClaim string `yaml:"groupsClaim"`
	// TokenLifetime is the lifetime of the personal access token a login mints; the groups of
	// the login count as long. DefaultOIDCTokenLifetime when the file leaves it out; at most a
	// year.
	TokenLifetime time.Duration `yaml:"tokenLifetime"`
	// MFA is what counts as a second factor of a web UI's sign-in (docs/spec/rbac.md §10,
	// #1276), for every step that needs one: the admin role under auth.admin.requireMFA, a CI
	// trust policy of the API that writes, and its approval.
	MFA OIDCMFA `yaml:"mfa"`
	// Refresh is asking the IdP again about each login (docs/spec/rbac.md §8, Asking the IdP
	// again, #1282).
	Refresh OIDCRefresh `yaml:"refresh"`
}

// OIDCRefresh is auth.oidc.refresh (#1282, ADR 0037).
type OIDCRefresh struct {
	// Interval is how often serve asks the IdP again about each login, with the login's refresh
	// token, sealed in the index; 0, the default, is off. Otherwise at least MinOIDCRefreshInterval
	// and less than auth.oidc.tokenLifetime: 15m for PCI DSS 8.2.5. It takes a master key, which
	// serve checks at its start.
	Interval time.Duration `yaml:"interval"`
}

// MinOIDCRefreshInterval is the least auth.oidc.refresh.interval that is not off.
const MinOIDCRefreshInterval = time.Minute

// OIDCMFA is auth.oidc.mfa: the values of the ID token's amr and acr taken as a second factor.
// With both empty, the default, a second factor is mfa in amr, or methods of two kinds of factor
// of RFC 8176; otherwise each list that is set must hold.
type OIDCMFA struct {
	// AMR are the values of amr taken: one of the sign-in's must be in the list ([mfa],
	// [hwk, swk]). Each at most MaxMFAAMRValue bytes, as a sign-in keeps no longer one.
	AMR []string `yaml:"amr"`
	// ACR are the values of acr taken: the sign-in's must be one of them. Each at most
	// MaxMFAACRValue bytes.
	ACR []string `yaml:"acr"`
}

// MaxMFAAMRValue and MaxMFAACRValue bound a value of auth.oidc.mfa.amr and auth.oidc.mfa.acr:
// those of the amr and the acr a sign-in keeps (docs/spec/rbac.md §10).
const (
	MaxMFAAMRValue = 64
	MaxMFAACRValue = 256
)

// Defaults of auth.oidc.
const (
	DefaultOIDCUsernameClaim = "preferred_username"
	DefaultOIDCGroupsClaim   = "groups"
	DefaultOIDCTokenLifetime = 24 * time.Hour
	// MaxOIDCTokenLifetime bounds auth.oidc.tokenLifetime: the bound of a personal access token.
	MaxOIDCTokenLifetime = 365 * 24 * time.Hour
)

// DefaultOIDCScopes is the default of auth.oidc.scopes.
func DefaultOIDCScopes() []string { return []string{"openid", "profile", "email", "groups"} }

// Bootstrap configures the bootstrap token: while no enabled user has an admin binding, serve
// makes the operator's token valid on every replica, which lajstrom admin bootstrap exchanges
// once for the first admin. Once an admin exists, the token is dead.
type Bootstrap struct {
	// TokenFile is the path of a file that holds the token, 32 to 256 bytes that the operator
	// made (openssl rand -hex 32), mounted from a Kubernetes Secret or a Compose secret; env
	// LAJSTROM_BOOTSTRAP_TOKEN_FILE. serve reads it at start while no admin exists, never Load;
	// once one exists, serve warns while the file exists.
	// Empty, or a file that does not exist: there is no token, and serve warns how to make the
	// first admin. serve never makes a token and never logs one.
	TokenFile string `yaml:"tokenFile"`
	// TTL is how long a token is valid once serve made it valid; DefaultBootstrapTTL when the
	// file leaves it out. Must be positive.
	TTL time.Duration `yaml:"ttl"`
}

// DefaultBootstrapTTL is the default of auth.bootstrap.ttl: a day to exchange the token.
const DefaultBootstrapTTL = 24 * time.Hour

// Keys configures signing keys (issue #41, internal/keys): the apt keys of the repos and the
// key that signs the bearer tokens of /v2 (issue #26, ADR 0010).
type Keys struct {
	// MasterKeyEnv names the environment variable that holds the master key, which encrypts
	// signing keys at rest: 64 hexadecimal characters (32 bytes). It has two readers: the apt
	// signing keys and the bearer-token signing key. The value is read by serve and admin key
	// (keys.LoadMaster), never by Load, so it is not part of Config. Empty, or a variable that
	// is not set while the index holds no apt signing key: apt signing is off, and bearer
	// tokens are signed with an ephemeral key.
	MasterKeyEnv string `yaml:"masterKeyEnv"`
	// MasterKeyFile is the path of a file that holds the master key, in the encoding of the
	// variable, for a secret mounted as a file (a Compose secret, a Kubernetes Secret volume);
	// env LAJSTROM_MASTER_KEY_FILE. Like the variable, it is read by serve and admin key, never
	// by Load. Setting it while the variable of MasterKeyEnv is set is a configuration error.
	MasterKeyFile string `yaml:"masterKeyFile"`
	// MasterKeyDir is the path of a directory of master keys, one per file in the encoding of the
	// variable, for a Kubernetes Secret or a Secrets Store CSI volume mounted whole (#1288): its
	// regular files and the symbolic links to one, but those whose name starts with a dot (..data
	// and the volume's timestamped directory). Its keys join the one of MasterKeyEnv or
	// MasterKeyFile, at most 8 in all; the index names the one that seals. Read at each start of
	// serve and of the commands that read the master keys, never by Load; no environment variable.
	MasterKeyDir string `yaml:"masterKeyDir"`
	// MasterKeyKMS are master keys that are data keys of a KMS (#1388, ADR 0036): 32 bytes that
	// lajstrom admin key wrap made and the index keeps wrapped by a symmetric key of AWS KMS or
	// GCP Cloud KMS, each named by its id and that KMS key, as the command printed them. At each
	// start a process has the KMS unwrap the row of each, and holds a key only when the KMS's
	// answer has its id. Its keys join those of the other sources, at most 8 in all.
	MasterKeyKMS []MasterKeyKMS `yaml:"masterKeyKMS"`
	// Algorithm is the algorithm of the repo keys made from now on: ed25519 (apt 2.0 and later)
	// or rsa4096 (older apt). Keys made before keep theirs.
	Algorithm string `yaml:"algorithm"`
	// RetireGrace is how long a retired key stays in a repo's key.asc and keeps signing beside
	// the new one, after a rotation; DefaultKeysRetireGrace when the file leaves it out. Zero
	// drops a retired key at once (a compromised key). Must not be negative.
	RetireGrace time.Duration `yaml:"retireGrace"`
	// TokenAlgorithm is the algorithm of the bearer-token signing keys made from now on: ES256
	// (ECDSA P-256) or EdDSA (Ed25519). A key made before keeps its own; a rotation changes it.
	TokenAlgorithm string `yaml:"tokenAlgorithm"`
	// KMS is the key URI (ParseKMSKey) of a key in AWS KMS or GCP Cloud KMS that becomes the
	// signing key of the repos whose key is made from now on, instead of a key Lajstrom makes
	// (ADR 0020). Empty: Lajstrom makes them. Keys made before keep theirs.
	KMS string `yaml:"kms"`
}

// MasterKeyKMS is an entry of keys.masterKeyKMS: a data key of the master key by its id, 16
// lowercase hexadecimal digits, and the key URI of the symmetric KMS key that wraps it
// (ParseMasterKMSKey).
type MasterKeyKMS struct {
	ID  string `yaml:"id"`
	KMS string `yaml:"kms"`
}

// The algorithms of keys.algorithm.
const (
	KeysAlgorithmEd25519 = "ed25519"
	KeysAlgorithmRSA4096 = "rsa4096"
)

// The algorithms of keys.tokenAlgorithm.
const (
	KeysTokenES256 = "ES256"
	KeysTokenEdDSA = "EdDSA"
)

// Repo declares a repo to create at startup (the config bootstrap of issue #14).
type Repo struct {
	// Name is the repo name, unique within its format.
	Name string `yaml:"name"`
	// Format is the plugin name (raw, pypi, apt, maven, npm), or oci, which has none.
	Format string `yaml:"format"`
	// Registry is the name of the registry that stores the repo's artifacts; a group has none.
	Registry string `yaml:"registry"`
	// Kind is hosted (empty means hosted), proxy or group (docs/spec/proxy-and-group.md §1).
	Kind string `yaml:"kind"`
	// AnonymousRead makes the repo readable without credentials, when auth.anonymousRead allows it.
	AnonymousRead bool `yaml:"anonymousRead"`
	// Policy is the repo's policy as the management API takes it (docs/api.md, the policy
	// keys), checked when the bootstrap creates the repo; nil means none.
	Policy map[string]any `yaml:"policy"`
	// Upstream is a proxy repo's upstream settings as the management API takes them
	// (docs/spec/proxy-and-group.md §2.2): name, one of upstreams[].name of the repo's
	// format, and the TTLs, offline, allow and deny, which the bootstrap checks. Required on a
	// proxy, refused on another kind.
	Upstream map[string]any `yaml:"upstream"`
	// Group is a group's settings as the management API takes them (docs/spec/proxy-and-group.md
	// §2.3): members, the names of 1 to 16 repos of the group's format in order, and merge, which
	// the bootstrap checks with the members' kinds. Required on a group, refused on another kind.
	Group map[string]any `yaml:"group"`
}

// The kinds of repos[].kind (docs/spec/proxy-and-group.md §1).
const (
	KindHosted = "hosted"
	KindProxy  = "proxy"
	KindGroup  = "group"
)

// Defaults that Load applies before reading the file.
const (
	DefaultShutdownTimeout  = 30 * time.Second
	DefaultShutdownDelay    = 5 * time.Second
	DefaultMaxManifestSize  = 4 << 20          // the least the distribution spec asks a registry to take
	DefaultMaxCreatedAhead  = 5 * time.Minute  // a client's clock a few minutes off
	DefaultMaxCreatedBehind = time.Hour        // oras writes the time before it uploads the layers
	DefaultMetricsListen    = "127.0.0.1:9464" // the port of the OpenTelemetry Prometheus exporter
	DefaultStallTimeout     = time.Minute
	// DefaultMaxConcurrentUploads bounds the spooled uploads of a replica, and so its $TMPDIR,
	// out of the box (U-6 of the threat model, #246).
	DefaultMaxConcurrentUploads = 32
	DefaultLogLevel             = "info"
	DefaultLogFormat            = "text"
	DefaultDatabaseDriver       = "sqlite"
	DefaultDatabaseDSN          = "file:lajstrom.db" // sqlite's only: Load leaves a postgres DSN empty
	DefaultRegistryType         = "generic"
	DefaultRegistryTimeout      = 30 * time.Second
	DefaultRegistryRetries      = 3
	DefaultIngestClaimTTL       = 10 * time.Minute
	DefaultReconcileInterval    = time.Hour
	DefaultReconcileGraceAge    = time.Hour
	DefaultKeysAlgorithm        = KeysAlgorithmEd25519
	DefaultKeysRetireGrace      = 720 * time.Hour
	DefaultKeysTokenAlgorithm   = KeysTokenES256
	DefaultWebhookTimeout       = 10 * time.Second
	MaxWebhookTimeout           = time.Minute // below the 2 minutes after which a delivery's claim is stale
	DefaultWebhookMaxAttempts   = 8
	DefaultWebhookRetention     = 168 * time.Hour
	DefaultWebhookWorkers       = 4
)

// The defaults of server.uploadSessions (#246): a principal's live sessions of one repo, about 50
// CI runners of one credential that send five blobs each at once, and of all its repos.
const (
	DefaultUploadSessionsPerRepo      = 256
	DefaultUploadSessionsPerPrincipal = 1024
)

// DefaultIngestVisibilityTimeout is ingest.visibilityTimeout by default: it covers the lags
// reported of ECR and GHCR.
const DefaultIngestVisibilityTimeout = 30 * time.Second

// The defaults of upstreams[] that Load applies to the keys an entry leaves out
// (docs/spec/proxy-and-group.md §2.1).
const (
	DefaultUpstreamTimeout         = 30 * time.Second
	DefaultUpstreamRetries         = 2
	DefaultUpstreamMaxMetadataSize = 64 << 20
	// DefaultUpstreamRevalidateTimeout is a sixth of the 30 s that containerd waits for the
	// headers of a manifest (#888): an expired tag is answered from its row well within that,
	// and it covers a cold TLS handshake and a token round trip to Docker Hub on a link of
	// 500 ms round trips.
	DefaultUpstreamRevalidateTimeout = 5 * time.Second
)

// Default returns the configuration before the file is read. server.listen has no default.
func Default() *Config {
	return &Config{
		Server: Server{ShutdownTimeout: DefaultShutdownTimeout, ShutdownDelay: DefaultShutdownDelay, MaxManifestSize: DefaultMaxManifestSize, MetricsListen: DefaultMetricsListen,
			StallTimeout: DefaultStallTimeout, MaxConcurrentUploads: DefaultMaxConcurrentUploads,
			MaxCreatedAhead: DefaultMaxCreatedAhead, MaxCreatedBehind: DefaultMaxCreatedBehind,
			UploadSessions: UploadSessions{PerRepo: DefaultUploadSessionsPerRepo, PerPrincipal: DefaultUploadSessionsPerPrincipal}},
		Log:       Log{Level: DefaultLogLevel, Format: DefaultLogFormat},
		Audit:     Audit{Log: true},
		Database:  Database{Driver: DefaultDatabaseDriver},
		Ingest:    Ingest{ClaimTTL: DefaultIngestClaimTTL, VisibilityTimeout: DefaultIngestVisibilityTimeout},
		Reconcile: Reconcile{Interval: DefaultReconcileInterval, GraceAge: DefaultReconcileGraceAge},
		Auth: Auth{LocalPasswords: true, Approval: ApprovalNone, Bootstrap: Bootstrap{TTL: DefaultBootstrapTTL}, OIDC: OIDC{Scopes: DefaultOIDCScopes(),
			UsernameClaim: DefaultOIDCUsernameClaim, GroupsClaim: DefaultOIDCGroupsClaim, TokenLifetime: DefaultOIDCTokenLifetime},
			Passwords:       Passwords{MinLength: DefaultMinPasswordLength},
			ServiceAccounts: ServiceAccounts{MaxTokenTTL: DefaultServiceTokenTTL, OnOwnerDisabled: OwnerFlag},
			Login:           Login{TokenLifetime: DefaultLoginTokenLifetime},
			CI:              CI{TokenLifetime: DefaultCITokenLifetime, APIWriteApproval: CIApprovalSecondAdmin}},
		Keys:        Keys{Algorithm: DefaultKeysAlgorithm, RetireGrace: DefaultKeysRetireGrace, TokenAlgorithm: DefaultKeysTokenAlgorithm},
		Attachments: Attachments{Keyless: AttachmentKeyless{SignedCertificateTimestamps: DefaultSignedCertificateTimestamps}},
		Webhooks: Webhooks{Timeout: DefaultWebhookTimeout, MaxAttempts: DefaultWebhookMaxAttempts, Retention: DefaultWebhookRetention,
			Workers: DefaultWebhookWorkers},
	}
}
