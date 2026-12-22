package rar

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/javi11/rardecode/v2"
	altErrors "github.com/kipsilabs/altmount/internal/errors"
	"github.com/kipsilabs/altmount/internal/importer/filesystem"
	"github.com/kipsilabs/altmount/internal/importer/parser"
	"github.com/kipsilabs/altmount/internal/usenet"
	"golang.org/x/sync/errgroup"
)

// reorderedBase names the volumes of a reordered set. Like obfuscatedUnifiedBase
// it is only used while the set is read and never reaches the user.
const reorderedBase = "reordered_volume_set"

var errNoOwnNumber = errors.New("volume does not state its number")

var rar5Signature = []byte("Rar!\x1a\x07\x01\x00")

// rar5VolumeNumber reads the zero-based volume number a RAR 5 volume states
// about itself. It reports false for anything else, encrypted headers included.
func rar5VolumeNumber(head []byte) (int, bool) {
	rest, ok := bytes.CutPrefix(head, rar5Signature)
	if !ok || len(rest) < 4 {
		return 0, false
	}
	rest = rest[4:] // header CRC
	next := func() (v uint64, ok bool) {
		for shift := 0; shift < 63 && len(rest) > 0; shift += 7 {
			b := rest[0]
			rest = rest[1:]
			v |= uint64(b&0x7f) << shift
			if b < 0x80 {
				return v, true
			}
		}
		return 0, false
	}
	const (
		mainHeader = 1
		hasExtra   = 1
		hasData    = 2
		isVolume   = 1
		hasNumber  = 2
	)
	_, _ = next() // header size
	if kind, ok := next(); !ok || kind != mainHeader {
		return 0, false
	}
	flags, ok := next()
	if !ok {
		return 0, false
	}
	if flags&hasExtra != 0 {
		_, _ = next()
	}
	if flags&hasData != 0 {
		_, _ = next()
	}
	archive, ok := next()
	if !ok || archive&isVolume == 0 {
		return 0, false
	}
	if archive&hasNumber == 0 {
		return 0, true // only the first volume leaves the number out
	}
	number, ok := next()
	if !ok || number == 0 || number > 1<<20 {
		return 0, false
	}
	return int(number), true
}

// orderByOwnNumber names the volumes after the number each one states in its
// own header. Posters do mislabel volumes ("part02" holding volume 3) or number
// them at random on purpose; the data is complete, but following the names then
// fails. It acts only when the numbers are exactly 0..n-1, so a set with a gap
// or a duplicate is left alone and gives nil. An error means the numbers could
// not be read this time.
func (rh *rarProcessor) orderByOwnNumber(ctx context.Context, files []parser.ParsedFile, store usenet.SegmentStore) ([]parser.ParsedFile, error) {
	if rh.poolManager == nil || len(files) < 2 {
		return nil, nil
	}
	cfg := rh.configGetter()
	timeout := time.Duration(cfg.Import.ReadTimeoutSeconds) * time.Second
	if timeout == 0 {
		timeout = 5 * time.Minute
	}
	return orderByHeader(ctx, files, max(1, min(cfg.TotalProviderConnections(), len(files))), func(ctx context.Context, file parser.ParsedFile) ([]byte, error) {
		ufs := filesystem.NewUsenetFileSystem(ctx, rh.poolManager, []parser.ParsedFile{file}, 1, nil, timeout, store)
		f, err := ufs.Open(file.Filename)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		head := make([]byte, 64)
		n, err := io.ReadFull(f, head)
		if n > 0 {
			err = nil
		}
		return head[:n], err
	})
}

// OrderByOwnNumber is orderByOwnNumber for a set whose names already look incomplete.
func (rh *rarProcessor) OrderByOwnNumber(ctx context.Context, files []parser.ParsedFile) ([]parser.ParsedFile, error) {
	return rh.orderByOwnNumber(ctx, files, rh.newSegmentCache())
}

// isReordered reports whether the set was put in order by orderByHeader.
func isReordered(files []parser.ParsedFile) bool {
	return len(files) > 1 && files[0].Filename == canonicalVolumeName(reorderedBase, schemePart, 1)
}

// checkReorderedIsWhole demands every byte of every stored file. The names of a
// reordered set say nothing about how many volumes there should be or which ones
// belong together, so a missing last volume or a stray one must show here.
func checkReorderedIsWhole(files []rardecode.ArchiveFileInfo) error {
	for _, f := range files {
		if f.Compressed || f.TotalUnpackedSize <= 0 {
			continue
		}
		var packed int64
		for _, part := range f.Parts {
			packed += part.PackedSize
		}
		extra := packed - f.TotalUnpackedSize
		if extra < 0 || (extra > 0 && !f.AnyEncrypted) || extra >= 16*int64(len(f.Parts)+1) {
			return altErrors.NewNonRetryableError(fmt.Sprintf("RAR file %q is incomplete: the volumes hold %d of %d bytes", f.Name, packed, f.TotalUnpackedSize), nil)
		}
	}
	return nil
}

func orderByHeader(ctx context.Context, files []parser.ParsedFile, parallel int, read func(context.Context, parser.ParsedFile) ([]byte, error)) ([]parser.ParsedFile, error) {
	settled := func(err error) error {
		if errors.Is(err, errNoOwnNumber) || usenet.IsArticleNotFound(err) {
			return nil // the names are all there is to go by
		}
		return fmt.Errorf("read RAR volume number: %w", err)
	}
	numbers := make([]int, len(files))
	one := func(ctx context.Context, i int) error {
		head, err := read(ctx, files[i])
		if err != nil {
			return err
		}
		number, ok := rar5VolumeNumber(head)
		if !ok {
			return errNoOwnNumber
		}
		numbers[i] = number
		return nil
	}
	// One volume first: most sets that get here are RAR 4 or really damaged, and
	// those should cost one article and not one per volume.
	if err := one(ctx, 0); err != nil {
		return nil, settled(err)
	}
	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(parallel)
	for i := 1; i < len(files); i++ {
		group.Go(func() error {
			if err := groupCtx.Err(); err != nil {
				return err
			}
			return one(groupCtx, i)
		})
	}
	if err := group.Wait(); err != nil {
		return nil, settled(err)
	}
	ordered := make([]parser.ParsedFile, len(files))
	seen := make([]bool, len(files))
	for i, number := range numbers {
		if number >= len(files) || seen[number] {
			return nil, nil
		}
		seen[number] = true
		ordered[number] = files[i]
		ordered[number].Filename = canonicalVolumeName(reorderedBase, schemePart, number+1)
	}
	return ordered, nil
}
