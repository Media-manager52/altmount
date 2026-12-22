package importer

import (
	"context"
	"errors"
	"testing"

	"github.com/javi11/nntppool/v5"
	"github.com/javi11/nzbparser"

	"github.com/kipsilabs/altmount/internal/importer/multifile"
	"github.com/kipsilabs/altmount/internal/testsupport/fakepool"
)

func companionFile(name string, bytes int, ids ...string) nzbparser.NzbFile {
	f := nzbparser.NzbFile{Filename: name, Bytes: int64(bytes)}
	for i, id := range ids {
		f.Segments = append(f.Segments, nzbparser.NzbSegment{ID: id, Number: i + 1, Bytes: 1100})
	}
	return f
}

// A release whose film is gone but whose .nfo is still there used to be
// reported as finished, with a text file in it.
func TestPreParseFastFailRefusesAReleaseThatOnlyKeptItsNfo(t *testing.T) {
	client := fakepool.New()
	for _, id := range []string{"r0", "r1", "r2", "s0"} {
		client.SetBehavior(id, fakepool.SegmentBehavior{Err: nntppool.ErrArticleNotFound})
	}
	n := &nzbparser.Nzb{Files: []nzbparser.NzbFile{
		companionFile("film.2019.nfo", 4000, "n0"),
		companionFile("film.2019.sfv", 500, "v0"),
		companionFile("film.2019.part01.rar", 3000, "r0", "r1"),
		companionFile("film.2019.part02.rar", 3000, "r2"),
		companionFile("film.2019.sample.mkv", 1000, "s0"),
		companionFile("film.2019.par2", 1000, "p0"),
	}}
	cfg := pastEndConfig()
	off := false
	cfg.Par2Repair.RepairOnImport = &off
	proc := pastEndProcessor(client, cfg)
	if _, _, _, err := proc.preParseFastFail(context.Background(), n, cfg, 1, nil, nil); !errors.Is(err, multifile.ErrNoFilesProcessed) {
		t.Fatalf("err = %v, want ErrNoFilesProcessed", err)
	}
}

func TestOnlyCompanionsLeft(t *testing.T) {
	film := companionFile("film.mkv", 1<<30, "a")
	other := companionFile("other.mkv", 1<<30, "b")
	nfo := companionFile("film.nfo", 4000, "c")
	subs := companionFile("film.da.srt", 4000, "d")
	sample := companionFile("film-sample.mkv", 50<<20, "e")
	bigSample := companionFile("the.sample.2019.mkv", 1<<30, "f")
	unnamed := companionFile("3f2a9c", 1<<30, "g")
	bracketed := companionFile("[PRiVATE]-[x]-[newz[NZB].nfo]", 209, "i")
	volume := companionFile("Proof.2005.part01.rar", 100<<20, "j")
	embedded := companionFile("release.nzb", 4000, "k")
	par2 := companionFile("film.vol0+1.par2", 1000, "h")
	broken := func(idx ...int) map[int]struct{} {
		m := make(map[int]struct{})
		for _, i := range idx {
			m[i] = struct{}{}
		}
		return m
	}
	for _, tc := range []struct {
		name   string
		files  []nzbparser.NzbFile
		broken map[int]struct{}
		want   bool
	}{
		{"film gone, the rest left", []nzbparser.NzbFile{film, nfo, bracketed, subs, sample, par2}, broken(0), true},
		{"unnamed film gone", []nzbparser.NzbFile{unnamed, nfo}, broken(0), true},
		{"another film left", []nzbparser.NzbFile{film, other, nfo}, broken(0), false},
		{"something unnamed left", []nzbparser.NzbFile{film, unnamed}, broken(0), false},
		{"a film called sample left", []nzbparser.NzbFile{film, bigSample}, broken(0), false},
		{"a volume of a film called proof left", []nzbparser.NzbFile{film, volume}, broken(0), false},
		{"an embedded nzb left", []nzbparser.NzbFile{film, embedded}, broken(0), false},
		{"a film named as an .nfo left", []nzbparser.NzbFile{film, companionFile("other.mkv.nfo", 2<<30, "l")}, broken(0), false},
		{"only the .nfo gone", []nzbparser.NzbFile{film, nfo}, broken(1), false},
		{"nothing but companions, one gone", []nzbparser.NzbFile{nfo, subs}, broken(0), false},
	} {
		if onlyCompanionsLeft([]nzbparser.NzbFile{film, sample}, broken(0), false) {
			t.Fatal("a sample the user asked to keep was dismissed")
		}
		if got := onlyCompanionsLeft(tc.files, tc.broken, true); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestOnlyDescriptions(t *testing.T) {
	for _, tc := range []struct {
		paths []string
		want  bool
	}{
		{[]string{"/tv/show/show.nfo", "DIR:/tv/show"}, true},
		{[]string{"/tv/show/show.nfo", "/tv/show/show.mkv"}, false},
		{[]string{"/subs/show.da.srt"}, false},
		{[]string{"DIR:/tv/show"}, false},
		{nil, false},
	} {
		if got := onlyDescriptions(tc.paths); got != tc.want {
			t.Errorf("%v: got %v, want %v", tc.paths, got, tc.want)
		}
	}
}
