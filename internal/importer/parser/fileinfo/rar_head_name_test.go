package fileinfo

import (
	"testing"

	"github.com/javi11/nzbparser"
)

func TestSubjectTextNeverCostsRarVolumeItsSuffix(t *testing.T) {
	rar4 := append([]byte("Rar!\x1a\x07\x00"), make([]byte, 64)...)
	for _, tc := range []struct {
		name, subject string
		data          []byte
		want          string
	}{
		{"first volume", "grp-movie.xvid.rar", rar4, "grp-movie.xvid.rar"},
		{"subtitles beside the set", "subs.rar", rar4, "subs.rar"},
		{"part scheme keeps its own name", "grp-movie.part01.rar", rar4, "grp-movie.part01.rar"},
		{"not a RAR file", "0b2d3c4e5f60718293a4b5c6d7e8f901.rar", []byte("\x1aE\xdf\xa3"), "Some.Movie.2011.DVDRip.XviD-GRP"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info := getFileInfo(&NzbFileWithFirstSegment{
				NzbFile:       &nzbparser.NzbFile{Filename: tc.subject},
				SubjectHeader: "Some.Movie.2011.DVDRip.XviD-GRP",
				First16KB:     tc.data,
			}, nil, "Some.Movie.2011.DVDRip.XviD-GRP")
			if info.Filename != tc.want {
				t.Fatalf("name = %q, want %q", info.Filename, tc.want)
			}
		})
	}
}
