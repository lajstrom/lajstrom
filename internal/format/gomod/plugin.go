package gomod

import (
	"fmt"

	"golang.org/x/mod/semver"

	"github.com/lajstrom/lajstrom/internal/format"
	"github.com/lajstrom/lajstrom/internal/index"
	"github.com/lajstrom/lajstrom/internal/oci/profile"
)

const (
	// Name is the plugin name: the repo format, the first URL segment and lajstrom.format.
	Name = "go"
	// Type is the artifact type of the manifests.
	Type = "go"
	// ParamName is the module path of a publish, from its URL.
	ParamName = "name"
	// ParamVersion is the version of a publish, from its URL.
	ParamVersion = "version"
	// ParamUploadedBy is the principal of a publish, for lajstrom.uploaded-by.
	ParamUploadedBy = "uploaded-by"
)

// Plugin is the go format plugin. It has no state: its routes get their services through
// format.Deps.
type Plugin struct{}

var (
	_ format.Streamer        = Plugin{}
	_ format.VersionComparer = Plugin{}
	_ format.LatestPicker    = Plugin{}
	_ format.Locator         = Plugin{}
)

func init() { format.Register(Plugin{}) }

// Name returns "go".
func (Plugin) Name() string { return Name }

// ArtifactType returns application/vnd.lajstrom.go.v1.
func (Plugin) ArtifactType() string { return profile.ArtifactType(Type) }

// EscapeName returns the package path of the module path name (docs/spec/manifest-profile.md
// §4.1): github.com/acme/lib as it is, github.com/Azure/go-autorest → github.com/azure_u1/go-autorest.
// A name that is no module path wraps format.ErrInvalid.
func (Plugin) EscapeName(name string) (string, error) {
	if err := CheckPath(name); err != nil {
		return "", err
	}
	return packagePath(name), nil
}

// CompareVersions implements format.VersionComparer: the order of the go command, SemVer
// precedence.
func (Plugin) CompareVersions(a, b string) (int, error) {
	for _, v := range []string{a, b} {
		if !semver.IsValid(v) {
			return 0, fmt.Errorf("%w: %q is not a version of a Go module", format.ErrInvalid, v)
		}
	}
	return semver.Compare(a, b), nil
}

// LatestVersion implements format.LatestPicker: the version go get <module>@latest takes. A
// retraction, which the go command reads in the newest go.mod, does not count here.
func (Plugin) LatestVersion(versions []string, _ []index.JournalState) string {
	return latest(versions)
}

// DownloadPrefix implements format.Locator: the path of the version's zip.
func (Plugin) DownloadPrefix(repo index.Repo, name, version string) (string, bool) {
	if CheckVersion(name, version) != nil {
		return "", false
	}
	return "/" + Name + "/" + repo.Name + "/" + documentPath(name, kindZip+version), true
}
