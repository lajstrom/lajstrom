package api

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"sync"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/lajstrom/lajstrom/internal/blobcrypt"
	"github.com/lajstrom/lajstrom/internal/format"
	"github.com/lajstrom/lajstrom/internal/index"
)

// The layers of an encrypted repo (docs/spec/manifest-profile.md §11, ADR 0039) are browsed
// decrypted, with the key of their row of blob_map; their tables of contents stay in the
// replica's memory (tocMemory) and never go into layer_tocs: the database holds no plaintext name
// of an encrypted repo.

// layerKey is the key of the layer d of b: nil for a plain layer; for an encrypted one, its row of
// blob_map opened with the repo's key. A server without the master key, or an image of an oci
// repo, which has no row, is 501; a missing row is 500, as a download's: reindex writes it.
func (h *handler) layerKey(ctx context.Context, b *browsed, d ocispec.Descriptor) (*format.BlobKey, error) {
	if !encrypted(d) {
		return nil, nil
	}
	if h.encryption == nil || b.pkg == nil {
		return nil, &clientError{msg: fmt.Sprintf("the layer %s is encrypted, and this server has no master key to read it", d.Digest),
			err: format.ErrUnsupported}
	}
	row, err := h.repos.Index.GetBlobMap(ctx, b.repo.ID, b.pkg.NameOCI, d.Digest)
	if errors.Is(err, index.ErrNotFound) {
		return nil, fmt.Errorf("api: the encrypted layer %s has no row of blob_map; reindex writes it with the repo's keys", d.Digest)
	}
	if err != nil {
		return nil, fmt.Errorf("api: the encryption of the layer %s: %w", d.Digest, err)
	}
	return format.OpenBlobKey(ctx, h.encryption, *b.repo, row)
}

// openLayer opens the layer d of b, decrypted with key when it is not nil: whole for n < 0, its
// HMAC and plaintext digest checked when it is read to its end (blobcrypt.Open); or the n bytes
// at off through a ranged GET, not authenticated, as a range of a plain blob is not hashed. A
// registry that answers a range whole (200, as one whose vendor fails ranges is asked) is read
// past the bytes before it: slower, the same bytes.
func (h *handler) openLayer(ctx context.Context, b *browsed, d ocispec.Descriptor, key *format.BlobKey, off, n int64) (io.ReadCloser, error) {
	rng := ""
	if n >= 0 {
		if n == 0 {
			return io.NopCloser(eofReader{}), nil
		}
		rng = "bytes=" + strconv.FormatInt(off, 10) + "-" + strconv.FormatInt(off+n-1, 10)
	}
	blob, err := b.prov.OpenBlob(ctx, b.name, d.Digest, rng, false)
	if err != nil {
		return nil, fmt.Errorf("api: the layer %s: %w", d.Digest, err)
	}
	if blob.Body == nil {
		return io.NopCloser(eofReader{}), nil // 416: nothing there, which the reader sees as short
	}
	body := io.Reader(blob.Body)
	whole := n < 0 || blob.Status == http.StatusOK
	if key != nil {
		start := off
		if whole {
			start = 0
		}
		if n < 0 {
			body, err = blobcrypt.Open(body, key.Private, key.HMAC)
		} else if s, serr := blobcrypt.At(key.Private, start); serr == nil {
			body = blobcrypt.DecryptReader(body, s)
		} else {
			err = serr
		}
		if err != nil {
			_ = blob.Body.Close()
			return nil, fmt.Errorf("api: the encrypted layer %s: %w", d.Digest, err)
		}
	}
	if n >= 0 {
		if whole {
			if _, err := io.CopyN(io.Discard, body, off); err != nil {
				_ = blob.Body.Close()
				return nil, fmt.Errorf("api: the layer %s before %d: %w", d.Digest, off, err)
			}
		}
		body = io.LimitReader(body, n)
	}
	return struct {
		io.Reader
		io.Closer
	}{body, blob.Body}, nil
}

// tocMemory keeps the tables of contents of encrypted layers, encoded as layer_tocs keeps them,
// in the replica's memory: at most max bytes, the least recently used out first (browse.memory).
type tocMemory struct {
	mu    sync.Mutex
	max   int64
	used  int64
	order *list.List // of *tocItem, the most recently used first
	items map[string]*list.Element
}

type tocItem struct {
	key       string
	toc       []byte
	truncated string
}

func newTOCMemory(limit int64) *tocMemory {
	return &tocMemory{max: limit, order: list.New(), items: map[string]*list.Element{}}
}

// tocKey is the key of the layer d of the repo: an encrypted layer is only read with its repo's
// row, so the memory never answers one repo with another's.
func tocKey(repoID int64, d ocispec.Descriptor) string {
	return strconv.FormatInt(repoID, 10) + "/" + d.Digest.String()
}

func (m *tocMemory) get(key string) ([]byte, string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	el, ok := m.items[key]
	if !ok {
		return nil, "", false
	}
	m.order.MoveToFront(el)
	it := el.Value.(*tocItem)
	return it.toc, it.truncated, true
}

// put keeps toc under key; one larger than the whole memory is not kept.
func (m *tocMemory) put(key string, toc []byte, truncated string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if el, ok := m.items[key]; ok {
		m.used -= int64(len(el.Value.(*tocItem).toc))
		m.order.Remove(el)
		delete(m.items, key)
	}
	if int64(len(toc)) > m.max {
		return
	}
	for m.used+int64(len(toc)) > m.max {
		last := m.order.Back()
		it := last.Value.(*tocItem)
		m.used -= int64(len(it.toc))
		m.order.Remove(last)
		delete(m.items, it.key)
	}
	m.items[key] = m.order.PushFront(&tocItem{key: key, toc: toc, truncated: truncated})
	m.used += int64(len(toc))
}
