package gomod

import (
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"

	"golang.org/x/mod/module"

	"github.com/lajstrom/lajstrom/internal/format"
	"github.com/lajstrom/lajstrom/internal/index"
)

// The checksum database through a proxy repo (docs/spec/http-routing.md, go, Checksum database;
// https://go.dev/ref/mod#checksum-database): the go command asks a GOPROXY for
// sumdb/<database>/supported and, when that is a 200, for everything of the database, and no longer
// the database itself. The database signs what it answers and the go command checks that, so the
// answers are passed on as they are, and none is kept.

// sumDBRequest is a request for a checksum database: the database's name, the path below its URL,
// escaped, and the module that a lookup names, "" for another request.
type sumDBRequest struct {
	db, path, module string
}

// maxSumDB bounds an answer of a checksum database, which is read whole before it is sent: a
// lookup is some lines, and a tile at most 256 hashes or records.
const maxSumDB = 1 << 20

var (
	// sumDBName is the name of a checksum database: a host, with a port and a path or not.
	sumDBName = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?(:[0-9]{1,5})?(/[A-Za-z0-9_-][A-Za-z0-9._-]*)*$`)
	// sumDBTile is the path of a tile: its height, its level or "data", its number in groups of
	// three digits, and the width of a partial one.
	sumDBTile = regexp.MustCompile(`^tile/[0-9]{1,2}/(data|[0-9]{1,2})/(x[0-9]{3}/)*[0-9]{3}(\.p/[0-9]{1,3})?$`)
)

// parseSumDB reads a path below /go/<repo>/ that is one of a checksum database; ok is false for
// any other, of which none is a module's: the first element of a module path has a dot. Nothing
// else than these requests goes to a database.
func parseSumDB(path string) (q sumDBRequest, ok bool) {
	rest, ok := strings.CutPrefix(path, "sumdb/")
	if !ok {
		return q, false
	}
	if db, m, ok := strings.Cut(rest, "/lookup/"); ok {
		q.db = db
		if q.module, q.path, ok = parseLookup(m); !ok {
			return sumDBRequest{}, false
		}
	} else if i := strings.Index(rest, "/tile/"); i >= 0 && sumDBTile.MatchString(rest[i+1:]) {
		q.db, q.path = rest[:i], rest[i+1:]
	} else if i := strings.LastIndexByte(rest, '/'); i >= 0 && (rest[i+1:] == "supported" || rest[i+1:] == "latest") {
		q.db, q.path = rest[:i], rest[i+1:]
	}
	return q, sumDBName.MatchString(q.db)
}

// parseLookup reads <module>@<version> of a lookup, each with its capitals escaped, and returns
// the module and the path of the lookup.
func parseLookup(s string) (mod, path string, ok bool) {
	i := strings.LastIndexByte(s, '@')
	if i < 0 {
		return "", "", false
	}
	mod, err := module.UnescapePath(s[:i])
	if err != nil {
		return "", "", false
	}
	version, err := module.UnescapeVersion(s[i+1:])
	if err != nil || CheckVersion(mod, version) != nil {
		return "", "", false
	}
	return mod, escapeURL("lookup/" + s), true
}

// sumDB answers a request for a checksum database with the answer of the upstream's (format.Proxy,
// Forward). A hosted repo has none, 404, and the go command goes on to the next GOPROXY or to the
// database itself. A module that the deny list refuses, or that the hosted member of a group
// holds, is not asked for: its name stays on the server.
func (h *handlers) sumDB(w http.ResponseWriter, r *http.Request, repo index.Repo, q sumDBRequest) {
	if !proxied(repo) {
		h.fail(w, r, fmt.Errorf("%w: go/%s is a hosted repo and has no checksum database", index.ErrNotFound, repo.Name))
		return
	}
	core, err := h.proxyCore(repo)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	resp, err := core.Forward(r.Context(), repo, format.ForwardRequest{SumDB: q.db, Path: q.path, Name: q.module})
	if err != nil {
		if q.module != "" {
			err = fmt.Errorf("%w (a private module belongs in GONOSUMDB)", err)
		}
		h.fail(w, r, err)
		return
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxSumDB+1))
	if err == nil && len(body) > maxSumDB {
		err = fmt.Errorf("%w: an answer of the checksum database %s above %d bytes", format.ErrBadGateway, q.db, maxSumDB)
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	w.Header().Set("Content-Type", contentTypeText)
	if strings.HasPrefix(q.path, "tile/") {
		w.Header().Set("Content-Type", "application/octet-stream")
	}
	_, _ = w.Write(body) // fails when the client has left
}
