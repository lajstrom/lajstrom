package format

import (
	"context"
	"io"
	"net/http"
	"time"

	"github.com/lajstrom/lajstrom/internal/index"
)

// Proxier is implemented by a plugin whose format has proxy repos (ADR 0013,
// docs/spec/proxy-and-group.md §10): a format has the kind proxy when its plugin implements it,
// and creating a proxy repo of another format is refused. The core, internal/proxy, does
// everything else: the allow and deny lists, proxy_meta and its TTLs, the fetch claims, the
// upstream client, the stream into the registry and the checksum, the ingest call, the statuses.
//
// One kind names a document throughout: the proxy_meta row, the upstream request, the parse,
// the rendered document and its index_cache row, whose scope in a proxy repo is Key(name).
type Proxier interface {
	// Key returns name as proxy_meta, index_cache and the allow and deny patterns see it: npm
	// the name, pypi the PEP 503 name, maven groupId:artifactId. A name the format does not
	// allow gives an error wrapping ErrInvalid.
	Key(name string) (string, error)

	// MetadataRequest returns the upstream request for the document of kind of name.
	MetadataRequest(name, kind string) (UpstreamRequest, error)

	// ParseMetadata reads a document of kind of name as the upstream sent it, or as an earlier
	// parse kept it (UpstreamIndex.Keep, which must parse to the same Entries). A body it cannot
	// read gives an error wrapping ErrInvalid.
	ParseMetadata(name, kind string, body []byte) (*UpstreamIndex, error)

	// FileRequest maps a path below /<format>/<repo>/ to the artifact and the file it names. A
	// path that names no file of the format gives an error wrapping index.ErrNotFound.
	FileRequest(path string) (ArtifactRef, error)

	// RenderProxy renders the document of kind of name for a proxy repo (§7) from kept, what
	// proxy_meta holds of the upstream's document (nil without a row: the repo's versions
	// alone, as a hosted repo's document), and the versions of the name that st has in repo,
	// whose bytes (checksums, size) win over kept's. Every link to a file starts with base,
	// <server.externalURL>/<format>/<repo>/, or is relative to the document, as a hosted repo's
	// (pypi), so that a client never gets an upstream URL. The Document's Kind is kind.
	RenderProxy(ctx context.Context, repo index.Repo, name, kind string, kept []byte, st index.Reader, base string) (Document, error)
}

// UpstreamRequest is a request for a document to an upstream.
type UpstreamRequest struct {
	// Path is relative to upstreams[].url, escaped, with its query when it has one: "left-pad",
	// "@acme%2fwidgets".
	Path string
	// Accept is the Accept header; "" for none.
	Accept string
}

// UpstreamIndex is what ParseMetadata reads in an upstream's document.
type UpstreamIndex struct {
	// Keep is what proxy_meta keeps: the body, or a form the plugin trimmed.
	Keep []byte
	// ContentType is the media type of Keep.
	ContentType string
	// Entries has one element per artifact the document lists.
	Entries []UpstreamEntry
}

// UpstreamEntry is one artifact an upstream's document lists: a version, and its variant when
// the format has one.
type UpstreamEntry struct {
	Version string
	Variant string
	// Files are what one fetch downloads (npm: the tarball), in the order Build takes them.
	Files []UpstreamFile
	// Params are the Upload.Params that Build needs for the artifact, as a client's upload
	// carries them; nil when it needs none.
	Params map[string]string
	// Published is the upstream's publish time of the version; zero when it gives none (ADR
	// 0008, quarantine), or gives it in the header of another document (Dater).
	Published time.Time
}

// UpstreamFile is one file of an UpstreamEntry.
type UpstreamFile struct {
	// Name is the file's name: UploadedFile.Name for Build, and the name of its files row.
	Name string
	// URL is where the upstream serves it: absolute, or relative to upstreams[].url.
	URL string
	// Checksums are the upstream's checksums by algorithm, sha512, sha256 and sha1, as lowercase
	// hex. The strongest one is verified before the ingest; a file without one is refused, but
	// an Unchecked one.
	Checksums map[string]string
	// Unchecked is a file without Checksums that the format takes unchecked (Unlisted; go, whose
	// protocol has no checksum of a zip): it is fetched as any other, bounded, and its Origin has
	// no Checksum.
	Unchecked bool
}

// ArtifactRef is the artifact and the file a request path names (FileRequest).
type ArtifactRef struct {
	// Name is the package name as the format spells it.
	Name string
	// Version and Variant ("" when the format has none) name the artifact.
	Version string
	Variant string
	// File is the file's name: UpstreamFile.Name and the name of its files row.
	File string
	// Kind is the document kind whose Entries list the artifact.
	Kind string
}

// Grouper is implemented by a plugin whose format has group repos (ADR 0013,
// docs/spec/proxy-and-group.md §8): a format has the kind group when its plugin implements it,
// or IndexGrouper. It is a Proxier: the core reads a group's members with Key, FileRequest and the documents of
// Proxy.Document.
type Grouper interface {
	Proxier

	// MergeGroup merges the documents of kind of name of the members of group that take part
	// (§8.1, §8.2), in member order, into the group's document (§8.3): the union of their
	// versions, the first member's entry of a version that several have, the format's own
	// fields by the format's rules (npm: docs/spec/http-routing.md, npm, Group). Every link to a
	// file starts with base, <server.externalURL>/<format>/<group>/, or is relative to the
	// document (pypi); a member's links are under its own base, or relative. docs has at least
	// one element. The Document's Kind is kind.
	MergeGroup(ctx context.Context, group index.Repo, name, kind string, docs []MemberDocument, base string) (Document, error)
}

// Unlisted is implemented by a plugin with files that the format takes unchecked when the
// upstream has no document that lists them (docs/spec/proxy-and-group.md §5, steps 5 and 8):
// maven's signatures whose upstream publishes no .sha1 (ADR 0013, Amendment).
type Unlisted interface {
	Proxier

	// UnlistedEntry returns the entry of the file that ref names, its one file Unchecked and
	// without Checksums, when the upstream does not have the document of ref.Kind; false for a
	// file the format does not take so, which is then the 404 of a file no document lists.
	UnlistedEntry(ref ArtifactRef) (UpstreamEntry, bool)
}

// HostedDocumenter is implemented by a Grouper whose hosted repos answer documents that
// index_cache does not keep (docs/spec/proxy-and-group.md §8.3; go: the .info and the .mod of a
// version, each one row of the index): a group reads those of its hosted member here.
type HostedDocumenter interface {
	Grouper

	// HostedDocument returns the document of kind of name of the hosted repo, read from st, with
	// its SHA256 and RenderedAt; index.ErrNotFound when the repo does not have it. ok is false for
	// a kind that the repo keeps in index_cache, which CachedDocument answers.
	HostedDocument(ctx context.Context, repo index.Repo, name, kind string, st index.Reader) (doc *index.Cache, ok bool, err error)
}

// HostedScoper is implemented by a Grouper whose hosted repos render the document of a name
// under another index_cache scope than its key (docs/spec/proxy-and-group.md §8.3): a group reads
// its hosted member's document at HostedScope(Key(name)). Without it, the scope is the key.
type HostedScoper interface {
	Grouper

	// HostedScope returns the index_cache scope of a hosted repo's document of the name whose key
	// is key: pypi simple/<project>.
	HostedScope(key string) IndexScope
}

// Adopter is implemented by a plugin whose proxy repos may become hosted repos (docs/spec/
// proxy-and-group.md §2.6, #441): a proxy's dist-tags and deprecations are its upstream's
// documents in proxy_meta, a hosted repo's are its journal, so the conversion turns what the
// proxy kept of each package into journal ops (Publisher.Journal). A format whose plugin lacks
// it has proxies that stay proxies.
type Adopter interface {
	Proxier

	// AdoptKind is the kind of the kept document AdoptOps reads: npm the full packument.
	AdoptKind() string

	// AdoptOps returns the journal ops that give a hosted repo, which holds the versions held of
	// name, the pointers and the deprecations of kept, the proxy's document of AdoptKind as
	// ParseMetadata kept it (npm: a dist-tag add per dist-tag whose version is held, a deprecate
	// per held version with a message). What it leaves out, a pointer to a version not held or
	// one the journal refuses, is described in skipped. A body it cannot read gives an error
	// wrapping ErrInvalid.
	AdoptOps(name string, kept []byte, held []string) (ops []JournalOp, skipped []string, err error)
}

// Trimmer is a Proxier whose kept documents can lose versions (docs/spec/policy.md §6.1,
// docs/spec/proxy-and-group.md §10): the proxy core leaves out of a proxy's document the versions
// the policy refuses before RenderProxy reads it. A format whose plugin lacks it renders its
// upstream's versions whatever the policy says, and their files are refused when asked for.
type Trimmer interface {
	Proxier
	// Trim returns kept, the document of kind of name as ParseMetadata kept it, without the
	// versions for which drop is true; kept as it is when it drops none. A document that is one
	// version alone (go: @latest) gives an error wrapping ErrForbidden when drop is true for it,
	// and the core answers the policy's refusal of that version, 403 with the reason.
	Trim(name, kind string, kept []byte, drop func(version, variant string) bool) ([]byte, error)
}

// Dater is implemented by a plugin whose upstream does not date the versions in the document that
// lists them, and says when it first had one in the Last-Modified of a document of that version
// (docs/spec/policy.md §4; go: the .mod). The core takes that time as UpstreamEntry.Published of an
// entry of the document, and in a repo with a quarantine it asks for the document of each version
// that a list names, before it renders the list.
type Dater interface {
	Proxier

	// DateKind returns the kind of the document whose Last-Modified dates the version.
	DateKind(version, variant string) string
}

// Unchanging is implemented by a plugin with documents that an upstream never changes once it has
// them (docs/spec/proxy-and-group.md §4.1; go: the .info and the .mod of a version). The core asks
// for one again after a year, or when the upstream's file of it is gone, and not after
// metadataTTL.
type Unchanging interface {
	Proxier

	// Unchanged reports whether the documents of kind are such.
	Unchanged(kind string) bool
}

// Prefetcher is implemented by a plugin whose proxy repos take a prefetch (docs/spec/
// proxy-and-group.md §5.1, #441): the core fetches the entries of a list of names before a
// client asks for them, as a miss would. A format whose plugin lacks it has no prefetch.
type Prefetcher interface {
	Proxier

	// PrefetchKinds are the kinds of the documents a prefetch reads, at least one: the first
	// lists the entries it fetches (npm: the full packument); the others it reads so that an
	// offline proxy keeps them (npm: the abbreviated packument, which npm install asks for).
	PrefetchKinds() []string

	// Pointed returns the versions that the pointers of a document of kind of name name, read
	// from kept as ParseMetadata kept it (npm: the targets of its dist-tags). A prefetch without
	// allVersions takes their entries. A body it cannot read gives an error wrapping ErrInvalid.
	Pointed(name, kind string, kept []byte) ([]string, error)
}

// IndexGrouper is implemented by a plugin whose group repos have documents of their own,
// rendered from the versions of their members as a hosted repo's are from its own
// (docs/spec/proxy-and-group.md §8.6, #68; apt, whose suite is one render that one Release lists
// and a key signs): a format has the kind group when its plugin implements Grouper or
// IndexGrouper. The group's members are hosted repos, any number of them; its handlers serve it
// as a hosted repo, its documents through CachedDocument, and the core (Proxy) does not serve it.
type IndexGrouper interface {
	// RenderGroupIndex renders every document of scope of group, as RenderIndex renders a hosted
	// repo's, from the versions of members, the group's members in order, read through st; of
	// the entries that several members have, the format's rules say which the documents list
	// (apt: docs/spec/http-routing.md, apt, Group). index.ErrNotFound when no member has the
	// scope.
	RenderGroupIndex(ctx context.Context, group index.Repo, members []index.Repo, scope IndexScope, st index.Reader) ([]Document, error)
}

// MemberDocument is the document of one member of a group, as the member serves it.
type MemberDocument struct {
	// Repo is the member; its Kind tells the hosted member from a proxy.
	Repo index.Repo
	// Content is the member's document of the kind, its links under the member's own base.
	Content []byte
}

// Proxy is the core of proxy and group repos as the plugins' handlers see it; *proxy.Core
// implements it (docs/spec/proxy-and-group.md §4 to §9.2). Document and File take a repo of kind
// proxy, or of kind group of a format whose plugin is a Grouper, and Forward and Denies a repo
// of kind proxy; another kind gives an error wrapping ErrUnsupported. Their errors wrap the sentinels
// that StatusOf answers with the statuses of §6.
type Proxy interface {
	// Document returns the document of kind of name. Of a proxy: after the allow and deny lists
	// (§3), the index_cache row of (repo, Key(name), kind) while the proxy_meta row of
	// (Key(name), kind) is fresh; otherwise the upstream is asked (§4.2), the row written and the
	// index_cache rows of scope Key(name) invalidated in one transaction, and the document
	// rendered (Proxier.RenderProxy) and stored. Without a row it is rendered and not stored.
	//
	// Of a group (§8): the documents of the members that take part, merged on every call
	// (Grouper.MergeGroup) and stored nowhere. The hosted member's is its index_cache row of
	// scope Key(name), or HostedScoper.HostedScope of it, and kind (CachedDocument), a proxy
	// member's what Document answers for it with WithVia(ctx, group). A proxy member is hidden
	// while the hosted member has a package of the package path of name that matches no
	// group.merge pattern; one whose lists refuse the name or that answers 404 does not have it;
	// one that fails otherwise does not take part (§8.1). The Cache has the group's RepoID, Scope Key(name), SHA256 the group's ETag (§8.5),
	// RenderedAt the newest member document's, and no ID. When no member has the name: the
	// first failure of a proxy member, else index.ErrNotFound.
	Document(ctx context.Context, repo index.Repo, name, kind string) (*index.Cache, error)

	// File returns the file that path names (Proxier.FileRequest). Of a proxy: held, or fetched
	// from the upstream and ingested on a miss (§5) by the principal of ctx (auth.PrincipalFrom).
	// Of a group: the first member taking part, as for Document, that holds the file, or, for a
	// proxy member, File on it with WithVia(ctx, group); index.ErrNotFound when the hosted member
	// has the name and not the version. The FileMatch's Package.RepoID is the repo that holds the
	// file: the handler serves it from that repo (index.Reader.GetRepoByID), as a hosted file is
	// served (ServeBlob).
	File(ctx context.Context, repo index.Repo, path string) (*index.FileMatch, error)

	// Forward sends req to the repo's upstream and returns the answer, which nothing keeps: a
	// request of the format's protocol that only the upstream can answer (npm audit). It is the
	// core's own request through the upstream client (§9.2): the upstream's credentials on its
	// origin only, no header of the client's, the timeouts and retries of upstreams[] (the body
	// is sent again), at most 5 redirects, never from https to http, public addresses off the
	// upstream's host.
	//
	// Body is read whole before the first byte goes out, at most 16 MiB: a larger one wraps
	// *http.MaxBytesError (413) and nothing is sent; an error of Body is returned wrapped. A 2xx
	// is returned with StatusCode, Header (the upstream's: the handler copies what its protocol
	// needs, never Set-Cookie) and Body, which the caller closes: it streams, and a read past
	// the upstream's maxMetadataSize fails wrapping ErrBadGateway, a stall of its timeout
	// ErrGatewayTimeout. Otherwise nothing of the upstream's body is read: an offline repo
	// (§4.4) sends nothing and wraps index.ErrNotFound, as do the upstream's 404 and 410; its
	// 400, 413, 415 and 422 wrap ErrInvalid, the client's body refused; its 429 is an
	// *UnavailableError; a timeout wraps ErrGatewayTimeout, anything else ErrBadGateway (§6).
	// Nothing is cached and no audit row is written.
	//
	// Of a group, the request goes to its proxy members in order, until one does not answer
	// ErrNotFound or ErrForbidden, and to none when the hosted member hides req.Name (§8.2).
	Forward(ctx context.Context, repo index.Repo, req ForwardRequest) (*http.Response, error)

	// Denies reports whether the deny list of the proxy repo refuses name (§3), matched on
	// Key(name), or on name as it is when the format does not allow it, and the pattern that
	// does. A name it refuses never leaves the server: the handler leaves it out of what it
	// sends with Forward (npm audit, docs/spec/http-routing.md). allow does not count here.
	Denies(repo index.Repo, name string) (pattern string, denied bool, err error)
}

// ForwardRequest is what Proxy.Forward sends to an upstream: each part is chosen by the plugin,
// and nothing is copied from the client's request.
type ForwardRequest struct {
	// Name is the package that the request names, if one: a name that the deny list refuses is
	// ErrForbidden, and nothing is sent (§3).
	Name string
	// SumDB is the name of a checksum database of go, whose URL Path is then relative to. An
	// upstream with a database of its own (config.Upstream.ChecksumDB) answers for that one alone,
	// and any other is index.ErrNotFound; without one, the request goes to sumdb/<SumDB>/<Path> of
	// the upstream. Path "supported" asks whether the database is served, and an upstream with a
	// database of its own is not asked.
	SumDB string
	// Method is the request's method, POST; "" means GET.
	Method string
	// Path is relative to upstreams[].url, escaped, with its query when it has one:
	// "-/npm/v1/security/advisories/bulk". One that resolves outside that URL is an error.
	Path string
	// ContentType is the media type of Body; "" for none.
	ContentType string
	// Accept is the Accept header; "" for none.
	Accept string
	// Body is the request's body, nil for none. It is sent without Content-Encoding: a plugin
	// decodes a gzipped body.
	Body io.Reader
}
