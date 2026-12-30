// Package gomod is the go format plugin: a repo is a GOPROXY of the go command
// (docs/spec/http-routing.md §3, go; ADR 0041).
//
// A module is a package, lajstrom.name its path as written, and a version one manifest: one file
// layer, the module zip, titled <version>.zip, and a metadata layer with the text of its go.mod.
// The documents of the protocol, the list of versions, the .info and the .mod of each and
// @latest, are rendered from the index; the zip is the blob.
//
// The package is not named go, which is a keyword.
package gomod
