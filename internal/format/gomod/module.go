package gomod

import (
	"fmt"
	"math/big"
	"strings"

	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"

	"github.com/lajstrom/lajstrom/internal/format"
	"github.com/lajstrom/lajstrom/internal/oci/profile"
)

// CheckPath checks a module path as the go command does (https://go.dev/ref/mod#go-mod-file-ident):
// a domain name with a dot first, then elements of ASCII letters, digits and -._~. Errors wrap
// format.ErrInvalid.
func CheckPath(path string) error {
	if err := module.CheckPath(path); err != nil {
		return fmt.Errorf("%w: %w", format.ErrInvalid, err)
	}
	return nil
}

// CheckVersion checks that version is a canonical version of the module path: vX.Y.Z, with a
// pre-release or not, a pseudo-version, or one with +incompatible, whose major version is the one
// the path ends with (https://go.dev/ref/mod#versions). Errors wrap format.ErrInvalid.
func CheckVersion(path, version string) error {
	if err := module.Check(path, version); err != nil {
		return fmt.Errorf("%w: %w", format.ErrInvalid, err)
	}
	if module.CanonicalVersion(version) != version {
		return fmt.Errorf("%w: %s@%s: the version is not canonical, want %s", format.ErrInvalid, path, version,
			module.CanonicalVersion(version))
	}
	return nil
}

// packagePath returns the package path of the module path (docs/spec/manifest-profile.md §4.1):
// its elements, each through escapeElement.
func packagePath(path string) string {
	elems := strings.Split(path, "/")
	for i, e := range elems {
		elems[i] = escapeElement(e)
	}
	return profile.PackagePath(elems...)
}

// escapeElement returns the component of an element of a module path: profile.EscapeComponent of
// it and, for one with capitals, _u and the set of their places as a hexadecimal number, the bit
// i for the byte i: azure → azure, Azure → azure_u1, BurntSushi → burntsushi_u21. OCI names are
// lowercase, and module paths are case-sensitive: github.com/Sirupsen/logrus and
// github.com/sirupsen/logrus are two modules, which one module graph may have. EscapeComponent
// writes _ only before two hexadecimal digits, or before the h of a hash, so no element without
// capitals has the component of one with them.
func escapeElement(e string) string {
	capitals := new(big.Int)
	for i := range len(e) {
		if 'A' <= e[i] && e[i] <= 'Z' {
			capitals.SetBit(capitals, i, 1)
		}
	}
	c := profile.EscapeComponent(e)
	if capitals.Sign() == 0 {
		return c
	}
	return c + "_u" + capitals.Text(16)
}

// zipName is the title of the zip of version, the last element of its URL.
func zipName(version string) string { return version + ".zip" }

// latest returns the version that the go command takes for @latest among versions: the highest
// release, else the highest pre-release, else the highest pseudo-version
// (https://go.dev/ref/mod#version-queries); "" for none.
func latest(versions []string) string {
	best, bestRank := "", 0
	for _, v := range versions {
		rank := 3
		switch {
		case module.IsPseudoVersion(v):
			rank = 1
		case semver.Prerelease(v) != "":
			rank = 2
		}
		if rank > bestRank || rank == bestRank && semver.Compare(v, best) > 0 {
			best, bestRank = v, rank
		}
	}
	return best
}
