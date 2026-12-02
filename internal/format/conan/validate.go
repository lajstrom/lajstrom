package conan

import (
	"context"
	"crypto/md5" //nolint:gosec // Conan's file manifest uses MD5, not a security primitive.
	"fmt"
	"io"
	"path"
	"strconv"
	"strings"

	"github.com/lajstrom/lajstrom/internal/format"
	"github.com/lajstrom/lajstrom/internal/oci/profile"
)

const maxControlFile = 1 << 20

// Control files are bounded independently of large binary archives. The Conan manifest lists
// unpacked files; archive contents remain opaque and are checked by the Conan client.
func validateContents(ctx context.Context, ref reference, files []profile.Layer, fetch format.BlobFetcher) error {
	if fetch == nil {
		return fmt.Errorf("%w: Conan validation needs its control files", format.ErrInvalid)
	}
	byName := map[string]profile.Layer{}
	for _, f := range files {
		byName[f.Title] = f
	}

	b, err := readControl(ctx, byName, fetch, "conanmanifest.txt")
	if err != nil {
		return err
	}
	sums, err := parseManifest(string(b))
	if err != nil {
		return err
	}
	control := "conanfile.py"
	if ref.Package != "" {
		control = "conaninfo.txt"
	}
	b, err = readControl(ctx, byName, fetch, control)
	if err != nil {
		return err
	}
	if sum := fmt.Sprintf("%x", md5.Sum(b)); sums[control] != sum { //nolint:gosec // Required by the Conan protocol.
		return fmt.Errorf("%w: Conan manifest checksum differs for %s", format.ErrInvalid, control)
	}
	if ref.Package == "" {
		for name := range sums {
			archive := "conan_export"
			if name == "conanfile.py" {
				continue
			}
			if strings.HasPrefix(name, "export_source/") {
				archive = "conan_sources"
			}
			_, gz := byName[archive+".tgz"]
			_, zstd := byName[archive+".tar.zst"]
			if !gz && !zstd {
				return fmt.Errorf("%w: Conan manifest requires %s archive", format.ErrInvalid, archive)
			}
		}
	}
	return nil
}

func parseManifest(text string) (map[string]string, error) {
	lines := strings.Split(text, "\n")
	if _, err := strconv.ParseInt(lines[0], 10, 64); err != nil {
		return nil, fmt.Errorf("%w: invalid Conan manifest timestamp", format.ErrInvalid)
	}
	out := map[string]string{}
	for _, line := range lines[1:] {
		if line == "" {
			continue
		}
		i := strings.LastIndex(line, ": ")
		if i < 1 {
			return nil, fmt.Errorf("%w: invalid Conan manifest entry", format.ErrInvalid)
		}
		name, sum := line[:i], line[i+2:]
		if path.Clean(name) != name || strings.HasPrefix(name, "/") || name == ".." || strings.HasPrefix(name, "../") || strings.ContainsAny(name, "\\\x00\r") ||
			len(sum) != 32 || !revision.MatchString(sum) || out[name] != "" {
			return nil, fmt.Errorf("%w: invalid or duplicate Conan manifest entry", format.ErrInvalid)
		}
		out[name] = sum
	}
	return out, nil
}

func readControl(ctx context.Context, byName map[string]profile.Layer, fetch format.BlobFetcher, name string) ([]byte, error) {
	f, ok := byName[name]
	if !ok || f.Size > maxControlFile {
		return nil, fmt.Errorf("%w: missing or oversized %s", format.ErrInvalid, name)
	}
	rc, err := fetch(ctx, f.Digest)
	if err != nil {
		return nil, err
	}
	b, err := io.ReadAll(io.LimitReader(rc, maxControlFile+1))
	_ = rc.Close()
	if err != nil {
		return nil, err
	}
	if len(b) > maxControlFile || int64(len(b)) != f.Size {
		return nil, fmt.Errorf("%w: wrong size of %s", format.ErrInvalid, name)
	}
	return b, nil
}
