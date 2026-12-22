package config

import "time"

// Browse bounds the browsing of what a version holds, its layers and the files in them (#1446,
// docs/adr/0039-browsing-what-an-artifact-holds.md; docs/configuration.md, browse). A zero field
// takes its default; none may be negative.
type Browse struct {
	// MaxUnpacked is the most a pass decompresses from one layer, in bytes.
	MaxUnpacked int64 `yaml:"maxUnpacked"`
	// MaxRatio is the most a layer may grow when decompressed, as a multiple of its size.
	MaxRatio int64 `yaml:"maxRatio"`
	// MaxEntries is the most entries a pass reads from one layer.
	MaxEntries int `yaml:"maxEntries"`
	// MaxHeader is the largest headers of one entry, in bytes.
	MaxHeader int64 `yaml:"maxHeader"`
	// Passes is how many passes over layers a replica runs at once; one principal runs one.
	Passes int `yaml:"passes"`
	// SyncSize is the size past which a layer is indexed in the background; Memory holds the
	// tables of contents of encrypted repos' layers; TOCTTL bounds layer_tocs.
	SyncSize int64         `yaml:"syncSize"`
	Memory   int64         `yaml:"memory"`
	TOCTTL   time.Duration `yaml:"tocTTL"`
}

// DefaultBrowsePasses is browse.passes when the file leaves it out.
const DefaultBrowsePasses = 2

// DefaultBrowseMemory is browse.memory when the file leaves it out: 256 MiB.
const DefaultBrowseMemory = 256 << 20

// DefaultBrowseSyncSize is browse.syncSize when the file leaves it out: 1 GiB.
const DefaultBrowseSyncSize = 1 << 30

func (b Browse) validate(p *problems) {
	for key, v := range map[string]int64{"maxUnpacked": b.MaxUnpacked, "maxRatio": b.MaxRatio, "maxEntries": int64(b.MaxEntries),
		"maxHeader": b.MaxHeader, "passes": int64(b.Passes), "syncSize": b.SyncSize, "memory": b.Memory, "tocTTL": int64(b.TOCTTL)} {
		if v < 0 {
			p.add("browse."+key, "must not be negative")
		}
	}
}
