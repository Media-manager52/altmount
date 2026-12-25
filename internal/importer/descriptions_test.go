package importer

import (
	"context"
	"testing"
	"time"

	"github.com/javi11/nntppool/v5"
	"github.com/kipsilabs/altmount/internal/config"
	"github.com/kipsilabs/altmount/internal/importer/validation"
	metapb "github.com/kipsilabs/altmount/internal/metadata/proto"
	"github.com/kipsilabs/altmount/internal/testsupport/fakepool"
)

func TestDescriptionsAreCheckedBesideTheRelease(t *testing.T) {
	for name, tt := range map[string]struct {
		nfo    fakepool.SegmentBehavior
		broken bool
	}{
		"whole":     {},
		"gone":      {nfo: fakepool.SegmentBehavior{Err: nntppool.ErrArticleNotFound}, broken: true},
		"no answer": {nfo: fakepool.SegmentBehavior{Latency: 20 * time.Second}, broken: true},
	} {
		t.Run(name, func(t *testing.T) {
			client := fakepool.New()
			client.SetBehavior("nfo", tt.nfo)
			proc := &Processor{poolManager: processorTestPoolManager{client: client}, validationTimeout: 5 * time.Second}
			n := buildTestNzb([]testNzbFile{
				{name: "Film.nfo", segID: "nfo"},
				{name: "film.part01.rar", segID: "a1"},
				{name: "film.part02.rar", segID: "a2"},
			})
			cfg := config.DefaultConfig()
			cfg.Import.SegmentSamplePercentage = 100
			start := time.Now()
			broken, _, _, err := proc.preParseFastFail(context.Background(), n, cfg, 1, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, dropped := broken[0]; dropped != tt.broken || len(broken) > 1 {
				t.Fatalf("broken = %v, want the .nfo dropped: %v", broken, tt.broken)
			}
			if took := time.Since(start); took > 3*time.Second {
				t.Fatalf("the import waited %s for a description", took)
			}
		})
	}
}

// The film itself is judged as before.
func TestDescriptionsDoNotHideDamage(t *testing.T) {
	client := fakepool.New()
	client.SetBehavior("a2", fakepool.SegmentBehavior{Err: nntppool.ErrArticleNotFound})
	proc := &Processor{poolManager: processorTestPoolManager{client: client}, validationTimeout: time.Second}
	n := buildTestNzb([]testNzbFile{
		{name: "Film.nfo", segID: "nfo"},
		{name: "film.part01.rar", segID: "a1"},
		{name: "film.part02.rar", segID: "a2"},
	})
	cfg := config.DefaultConfig()
	cfg.Import.SegmentSamplePercentage = 100
	if _, _, _, err := proc.preParseFastFail(context.Background(), n, cfg, 1, nil, nil); err == nil {
		t.Fatal("a release whose only archive set is damaged passed")
	}
}

func TestASlowDescriptionDoesNotCostAnother(t *testing.T) {
	client := fakepool.New()
	client.SetBehavior("sfv", fakepool.SegmentBehavior{Latency: 20 * time.Second})
	proc := &Processor{poolManager: processorTestPoolManager{client: client}, validationTimeout: 5 * time.Second}
	n := buildTestNzb([]testNzbFile{{name: "Film.nfo", segID: "nfo"}, {name: "Film.sfv", segID: "sfv"}, {name: "Film.mkv", segID: "a1"}})
	broken, _, _, err := proc.preParseFastFail(context.Background(), n, config.DefaultConfig(), 1, nil, nil)
	if _, slow := broken[1]; err != nil || !slow || len(broken) != 1 {
		t.Fatalf("broken = %v, err = %v, want only the .sfv", broken, err)
	}
}

func TestAFilmNamedLikeADescriptionStaysInTheRelease(t *testing.T) {
	files := []validation.FastFailFile{
		{Filename: "Film.mkv.txt", Segments: make([]*metapb.SegmentData, 400)},
		{Filename: "Film.jpg", Segments: make([]*metapb.SegmentData, 1)},
	}
	if d := splitDescriptions(files); d != nil || len(files[0].Segments) != 400 {
		t.Fatal("the film was taken for a description")
	}
	only := []validation.FastFailFile{{Filename: "Film.nfo", Segments: make([]*metapb.SegmentData, 1)}}
	if d := splitDescriptions(only); d != nil || only[0].Segments == nil {
		t.Fatal("a release with nothing else must be judged as before")
	}
}

func TestACancelledImportIsNotADamagedOne(t *testing.T) {
	files := []validation.FastFailFile{
		{Filename: "Film.nfo", Segments: make([]*metapb.SegmentData, 1)},
		{Filename: "Film.mkv", Segments: make([]*metapb.SegmentData, 1)},
	}
	ctx, cancel := context.WithCancel(context.Background())
	d := splitDescriptions(files)
	d.start(ctx, func(ctx context.Context, _ []validation.FastFailFile) ([]validation.FastFailFileResult, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	cancel()
	if err := d.into(ctx, make([]validation.FastFailFileResult, 2)); err == nil {
		t.Fatal("no error")
	}
}
