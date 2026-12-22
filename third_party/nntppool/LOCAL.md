# Local copy of nntppool v5.0.2

Upstream: github.com/javi11/nntppool/v5 v5.0.2 (without `cmd/`), unmodified except for:

- `expected_part.go` (new), `reader.go`, one line in `nntp.go`: `WithExpectedPart`. A provider that
  answers a message-ID with another post (valid yEnc CRC) counts as a miss, so the pool asks the next.
- `stat_truth.go` (new) and its call sites in `nntp.go`, `late_reply.go`:
  - A backup's "article exists" is proven by fetching the body until the backup has earned trust.
    Some answer 223 to STAT for articles they cannot deliver.
  - A main's hit in a sweep that expects misses is believed when a main with another storage says the
    same or when the body comes. A main caught in a false hit is doubted in ordinary checks too for 24 hours.
    Ordinary checks open with a main that was not caught.
  - After the first miss the remaining mains are asked about a STAT at once.
  - `WithSpreadStats` for sweeps that expect misses: all mains at once, one lookup per connection. A connection with
    such a lookup in flight takes nothing else, so playback does not queue behind it.
  - A provider that has been silent for long no longer keeps misses unconfirmed.
- `reader.go`: an article whose yEnc header and trailer arrive without any data between them counts as
  a miss, so the next provider is asked. The header callback waits for the first decoded byte.
- `reader_test.go`: the presize tests feed one payload byte along with the header.
- `stat_test.go`: the backup in the fallback test must be able to deliver.
