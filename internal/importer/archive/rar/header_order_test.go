package rar

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/javi11/nntppool/v5"
	"github.com/javi11/rardecode/v2"
	"github.com/kipsilabs/altmount/internal/importer/parser"
	"github.com/kipsilabs/altmount/internal/peernet/archivehdr/archivetest"
)

func volumeHead(number int) []byte {
	b := archivetest.RAR5Volume(number, archivetest.File{Name: "m.mkv", Data: make([]byte, 200), SplitBefore: number > 0, SplitAfter: true, UnpackedSize: 1 << 20}).Data
	return b[:min(len(b), volumeHeadSize)]
}

func TestOrderByHeader(t *testing.T) {
	broken := errors.New("gone")
	for _, tc := range []struct {
		name    string
		numbers []int // by file; -1 = not RAR 5, -2 = unreadable
		want    bool
		reads   int64 // 0 = do not care
		wantErr bool
	}{
		{"shuffled", []int{2, 0, 3, 1}, true, 4, false},
		{"duplicate", []int{0, 1, 1, 3}, false, 0, false},
		{"gap", []int{0, 1, 3, 4}, false, 0, false},
		{"volume that is gone", []int{0, -3, 2, 1}, false, 0, false},
		{"provider failure", []int{0, -2, 2, 1}, false, 0, true},
		{"not RAR 5 costs one read", []int{-1, 0, 1, 2}, false, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var files []parser.ParsedFile
			byName := map[string]int{}
			for i, n := range tc.numbers {
				name := fmt.Sprintf("x.%d", i+10)
				byName[name] = n
				files = append(files, parser.ParsedFile{Filename: name, Size: int64(n)})
			}
			var reads atomic.Int64
			got, err := orderByHeader(context.Background(), files, "", 3, func(_ context.Context, f parser.ParsedFile) ([]byte, error) {
				reads.Add(1)
				switch n := byName[f.Filename]; n {
				case -1:
					return []byte("Rar!\x1a\x07\x00 old archive without a number in front"), nil
				case -2:
					return nil, broken
				case -3:
					return nil, fmt.Errorf("fetch: %w", nntppool.ErrArticleNotFound)
				default:
					return volumeHead(n), nil
				}
			})
			if (got != nil) != tc.want || (err != nil) != tc.wantErr {
				t.Fatalf("ordered = %v, err = %v, want %v and error %v", got != nil, err, tc.want, tc.wantErr)
			}
			if tc.reads != 0 && reads.Load() != tc.reads {
				t.Fatalf("read %d volumes, want %d", reads.Load(), tc.reads)
			}
			for i, f := range got {
				if f.Size != int64(i) {
					t.Fatalf("volume %d is in place %d", f.Size, i)
				}
				if want := canonicalVolumeName(reorderedBase, schemePart, i+1); f.Filename != want {
					t.Fatalf("name %q, want %q", f.Filename, want)
				}
			}
		})
	}
}

func TestReorderedSetMustBeWhole(t *testing.T) {
	file := func(encrypted bool, size int64, parts ...int64) rardecode.ArchiveFileInfo {
		f := rardecode.ArchiveFileInfo{Name: "m.mkv", TotalUnpackedSize: size, AnyEncrypted: encrypted}
		for _, p := range parts {
			f.Parts = append(f.Parts, rardecode.FilePartInfo{PackedSize: p})
		}
		return f
	}
	for _, tc := range []struct {
		name string
		file rardecode.ArchiveFileInfo
		ok   bool
	}{
		{"whole", file(false, 300, 100, 100, 100), true},
		{"last volume missing, 99.5 percent there", file(false, 20100, 10000, 10000), false},
		{"a stray volume", file(false, 300, 100, 100, 100, 100), false},
		{"encrypted with padding", file(true, 300, 112, 112, 80), true},
		{"encrypted and short", file(true, 300, 112, 112), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := checkReorderedIsWhole([]rardecode.ArchiveFileInfo{tc.file}); (err == nil) != tc.ok {
				t.Fatalf("err = %v, want ok = %v", err, tc.ok)
			}
		})
	}
}
