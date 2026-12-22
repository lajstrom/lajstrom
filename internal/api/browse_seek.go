package api

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"slices"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/lajstrom/lajstrom/internal/archive"
	"github.com/lajstrom/lajstrom/internal/index"
)

// A file of a tar layer is read where its table of contents says its data is (ADR 0039, Speed):
// in a tar, one ranged read of the blob; in a tar+gzip or tar+zstd layer, from the last checkpoint
// before it, a place the decompression starts again (archive.Checkpoint: the start of a gzip
// member or a zstd frame, which eStargz and zstd:chunked write for every file, and inside a gzip
// member a deflate block's start every 4 MiB, with its 32 KiB window). A pass over a layer, and
// each read, keep the checkpoints they meet in the replica's memory (browse.memory); without any,
// a read starts at the layer's start, and leaves some for the next.

// seekable reports whether a file of a layer of kind is read by its offset: a sparse entry's bytes
// in the stream are not its data, and only a walk gives them.
func seekable(kind archive.Kind, e archive.Entry) bool {
	return !e.Sparse && (kind == archive.KindTar || kind == archive.KindTarGzip || kind == archive.KindTarZstd)
}

// serveEntryAt gives send the data of the entry e of the layer d of kind, read from the last
// checkpoint before it; the checkpoints the read passes are kept.
func (h *handler) serveEntryAt(ctx context.Context, b *browsed, d ocispec.Descriptor, kind archive.Kind, e archive.Entry,
	send func(archive.Entry, io.Reader) error) error {
	key, err := h.layerKey(ctx, b, d)
	if err != nil {
		return err
	}
	at := lastBefore(h.checkpointsOf(d), e.Offset)
	if kind == archive.KindTar {
		at = archive.Checkpoint{In: e.Offset, Out: e.Offset}
	}
	rc, err := h.openLayer(ctx, b, d, key, at.In, d.Size-at.In)
	if err != nil {
		return err
	}
	defer func() { _ = rc.Close() }()
	var met []archive.Checkpoint
	defer func() { h.keepCheckpoints(d, met) }()
	plain, done, err := archive.DecompressFrom(rc, kind, at, func(c archive.Checkpoint) { met = append(met, c) })
	if err != nil {
		return unreadable(d, kind, err)
	}
	defer done()
	if _, err := io.CopyN(io.Discard, plain, e.Offset-at.Out); err != nil {
		return unreadable(d, kind, err)
	}
	return send(e, &exactReader{r: plain, left: e.Size})
}

// unreadable is the error of a layer whose stream does not read to an entry's data: 409, as a walk
// that finds it not of its kind.
func unreadable(d ocispec.Descriptor, kind archive.Kind, err error) error {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, archive.ErrCorrupt) {
		return &clientError{msg: fmt.Sprintf("the layer %s is not a readable %s: %v", d.Digest, kind, err), err: index.ErrConflict}
	}
	return err
}

// exactReader reads left bytes of r: a stream that ends before them is io.ErrUnexpectedEOF.
type exactReader struct {
	r    io.Reader
	left int64
}

func (x *exactReader) Read(p []byte) (int, error) {
	if x.left <= 0 {
		return 0, io.EOF
	}
	if int64(len(p)) > x.left {
		p = p[:x.left]
	}
	n, err := x.r.Read(p)
	x.left -= int64(n)
	if errors.Is(err, io.EOF) && x.left > 0 {
		err = io.ErrUnexpectedEOF
	}
	return n, err
}

// lastBefore is the last of cps, sorted by Out, at or before the uncompressed offset off; the
// layer's start when none is.
func lastBefore(cps []archive.Checkpoint, off int64) archive.Checkpoint {
	i, _ := slices.BinarySearchFunc(cps, off, func(c archive.Checkpoint, off int64) int {
		switch {
		case c.Out < off:
			return -1
		case c.Out > off:
			return 1
		}
		return 0
	})
	if i < len(cps) && cps[i].Out == off {
		return cps[i]
	}
	if i == 0 {
		return archive.Checkpoint{}
	}
	return cps[i-1]
}

// checkpointKey is where the memory keeps the checkpoints of the layer d: by its digest, the bytes
// the offsets are of (an encrypted layer's are its ciphertext's, as long as its plaintext).
func checkpointKey(d ocispec.Descriptor) string { return "checkpoints/" + d.Digest.String() }

// checkpointsOf are the checkpoints kept of the layer d, sorted by Out.
func (h *handler) checkpointsOf(d ocispec.Descriptor) []archive.Checkpoint {
	b, _, ok := h.tocs.get(checkpointKey(d))
	if !ok {
		return nil
	}
	return decodeCheckpoints(b)
}

// keepCheckpoints adds cps to those kept of the layer d.
func (h *handler) keepCheckpoints(d ocispec.Descriptor, cps []archive.Checkpoint) {
	if len(cps) == 0 {
		return
	}
	all := append(h.checkpointsOf(d), cps...)
	slices.SortFunc(all, func(a, b archive.Checkpoint) int { return cmpInt64(a.Out, b.Out) })
	all = slices.CompactFunc(all, func(a, b archive.Checkpoint) bool { return a.Out == b.Out })
	h.tocs.put(checkpointKey(d), encodeCheckpoints(all), "")
}

func cmpInt64(a, b int64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// encodeCheckpoints writes cps, sorted by Out: In and Out as varints of the differences from the
// one before, Bits, and the window with its length.
func encodeCheckpoints(cps []archive.Checkpoint) []byte {
	out := binary.AppendUvarint(nil, uint64(len(cps)))
	var in, o int64
	for _, c := range cps {
		out = binary.AppendVarint(out, c.In-in)
		out = binary.AppendVarint(out, c.Out-o)
		out = append(out, c.Bits)
		out = binary.AppendUvarint(out, uint64(len(c.Window))) // #nosec G115 -- a length
		out = append(out, c.Window...)
		in, o = c.In, c.Out
	}
	return out
}

// decodeCheckpoints reads what encodeCheckpoints wrote; what does not read is none.
func decodeCheckpoints(b []byte) []archive.Checkpoint {
	n, k := binary.Uvarint(b)
	if k <= 0 || n > uint64(len(b)) {
		return nil
	}
	b = b[k:]
	cps := make([]archive.Checkpoint, 0, n)
	var in, out int64
	for range n {
		di, k1 := binary.Varint(b)
		if k1 <= 0 {
			return nil
		}
		do, k2 := binary.Varint(b[k1:])
		if k2 <= 0 || len(b) < k1+k2+1 {
			return nil
		}
		bits := b[k1+k2]
		b = b[k1+k2+1:]
		wl, k3 := binary.Uvarint(b)
		if k3 <= 0 || wl > uint64(len(b)-k3) { // #nosec G115 -- len(b) >= k3 > 0
			return nil
		}
		var window []byte
		if wl > 0 {
			window = b[k3 : k3+int(wl)] // #nosec G115 -- at most len(b), checked above
		}
		b = b[k3+int(wl):] // #nosec G115 -- at most len(b), checked above
		in, out = in+di, out+do
		cps = append(cps, archive.Checkpoint{In: in, Out: out, Bits: bits, Window: window})
	}
	return cps
}
