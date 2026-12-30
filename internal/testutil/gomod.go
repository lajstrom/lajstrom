package testutil

import (
	"cmp"
	"maps"
	"path"
	"regexp"
	"slices"
)

// GoModuleOptions are the options of GoModule. Every empty field takes its default, so
// GoModuleOptions{} is a valid module.
type GoModuleOptions struct {
	Path    string // default example.com/lib
	Version string // default v1.0.0
	// Files are the files of the module by path, written in the order of their paths; default a
	// go.mod that names Path and lib.go, a package with the function Version.
	Files map[string]string
	// Dirs writes an entry for the module's directory, as git archive does.
	Dirs bool
}

// GoModule returns the zip of a Go module, as the go command makes it for a GOPROXY: every file
// below <path>@<version>/; and its checksums. The same options give the same bytes.
func GoModule(o GoModuleOptions) ([]byte, Checksums) {
	o.Path, o.Version = cmp.Or(o.Path, "example.com/lib"), cmp.Or(o.Version, "v1.0.0")
	files := o.Files
	if files == nil {
		files = map[string]string{
			"go.mod": "module " + o.Path + "\n\ngo 1.22\n",
			"lib.go": "// Package " + goPackage(o.Path) + " is a fixture of Lajstrom.\npackage " + goPackage(o.Path) +
				"\n\n// Version is the version of the module.\nfunc Version() string { return \"" + o.Version + "\" }\n",
		}
	}
	prefix := o.Path + "@" + o.Version + "/"
	var members []member
	if o.Dirs {
		members = append(members, member{name: prefix})
	}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		members = append(members, member{name: prefix + name, body: []byte(files[name])})
	}
	b := zipOf(members)
	return b, checksumsOf(b)
}

// goPackage is the package name of a module path: its last element that is no major version, of
// letters and digits only.
func goPackage(p string) string {
	if regexp.MustCompile(`^v[0-9]+$`).MatchString(path.Base(p)) {
		p = path.Dir(p)
	}
	return regexp.MustCompile(`[^a-z0-9]`).ReplaceAllString(path.Base(p), "")
}
