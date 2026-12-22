package validation

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/javi11/nntppool/v5"
)

func damagedPack() []FastFailFile {
	var files []FastFailFile
	for i := range 40 {
		files = append(files, FastFailFile{
			Filename: fmt.Sprintf("a.part%02d.rar", i), GroupKey: "a",
			Segments: makeTestSegments(fmt.Sprintf("a%02d", i), 50),
		})
	}
	return append(files,
		FastFailFile{Filename: "b.mkv", Segments: makeTestSegments("b", 50)},
		FastFailFile{Filename: "a.par2"})
}

// The probe's own find condemns its set without another question. A sweep that
// had to find it again asked for hundreds of articles, and with a small sample
// it often came back clean and let the damaged set through.
func TestFastFailMapDamageStartsFromWhatIsKnown(t *testing.T) {
	client := newScriptedStatClient(nil) // the sweep itself finds nothing missing
	results, err := FastFailMapDamage(context.Background(), damagedPack(), []string{"a07-13"},
		fastFailPoolManager{client: client}, 5, 64, 30*time.Second, nil, nil, true, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	for i, r := range results {
		if want := i < 40; r.Broken != want {
			t.Fatalf("results[%d].Broken = %v, want %v", i, r.Broken, want)
		}
	}
	if got := results[7].MissingSegmentIDs; len(got) != 1 || got[0] != "a07-13" {
		t.Fatalf("missing ids = %v, want the known one", got)
	}
	for i := range 40 {
		for _, seg := range makeTestSegments(fmt.Sprintf("a%02d", i), 50) {
			if n := client.callCount(seg.Id); n != 0 {
				t.Fatalf("%s was asked for %d times although its set was already lost", seg.Id, n)
			}
		}
	}
	if client.callCount("b-0") == 0 {
		t.Fatal("the undamaged file was not checked")
	}
}

// With a tolerance the extent of the damage decides, so a miss picked because
// it is one must not be added to the random sample.
func TestFastFailMapDamageIgnoresKnownMissesWhenDamageIsTolerated(t *testing.T) {
	client := newScriptedStatClient(nil)
	results, err := FastFailMapDamage(context.Background(), damagedPack(), []string{"b-13"},
		fastFailPoolManager{client: client}, 5, 64, 30*time.Second, nil, nil, false, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	for i, r := range results {
		if r.Broken {
			t.Fatalf("results[%d] is broken", i)
		}
	}
}

// Tolerance is for standalone files. One article gone inside an archive set
// loses the set, however small the sample that follows.
func TestFastFailMapDamageCondemnsASetDespiteTolerance(t *testing.T) {
	client := newScriptedStatClient(nil)
	results, err := FastFailMapDamage(context.Background(), damagedPack(), []string{"a07-13"},
		fastFailPoolManager{client: client}, 5, 64, 30*time.Second, nil, nil, false, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if !results[7].Broken || len(results[7].MissingSegmentIDs) != 1 || !results[8].Broken || results[40].Broken {
		t.Fatalf("results: hit volume %+v, sibling %+v, other file %+v", results[7], results[8], results[40])
	}
}

// Half a pack can be gone while the other half is fine. The sweep runs in
// chunks; one that is mostly misses used to be cut short as "dead" and then
// not be dead when all chunks were counted, which left no verdict at all.
func TestFastFailMapDamageFinishesAHalfDamagedPack(t *testing.T) {
	var files []FastFailFile
	outcomes := make(map[string][]error)
	slow := make(map[string]time.Duration)
	for i := range 80 {
		name := fmt.Sprintf("e%02d", i)
		files = append(files, FastFailFile{Filename: name + ".mkv", Segments: makeTestSegments(name, 1)})
		if i >= 40 && i < 52 {
			outcomes[name+"-0"] = []error{nntppool.ErrArticleNotFound}
		} else if i >= firstSweepChunk {
			slow[name+"-0"] = 100 * time.Millisecond
		}
	}
	client := newDelayedStatClient(outcomes, nil)
	client.alwaysDelay = slow
	results, err := FastFailCheckFiles(context.Background(), files, fastFailPoolManager{client: client}, 100, 64, 30*time.Second, nil, nil, true, time.Time{})
	if err != nil {
		t.Fatalf("err = %v, want a verdict", err)
	}
	for i, r := range results {
		if want := i >= 40 && i < 52; r.Broken != want {
			t.Fatalf("results[%d].Broken = %v, want %v", i, r.Broken, want)
		}
	}
}

// Once an article is known to be gone the first wave waits only briefly for
// the rest: they cannot make the release whole again.
func TestFastFailFirstWaveDoesNotWaitOutSlowAnswers(t *testing.T) {
	outcomes := make(map[string][]error)
	slow := make(map[string]time.Duration)
	for i, seg := range makeTestSegments("seg", probeFirstWave) {
		outcomes[seg.Id] = []error{nntppool.ErrArticleNotFound}
		if i >= 3 {
			slow[seg.Id] = 10 * time.Second
		}
	}
	client := newDelayedStatClient(outcomes, nil)
	client.alwaysDelay = slow
	start := time.Now()
	v, err := FastFailReleaseProbeVerdict(context.Background(), probeFile(probeFirstWave), fastFailPoolManager{client: client}, 100, 64, 30*time.Second, nil, time.Time{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !v.Missing || v.Dead || len(v.MissingIDs) != 3 {
		t.Fatalf("verdict = %+v, want damaged with three known misses", v)
	}
	if took := time.Since(start); took > firstWaveMissGrace+time.Second {
		t.Fatalf("took %v, want about %v", took, firstWaveMissGrace)
	}
}
