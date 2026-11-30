// Package conan implements hosted Conan 2 remotes over immutable OCI artifacts.
package conan

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/lajstrom/lajstrom/internal/format"
	"github.com/lajstrom/lajstrom/internal/oci/profile"
)

var component = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.+\-]{0,255}$`)
var revision = regexp.MustCompile(`^(?:[a-f0-9]{32}|[a-f0-9]{40})$`)
var packageID = regexp.MustCompile(`^[a-f0-9]{40}$`)

type reference struct {
	Name, Version, User, Channel, Revision, Package, PackageRevision string
}

func (r reference) name() string { return strings.Join([]string{r.Name, r.User, r.Channel}, "/") }
func (r reference) variant() string {
	if r.Package == "" {
		return r.Revision
	}
	return r.Revision + "/" + r.Package + "/" + r.PackageRevision
}
func (r reference) sessionVersion() string { return r.Version + "#" + r.variant() }
func (r reference) display() string {
	s := r.Name + "/" + r.Version
	if r.User != "_" || r.Channel != "_" {
		s += "@" + r.User + "/" + r.Channel
	}
	return s
}
func (r reference) check() error {
	for _, s := range []string{r.Name, r.Version, r.User, r.Channel} {
		if !component.MatchString(s) {
			return fmt.Errorf("%w: invalid Conan reference", format.ErrInvalid)
		}
	}
	if !revision.MatchString(r.Revision) || (r.Package != "" && (!packageID.MatchString(r.Package) || !revision.MatchString(r.PackageRevision))) || (r.Package == "" && r.PackageRevision != "") {
		return fmt.Errorf("%w: invalid Conan revision or package ID", format.ErrInvalid)
	}
	return nil
}
func parseReference(name, version, variant string) (reference, error) {
	n, v := strings.Split(name, "/"), strings.Split(variant, "/")
	if len(n) != 3 || (len(v) != 1 && len(v) != 3) {
		return reference{}, fmt.Errorf("%w: invalid Conan coordinates", format.ErrInvalid)
	}
	r := reference{Name: n[0], User: n[1], Channel: n[2], Version: version, Revision: v[0]}
	if len(v) == 3 {
		r.Package, r.PackageRevision = v[1], v[2]
	}
	return r, r.check()
}
func packagePath(name string) (string, error) {
	p := strings.Split(name, "/")
	if len(p) != 3 {
		return "", fmt.Errorf("%w: Conan name must be name/user/channel", format.ErrInvalid)
	}
	for i, s := range p {
		if !component.MatchString(s) {
			return "", fmt.Errorf("%w: invalid Conan name", format.ErrInvalid)
		}
		p[i] = profile.EscapeComponent(s)
	}
	return profile.PackagePath(p...), nil
}

func validFile(name string, binary bool) bool {
	if name == "conanmanifest.txt" {
		return true
	}
	if binary {
		return name == "conaninfo.txt" || name == "conan_package.tgz" || name == "conan_package.tar.zst"
	}
	return name == "conanfile.py" || name == "conan_export.tgz" || name == "conan_sources.tgz" || name == "conan_export.tar.zst" || name == "conan_sources.tar.zst"
}
