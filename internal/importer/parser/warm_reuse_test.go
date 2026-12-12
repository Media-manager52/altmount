package parser

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/javi11/nntppool/v5"
	"github.com/javi11/nzbparser"
	"github.com/kipsilabs/altmount/internal/testsupport/fakepool"
)

func TestWarmReusesStoredArticles(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fp := fakepool.New()
		fp.SetDefaultBehavior(fakepool.SegmentBehavior{Bytes: []byte("new"), YEnc: nntppool.YEncMeta{FileSize: 3, PartSize: 3}})
		store := &recordingStore{puts: map[string][]byte{"e2-0": []byte("video"), "v3-2": []byte("tail")}}
		p := NewParser(newFakeFullPoolManager(fp), stormConfigGetter(4))
		p.SetSegmentStore(func() SegmentStore { return store })
		p.WarmFirstSegments(t.Context(), append(cleanVideos(), sevenZipVolumes()...))
		synctest.Wait()
		for id, want := range map[string]string{"e2-0": "video", "v3-2": "tail", "v3-3": "new"} {
			got, ok := store.Get(id)
			calls := fp.PerMessageCalls(id)
			expected := int64(0)
			if want == "new" {
				expected = 1
			}
			if !ok || string(got) != want || calls != expected {
				t.Errorf("%s bytes=%q provider calls=%d, want %q and %d", id, got, calls, want, expected)
			}
		}
	})
}

func TestFirstSegmentWarningOnlyForUnexpectedEmptyBody(t *testing.T) {
	fp := fakepool.New()
	fp.SetBehavior("seg-0", fakepool.SegmentBehavior{Err: nntppool.ErrArticleNotFound})
	fp.SetBehavior("seg-1", fakepool.SegmentBehavior{Bytes: []byte("part"), YEnc: nntppool.YEncMeta{FileName: "Movie.mkv", FileSize: 3500000, Part: 2, PartBegin: 1000000, PartSize: 1000000, Total: 4}})
	p := NewParser(newFakeFullPoolManager(fp), stormConfigGetter(2))
	var log bytes.Buffer
	p.log = slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelWarn}))
	files := append(cleanVideos(), fourSegmentFile(probeObfuscatedName), nzbparser.NzbFile{Subject: "unexpected", Segments: nzbparser.NzbSegments{{Number: 1, ID: "empty", Bytes: 100}}})
	heads, missing, err := p.fetchAllFirstSegments(t.Context(), files, nil, ParseOptions{})
	if err != nil || len(heads) != 4 {
		t.Fatal("unexpected parser result", err)
	}
	if _, ok := missing["seg-0"]; !ok {
		t.Fatal("missing article lost")
	}
	recovered := false
	for _, head := range heads {
		if head.FirstArticleMissingID == "seg-0" {
			recovered = true
		}
	}
	if !recovered {
		t.Fatal("header not recovered")
	}
	if n := strings.Count(log.String(), "First segment has no data"); n != 1 || !strings.Contains(log.String(), "unexpected") {
		t.Fatalf("expected one warning for an empty response, got %d: %s", n, log.String())
	}
}
