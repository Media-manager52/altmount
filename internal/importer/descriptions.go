package importer

import (
	"context"
	"time"

	"github.com/kipsilabs/altmount/internal/importer/validation"
)

// descriptionGrace is how long an import waits for the files that only
// describe a release once the release itself is known to be whole. A healthy
// article is answered long before; one that is gone takes a provider seconds.
// A var so tests can change it.
var descriptionGrace = 500 * time.Millisecond

// maxDescriptionSegments keeps a film that hides behind the name of a text
// file among the articles of the release.
const maxDescriptionSegments = 3

// describesRelease reports whether nothing can be played from the file, and
// nothing is missing without it.
func describesRelease(f validation.FastFailFile) bool {
	if len(f.Segments) > maxDescriptionSegments {
		return false
	}
	switch companionExt(f.Filename) {
	case ".nfo", ".sfv", ".txt", ".srr", ".md5":
		return true
	}
	return false
}

// descriptionCheck is the availability check of the files that describe a
// release. It runs beside the check of the release: indexers often list an
// .nfo whose article is long gone, and finding that among the articles of the
// film made the import map the whole film before it could start.
type descriptionCheck struct {
	files  []validation.FastFailFile
	index  []int
	done   chan descriptionResult
	cancel context.CancelFunc
}

type descriptionResult struct {
	n      int
	result validation.FastFailFileResult
}

// splitDescriptions takes the describing files out of files, which keep their
// places without segments. It returns nil, and changes nothing, when the
// release holds nothing else.
func splitDescriptions(files []validation.FastFailFile) *descriptionCheck {
	d := &descriptionCheck{cancel: func() {}}
	others := false
	for i, f := range files {
		if len(f.Segments) == 0 {
			continue
		}
		if !describesRelease(f) {
			others = true
			continue
		}
		d.files = append(d.files, f)
		d.index = append(d.index, i)
	}
	if !others || len(d.files) == 0 {
		return nil
	}
	d.done = make(chan descriptionResult, len(d.files))
	for _, i := range d.index {
		files[i].Segments = nil
	}
	return d
}

// start checks each file on its own in the background, so a slow answer about
// one does not cost another. Call stop when done.
func (d *descriptionCheck) start(ctx context.Context, check func(context.Context, []validation.FastFailFile) ([]validation.FastFailFileResult, error)) {
	if d == nil {
		return
	}
	ctx, d.cancel = context.WithCancel(ctx)
	for n := range d.files {
		go func() {
			result := validation.FastFailFileResult{Broken: true}
			if results, err := check(ctx, d.files[n:n+1]); err == nil && len(results) == 1 {
				result = results[0]
			}
			d.done <- descriptionResult{n, result}
		}()
	}
}

func (d *descriptionCheck) stop() {
	if d != nil {
		d.cancel()
	}
}

// into adds the outcome to results, which are index-aligned with the files of
// the release. A file nobody answered for in time is left out of the import
// like a missing one: fetching it would hold the film for as long again.
func (d *descriptionCheck) into(ctx context.Context, results []validation.FastFailFileResult) error {
	if d == nil {
		return nil
	}
	defer d.cancel()
	for _, i := range d.index {
		results[i] = validation.FastFailFileResult{Broken: true}
	}
	grace := time.NewTimer(descriptionGrace)
	defer grace.Stop()
	for range d.files {
		select {
		case found := <-d.done:
			results[d.index[found.n]] = found.result
		case <-grace.C:
			return ctx.Err()
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return ctx.Err()
}
