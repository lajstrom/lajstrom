package archive

import (
	"fmt"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
)

// layer makes a layer's entries from "path" (a file), "path/" (a directory) and "@path" (a
// symlink), whiteouts by their names, as Walk gives them.
func layer(paths ...string) []Entry {
	out := make([]Entry, len(paths))
	for i, p := range paths {
		e := Entry{Index: i, Path: p, Type: TypeFile}
		switch {
		case strings.HasPrefix(p, "@"):
			e.Path, e.Type = p[1:], TypeSymlink
		case strings.HasSuffix(p, "/"):
			e.Type = TypeDir
		}
		switch base := NameOf(e.Path); {
		case strings.HasSuffix(base, ".wh..wh..opq"):
			e.Whiteout = WhiteoutOpaque
		case strings.Contains("/"+base, "/.wh."):
			e.Whiteout = WhiteoutFile
		}
		out[i] = e
	}
	return out
}

// view writes a merged view as "name@layer" and hidden paths as "name@layer<-by:how".
func view(tree []Merged, hidden []Hidden) (t, h []string) {
	for _, m := range tree {
		t = append(t, fmt.Sprintf("%s@%d", m.Name, m.Layer))
	}
	for _, x := range hidden {
		h = append(h, fmt.Sprintf("%s@%d<-%d:%s", x.Name, x.Layer, x.HiddenBy, x.How))
	}
	return t, h
}

func TestMerge(t *testing.T) {
	for _, tc := range []struct {
		name         string
		layers       [][]Entry
		tree, hidden []string
	}{
		{
			name:   "a deleted file and a replaced one",
			layers: [][]Entry{layer("etc/", "etc/a", "app/", "app/.env", "app/main"), layer("app/.wh..env", "etc/a")},
			tree:   []string{"app@0", "app/main@0", "etc@0", "etc/a@1"},
			hidden: []string{"app/.env@0<-1:whiteout", "etc/a@0<-1:replaced"},
		},
		{
			name:   "an opaque directory keeps itself and what its own layer adds",
			layers: [][]Entry{layer("cache/", "cache/x", "cache/y/", "cache/y/z"), layer("cache/.wh..wh..opq", "cache/new")},
			tree:   []string{"cache@0", "cache/new@1"},
			hidden: []string{"cache/x@0<-1:opaque", "cache/y@0<-1:opaque", "cache/y/z@0<-1:opaque"},
		},
		{
			name:   "a whiteout does not hide its own layer's file",
			layers: [][]Entry{layer("a"), layer(".wh.b", "b")},
			tree:   []string{"a@0", "b@1"},
		},
		{
			name:   "a deleted directory takes what is below it",
			layers: [][]Entry{layer("d/", "d/x", "d/e/", "d/e/y", "keep"), layer(".wh.d")},
			tree:   []string{"keep@0"},
			hidden: []string{"d@0<-1:whiteout", "d/e@0<-1:whiteout", "d/e/y@0<-1:whiteout", "d/x@0<-1:whiteout"},
		},
		{
			name:   "a file where a directory was",
			layers: [][]Entry{layer("d/", "d/x"), layer("d")},
			tree:   []string{"d@1"},
			hidden: []string{"d@0<-1:replaced", "d/x@0<-1:replaced"},
		},
		{
			name:   "a directory where a file was",
			layers: [][]Entry{layer("f"), layer("f/g")},
			tree:   []string{"f/g@1"},
			hidden: []string{"f@0<-1:replaced"},
		},
		{
			name:   "a directory over a directory keeps what is below",
			layers: [][]Entry{layer("d/", "d/x"), layer("d/", "d/y")},
			tree:   []string{"d@1", "d/x@0", "d/y@1"},
		},
		{
			name:   "a path twice in one layer: the later wins",
			layers: [][]Entry{layer("a", "b", "a")},
			tree:   []string{"a@0", "b@0"},
			hidden: []string{"a@0<-0:replaced"},
		},
		{
			name:   "names as the image shows them",
			layers: [][]Entry{layer("./etc/", "./etc/x", "/etc/y", "etc//z", "@bin/sh")},
			tree:   []string{"bin/sh@0", "etc@0", "etc/x@0", "etc/y@0", "etc/z@0"},
		},
		{
			name:   "an opaque root hides every layer below",
			layers: [][]Entry{layer("a", "b/", "b/c"), layer("x"), layer(".wh..wh..opq", "new")},
			tree:   []string{"new@2"},
			hidden: []string{"a@0<-2:opaque", "b@0<-2:opaque", "b/c@0<-2:opaque", "x@1<-2:opaque"},
		},
		{
			name:   "a later layer adds back what was deleted",
			layers: [][]Entry{layer("k"), layer(".wh.k"), layer("k")},
			tree:   []string{"k@2"},
			hidden: []string{"k@0<-1:whiteout"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tree, hidden := view(Merge(tc.layers))
			if d := cmp.Diff(tc.tree, tree); d != "" {
				t.Errorf("tree (-want +got):\n%s", d)
			}
			if d := cmp.Diff(tc.hidden, hidden); d != "" {
				t.Errorf("hidden (-want +got):\n%s", d)
			}
		})
	}
}

func TestNameOf(t *testing.T) {
	for in, want := range map[string]string{
		"etc/x": "etc/x", "./etc/x": "etc/x", "/etc/x": "etc/x", "etc/": "etc", "a//b/./c": "a/b/c",
		"../x": "x", "a/../../b": "b", ".": "", "/": "",
	} {
		if got := NameOf(in); got != want {
			t.Errorf("NameOf(%q) = %q, want %q", in, got, want)
		}
	}
}
