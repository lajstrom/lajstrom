package config

import (
	"strings"
	"testing"
	"time"
)

// TestLoadBrowse: browse is kept as written; every key is an error that names it when negative.
func TestLoadBrowse(t *testing.T) {
	c, err := Load(writeConfig(t, minimal+`browse:
  maxUnpacked: 1073741824
  maxRatio: 50
  maxEntries: 1000
  maxHeader: 65536
  passes: 4
  syncSize: 536870912
  memory: 134217728
  tocTTL: 24h
`), nil)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := Browse{MaxUnpacked: 1 << 30, MaxRatio: 50, MaxEntries: 1000, MaxHeader: 64 << 10, Passes: 4, SyncSize: 512 << 20,
		Memory: 128 << 20, TOCTTL: 24 * time.Hour}
	if c.Browse != want {
		t.Errorf("browse = %+v, want %+v", c.Browse, want)
	}
	_, err = Load(writeConfig(t, minimal+`browse: {maxUnpacked: -1, maxRatio: -1, maxEntries: -1, maxHeader: -1, passes: -1, syncSize: -1, memory: -1, tocTTL: -1s}
`), nil)
	for _, key := range []string{"maxUnpacked", "maxRatio", "maxEntries", "maxHeader", "passes", "syncSize", "memory", "tocTTL"} {
		if err == nil || !strings.Contains(err.Error(), "browse."+key+": must not be negative") {
			t.Errorf("Load = %v, want an error naming browse.%s", err, key)
		}
	}
}
