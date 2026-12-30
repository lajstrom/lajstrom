package gomod

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"reflect"
	"strings"
	"testing"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/lajstrom/lajstrom/internal/auth"
	"github.com/lajstrom/lajstrom/internal/format"
	"github.com/lajstrom/lajstrom/internal/index"
	"github.com/lajstrom/lajstrom/internal/index/sqlite"
	"github.com/lajstrom/lajstrom/internal/ingest"
	"github.com/lajstrom/lajstrom/internal/oci/profile"
	"github.com/lajstrom/lajstrom/internal/provider"
	"github.com/lajstrom/lajstrom/internal/provider/providertest"
	"github.com/lajstrom/lajstrom/internal/testutil"
)

var alice = auth.Principal{Kind: auth.KindUser, Name: "alice"}

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// blob is a blob of a registry, an io.ReaderAt as BlobFetcher's.
type blob struct{ *bytes.Reader }

func (blob) Close() error { return nil }

func opened(b []byte) func() (io.ReadCloser, error) {
	return func() (io.ReadCloser, error) { return blob{bytes.NewReader(b)}, nil }
}

// upload is the zip b as ingest gives it to Build once it streamed through the inspector, read
// back when back is set.
func upload(t *testing.T, b []byte, path, version string, back bool) format.Upload {
	t.Helper()
	in, err := Plugin{}.Inspect(index.Repo{}, format.StreamUpload{})
	must(t, err)
	_, err = in.Inspector.Write(b)
	must(t, err)
	must(t, in.Inspector.Close())
	f := format.UploadedFile{Name: "x.zip", Size: int64(len(b)), Inspector: in.Inspector,
		Checksums: map[string]string{"sha256": digest.FromBytes(b).Encoded()}}
	if back {
		f.Open = opened(b)
	}
	return format.Upload{Files: []format.UploadedFile{f}, Params: params(path, version)}
}

func params(path, version string) map[string]string {
	return map[string]string{ParamName: path, ParamVersion: version, ParamUploadedBy: "user:alice"}
}

// fetcher fetches from blobs by their digest.
func fetcher(blobs ...[]byte) format.BlobFetcher {
	return func(_ context.Context, d digest.Digest) (io.ReadCloser, error) {
		for _, b := range blobs {
			if digest.FromBytes(b) == d {
				return opened(b)()
			}
		}
		return nil, index.ErrNotFound
	}
}

func TestBuild(t *testing.T) {
	repo := index.Repo{Format: Name, Name: "team"}
	const path, version = "example.com/Lib", "v1.0.0-RC1"
	b, _ := testutil.GoModule(testutil.GoModuleOptions{Path: path, Version: version})
	if _, err := (Plugin{}).Build(t.Context(), repo, upload(t, b, path, version, false)); !errors.Is(err, format.ErrReadBack) {
		t.Fatalf("the first call: %v, want ErrReadBack", err)
	}
	got, err := Plugin{}.Build(t.Context(), repo, upload(t, b, path, version, true))
	must(t, err)
	const md = `{"goMod":"module example.com/Lib\n\ngo 1.22\n"}`
	if got.RepoPath != "go/team/example.com/lib_u1" || got.Tag != profile.Tag(version, "") || string(got.Entry.Metadata) != md || len(got.Blobs) != 2 {
		t.Errorf("RepoPath %q, Tag %q, metadata %s, %d blobs", got.RepoPath, got.Tag, got.Entry.Metadata, len(got.Blobs))
	}
	man := got.Manifest
	if len(man.Layers) != 2 {
		t.Fatalf("manifest %+v, want the zip and the metadata", man)
	}
	zip := man.Layers[0]
	for what, pair := range map[string][2]string{
		"artifactType":     {man.ArtifactType, "application/vnd.lajstrom.go.v1"},
		"the media type":   {zip.MediaType, "application/vnd.lajstrom.go.module.v1+zip"},
		"the digest":       {zip.Digest.String(), digest.FromBytes(b).String()},
		"the title":        {zip.Annotations[ocispec.AnnotationTitle], version + ".zip"},
		"lajstrom.name":    {man.Annotations[profile.AnnotationName], path},
		"lajstrom.version": {man.Annotations[profile.AnnotationVersion], version},
	} {
		if pair[0] != pair[1] {
			t.Errorf("%s is %q, want %q", what, pair[0], pair[1])
		}
	}
	entry, err := Plugin{}.Validate(t.Context(), repo, man, fetcher(b, got.Entry.Metadata))
	must(t, err)
	if !reflect.DeepEqual(*entry, got.Entry) {
		t.Errorf("Validate = %+v, Build %+v", *entry, got.Entry)
	}
}

func TestBuildRefuses(t *testing.T) {
	b, _ := testutil.GoModule(testutil.GoModuleOptions{})
	for _, c := range []struct{ name, path, version string }{
		{"another module", "example.com/other", "v1.0.0"},
		{"another version", "example.com/lib", "v1.0.1"},
		{"no path", "lib", "v1.0.0"},
		{"no version", "example.com/lib", "main"},
		{"the major version of another path", "example.com/lib", "v2.0.0"},
	} {
		if _, err := (Plugin{}).Build(t.Context(), index.Repo{Name: "team"}, upload(t, b, c.path, c.version, true)); !errors.Is(err, format.ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", c.name, err)
		}
	}
	dirs, _ := testutil.GoModule(testutil.GoModuleOptions{Dirs: true})
	in := upload(t, dirs, "example.com/lib", "v1.0.0", true)
	if _, err := (Plugin{}).Build(t.Context(), index.Repo{Name: "team"}, in); !errors.Is(err, format.ErrInvalid) || !strings.Contains(err.Error(), "zip -d") {
		t.Errorf("a zip with an entry for a directory: %v, want ErrInvalid with what takes it out", err)
	}
	in.Origin = &format.Origin{}
	if _, err := (Plugin{}).Build(t.Context(), index.Repo{Name: "team"}, in); err != nil {
		t.Errorf("the same from an upstream, whose bytes have their hash in go.sum files: %v", err)
	}
	in = upload(t, b, "example.com/lib", "v1.0.0", true)
	in.Files = append(in.Files, in.Files[0])
	if _, err := (Plugin{}).Build(t.Context(), index.Repo{Name: "team"}, in); !errors.Is(err, format.ErrInvalid) {
		t.Errorf("two files: %v, want ErrInvalid", err)
	}
	in.Files = []format.UploadedFile{{Name: "x.zip", Size: 1, Open: opened(b)}}
	if _, err := (Plugin{}).Build(t.Context(), index.Repo{Name: "team"}, in); !errors.Is(err, format.ErrUnsupported) {
		t.Errorf("a file that did not stream: %v, want ErrUnsupported", err)
	}
}

func TestInspect(t *testing.T) {
	for body, ok := range map[string]bool{"PK\x03\x04rest": true, "PK\x03\x04": true, "PK\x05\x06": false, "PK": false, "": false, "<html>": false} {
		z := &zipStart{}
		var err error
		for i := 0; i < len(body) && err == nil; i++ {
			_, err = z.Write([]byte{body[i]})
		}
		if err == nil {
			err = z.Close()
		}
		if ok && err != nil || !ok && !errors.Is(err, format.ErrInvalid) {
			t.Errorf("%q: %v, want ok %v", body, err, ok)
		}
	}
}

// TestValidateRefuses changes one thing of a good manifest at a time.
func TestValidateRefuses(t *testing.T) {
	repo := index.Repo{Format: Name, Name: "team"}
	b, _ := testutil.GoModule(testutil.GoModuleOptions{})
	other, _ := testutil.GoModule(testutil.GoModuleOptions{Path: "example.com/other"})
	built, err := Plugin{}.Build(t.Context(), repo, upload(t, b, "example.com/lib", "v1.0.0", true))
	must(t, err)
	lie := []byte(`{"goMod":"module example.com/evil\n"}`)
	noJSON := []byte(`{"goMod":`)
	for _, c := range []struct {
		name   string
		change func(*ocispec.Manifest)
	}{
		{"a name that is no module path", func(m *ocispec.Manifest) { m.Annotations[profile.AnnotationName] = "lib" }},
		{"a version that is not canonical", func(m *ocispec.Manifest) { m.Annotations[profile.AnnotationVersion] = "v1.0" }},
		{"a variant", func(m *ocispec.Manifest) { m.Annotations[profile.AnnotationVariant] = "x" }},
		{"another title", func(m *ocispec.Manifest) { m.Layers[0].Annotations[ocispec.AnnotationTitle] = "v1.0.1.zip" }},
		{"no metadata", func(m *ocispec.Manifest) { m.Layers = m.Layers[:1] }},
		{"the zip of another module", func(m *ocispec.Manifest) {
			m.Layers[0].Digest, m.Layers[0].Size = digest.FromBytes(other), int64(len(other))
		}},
		{"another go.mod in the metadata", func(m *ocispec.Manifest) {
			m.Layers[1].Digest, m.Layers[1].Size = digest.FromBytes(lie), int64(len(lie))
		}},
		{"metadata that is no JSON", func(m *ocispec.Manifest) {
			m.Layers[1].Digest, m.Layers[1].Size = digest.FromBytes(noJSON), int64(len(noJSON))
		}},
		{"metadata too large", func(m *ocispec.Manifest) { m.Layers[1].Size = 7 * maxGoMod }},
	} {
		man := built.Manifest
		man.Annotations = maps.Clone(man.Annotations)
		man.Layers = nil
		for _, l := range built.Manifest.Layers {
			l.Annotations = maps.Clone(l.Annotations)
			man.Layers = append(man.Layers, l)
		}
		c.change(&man)
		if _, err := (Plugin{}).Validate(t.Context(), repo, man, fetcher(b, other, built.Entry.Metadata, lie, noJSON)); !errors.Is(err, format.ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", c.name, err)
		}
	}
	if _, err := (Plugin{}).Validate(t.Context(), repo, built.Manifest, fetcher(built.Entry.Metadata)); err == nil || errors.Is(err, format.ErrInvalid) {
		t.Errorf("a zip that the registry does not have: %v, want an error that is not ErrInvalid", err)
	}
}

// ingestEnv is the real ingest pipeline over the real SQLite store in memory and the fake
// registry "local", with the go repo team.
type ingestEnv struct {
	st   *sqlite.Store
	prov *providertest.Fake
	pipe *ingest.Pipeline
	repo index.Repo
}

func newIngestEnv(t *testing.T) *ingestEnv {
	t.Helper()
	ctx := t.Context()
	st, err := sqlite.Open(ctx, "file:go-"+strings.ReplaceAll(t.Name(), "/", "-")+"?mode=memory&cache=shared")
	must(t, err)
	t.Cleanup(func() { _ = st.Close() })
	must(t, st.Migrate(ctx))
	e := &ingestEnv{st: st, prov: &providertest.Fake{RegistryName: "local"},
		repo: index.Repo{Format: Name, Name: "team", Registry: "local", Prefix: "go/team", Kind: "hosted"}}
	must(t, st.CreateRepo(ctx, &e.repo))
	e.pipe = ingest.New(ingest.Options{Providers: provider.Map{"local": e.prov}, Index: st,
		Log: slog.New(slog.DiscardHandler), Plugins: func(name string) (format.Plugin, bool) { return Plugin{}, name == Name }})
	return e
}

// TestLargestGoMod publishes a go.mod of the bound whose every byte JSON escapes in six: the
// metadata layer it makes is one that Validate reads.
func TestLargestGoMod(t *testing.T) {
	const head = "module example.com/lib\n//"
	goMod := head + strings.Repeat("<", maxGoMod-len(head))
	b, _ := testutil.GoModule(testutil.GoModuleOptions{Files: map[string]string{"go.mod": goMod}})
	built, err := Plugin{}.Build(t.Context(), index.Repo{Name: "team"}, upload(t, b, "example.com/lib", "v1.0.0", true))
	must(t, err)
	_, err = Plugin{}.Validate(t.Context(), index.Repo{Name: "team"}, built.Manifest, fetcher(b, built.Entry.Metadata))
	must(t, err)
	var md metadata
	must(t, json.Unmarshal(built.Entry.Metadata, &md))
	if md.GoMod != goMod {
		t.Error("the go.mod did not survive its metadata layer")
	}
}
