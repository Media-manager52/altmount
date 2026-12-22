# Local copy of nntppool v5.0.2

Upstream: github.com/javi11/nntppool/v5 v5.0.2 (without `cmd/`), unmodified except for:

- `expected_part.go` (new), `reader.go`, one line in `nntp.go`: `WithExpectedPart`. A provider that
  answers a message-ID with another post (valid yEnc CRC) counts as a miss, so the pool asks the next.
- `stat_truth.go` (new) and its call sites in `nntp.go`, `late_reply.go`:
  - A backup's "article exists" is proven by fetching the body until the backup has earned trust.
    Some answer 223 to STAT for articles they cannot deliver.
  - After the first miss the remaining mains are asked about a STAT at once.
  - `WithSpreadStats` for sweeps that expect misses: all mains at once, one lookup per connection.
  - A provider that has been silent for long no longer keeps misses unconfirmed.
- `stat_test.go`: the backup in the fallback test must be able to deliver.
