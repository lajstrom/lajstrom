package archive

import (
	"path"
	"sort"
	"strings"
)

// Merged is one path of an image's merged view: the entry that shows there, from layer Layer.
type Merged struct {
	// Name is the path as the image shows it: the entry's path cleaned, without a leading `/`
	// or `./` and without a trailing `/`.
	Name  string
	Layer int
	Entry Entry
}

// How is the way a path of a layer is hidden in the merged view.
type How string

// The ways: a whiteout `.wh.<name>` of a later layer, an opaque directory of a later layer, or a
// later entry of the same path (in a later layer, or later in the same layer), or of a path that
// is not a directory where it was one.
const (
	HowWhiteout How = "whiteout"
	HowOpaque   How = "opaque"
	HowReplaced How = "replaced"
)

// Hidden is a path of a layer that the merged view does not show.
type Hidden struct {
	Name     string
	Layer    int
	HiddenBy int
	How      How
	Entry    Entry
}

// NameOf is the path an entry has in the merged view.
func NameOf(p string) string {
	n := path.Clean("/" + p)
	return strings.TrimPrefix(n, "/")
}

// Merge applies layers in order, as the OCI image-spec applies changesets: the whiteouts of a
// layer delete what the layers below it hold (never what the same layer holds), then its other
// entries are added, a later one of a path over an earlier one, a directory over a directory
// keeping what is below it. It gives the merged view sorted by name, and what each layer holds
// that the view hides, sorted by name and layer.
func Merge(layers [][]Entry) ([]Merged, []Hidden) {
	m := merger{cur: map[string]Merged{}}
	for l, entries := range layers {
		m.whiteouts(l, entries)
		m.add(l, entries)
	}
	sort.SliceStable(m.hidden, func(i, j int) bool {
		if m.hidden[i].Name != m.hidden[j].Name {
			return m.hidden[i].Name < m.hidden[j].Name
		}
		return m.hidden[i].Layer < m.hidden[j].Layer
	})
	return sorted(m.cur), m.hidden
}

// merger holds the merged view of the layers applied so far, and what they hid.
type merger struct {
	cur    map[string]Merged
	hidden []Hidden
}

func (m *merger) hide(x Merged, by int, how How) {
	m.hidden = append(m.hidden, Hidden{Name: x.Name, Layer: x.Layer, HiddenBy: by, How: how, Entry: x.Entry})
	delete(m.cur, x.Name)
}

// whiteouts applies layer l's whiteouts to the layers below it.
func (m *merger) whiteouts(l int, entries []Entry) {
	gone, opaque := map[string]bool{}, map[string]bool{}
	for _, e := range entries {
		n := NameOf(e.Path)
		switch e.Whiteout {
		case WhiteoutFile:
			gone[path.Join(path.Dir(n), strings.TrimPrefix(path.Base(n), ".wh."))] = true
		case WhiteoutOpaque:
			opaque[path.Dir(n)] = true
		case WhiteoutNone:
		}
	}
	if len(gone) == 0 && len(opaque) == 0 {
		return
	}
	for _, x := range sorted(m.cur) {
		if how, ok := underWhiteout(x.Name, gone, opaque); ok {
			m.hide(x, l, how)
		}
	}
}

// add adds layer l's other entries in order: a path over the one before it, a directory over a
// directory keeping what is below; what was a directory and is not now, and a file where a
// directory now is, are hidden.
func (m *merger) add(l int, entries []Entry) {
	notDir := map[string]bool{}
	for _, e := range entries {
		n := NameOf(e.Path)
		if e.Whiteout != WhiteoutNone || n == "" {
			continue
		}
		m.hideFileAncestors(n, l)
		if x, ok := m.cur[n]; ok {
			if x.Entry.Type == TypeDir && e.Type != TypeDir {
				notDir[n] = true
			}
			if x.Entry.Type != TypeDir || e.Type != TypeDir {
				m.hide(x, l, HowReplaced)
			}
		}
		m.cur[n] = Merged{Name: n, Layer: l, Entry: e}
	}
	if len(notDir) == 0 {
		return
	}
	for _, x := range sorted(m.cur) {
		if x.Layer < l && hasAncestorIn(x.Name, notDir) {
			m.hide(x, l, HowReplaced)
		}
	}
}

// hideFileAncestors hides what is not a directory at an ancestor of n, which n makes one.
func (m *merger) hideFileAncestors(n string, l int) {
	for a := path.Dir(n); a != "."; a = path.Dir(a) {
		if x, ok := m.cur[a]; ok && x.Entry.Type != TypeDir {
			m.hide(x, l, HowReplaced)
		}
	}
}

// underWhiteout says whether a path below is hidden by a whiteout of the layer: the path or an
// ancestor of it deleted, or an ancestor (not the directory itself) opaque.
func underWhiteout(n string, gone, opaque map[string]bool) (How, bool) {
	if gone[n] {
		return HowWhiteout, true
	}
	for a := path.Dir(n); ; a = path.Dir(a) {
		if gone[a] {
			return HowWhiteout, true
		}
		if opaque[a] {
			return HowOpaque, true
		}
		if a == "." {
			return "", false
		}
	}
}

func hasAncestorIn(n string, set map[string]bool) bool {
	for a := path.Dir(n); a != "."; a = path.Dir(a) {
		if set[a] {
			return true
		}
	}
	return false
}

func sorted(cur map[string]Merged) []Merged {
	out := make([]Merged, 0, len(cur))
	for _, m := range cur {
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
