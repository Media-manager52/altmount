package nntppool

import (
	"bytes"
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// provenHits is how many backup hits in a row must have delivered a body
	// before the backup's word is taken without one.
	provenHits = 16
	// provenSpotCheck is how often a trusted backup is checked anyway.
	provenSpotCheck = 16
	// falseHitMemory is how long one false hit keeps every later hit suspect.
	falseHitMemory = 24 * time.Hour
)

// silentGrace and silentRun are how long, and over how many requests in a row, a
// provider must go without answering before a miss stops waiting for its
// opinion. silentGrace is a var so tests can shorten it.
var silentGrace = 15 * time.Minute

const silentRun = 8

// backupHedge is how long after the first miss a spread STAT waits for the
// other mains before it asks the backups too.
const backupHedge = 2 * time.Second

// silenceRecord tells a provider that is slow from one that is gone.
type silenceRecord struct {
	silent atomic.Bool // set while the fields below mean anything; spares end the lock

	mu          sync.Mutex
	since, last time.Time // first and latest unanswered request since the last answer
	run         int       // how many there were
}

// end records that the provider is talking.
func (s *silenceRecord) end() {
	if !s.silent.Load() {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.run = 0
	s.silent.Store(false)
}

// lasting counts a request the provider never answered and reports whether it
// has been silent for so long that nobody should wait for it. A long gap starts
// over: a provider nobody asked was not silent.
func (s *silenceRecord) lasting(now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.run == 0 || now.Sub(s.last) >= 15*time.Minute {
		s.since, s.run = now, 0
	}
	s.last = now
	s.run++
	s.silent.Store(true)
	return s.run >= silentRun && now.Sub(s.since) >= silentGrace
}

// hitRecord is how far a backup provider's "article exists" can be trusted.
// Some answer 223 to STAT (and 221 to HEAD) for articles whose BODY is a 430.
type hitRecord struct {
	proven    atomic.Int64 // hits in a row that delivered a body
	unchecked atomic.Int64 // hits taken on trust, for the spot check
	falseAt   atomic.Int64 // Unix nanoseconds of the last false hit; 0 = none
}

func (h *hitRecord) suspect(now time.Time) bool {
	at := h.falseAt.Load()
	return at != 0 && now.UnixNano()-at < int64(falseHitMemory)
}

func (h *hitRecord) needsProof(now time.Time) bool {
	if h.suspect(now) || h.proven.Load() < provenHits {
		return true
	}
	return h.unchecked.Add(1)%provenSpotCheck == 0
}

func (h *hitRecord) noteFalse(now time.Time) {
	h.proven.Store(0)
	h.falseAt.Store(now.UnixNano())
}

// statMessageID returns the "<id@host>" a STAT payload asks about, or nil when
// the payload is not a STAT by message-ID.
func statMessageID(payload []byte) []byte {
	if !isCheapCommand(payload) {
		return nil
	}
	open, end := bytes.IndexByte(payload, '<'), bytes.IndexByte(payload, '>')
	if open < 0 || end < open {
		return nil
	}
	return payload[open : end+1]
}

func isMiss(code int) bool { return code == 430 || code == 423 }

// statBackup asks one backup provider whether it has an article. A hit is
// proven by fetching the body until the backup has earned trust (see
// hitRecord); a hit whose body is a 430 is returned as that 430. A backup
// caught in a false hit is asked for the body at once. Backups are often
// metered, which is what the trust is for: an honest one pays for few bodies,
// and a dishonest one mostly answers 430, which costs nothing. window is the
// attempt window of the STAT, 0 for the provider's own.
func (c *Client) statBackup(ctx context.Context, g *providerGroup, id, payload []byte, ln Lane, window time.Duration) (resp Response, ok, cancelled bool) {
	claimed := false
	if !g.hits.suspect(time.Now()) {
		resp, ok, cancelled = c.tryGroupResilient(ctx, g, payload, nil, nil, ln, window, nil)
		// A sweep that expects misses is where a false hit does the harm, and
		// it asks about few articles, so there every hit is proven.
		if cancelled || !ok || resp.Err != nil || resp.StatusCode != 223 || !spreadStats(ctx) && !g.hits.needsProof(time.Now()) {
			return resp, ok, cancelled
		}
		claimed = true
	}
	body := append(append([]byte("BODY "), id...), "\r\n"...)
	// The widest window: a slow "no" is still the answer being asked for.
	resp, ok, cancelled = c.tryGroupResilient(ctx, g, body, nil, nil, ln, confirmWindow, nil)
	if cancelled || !ok || resp.Err != nil {
		return resp, ok, cancelled
	}
	switch {
	case resp.StatusCode == 222:
		if claimed { // without a claim it says nothing about the backup's word
			g.hits.proven.Add(1)
		}
		return Response{StatusCode: 223, Status: fmt.Sprintf("223 0 %s", id), Request: resp.Request}, true, false
	case isMiss(resp.StatusCode) && claimed:
		g.hits.noteFalse(time.Now())
	}
	return resp, ok, cancelled
}

// statAll asks several mains about an article at once: their answers are
// independent and a denial is slow to come. The first hit wins. Misses go into
// late like the replies it collects itself, and a provider that did not answer
// is left for confirmUnanswered. window is the attempt window, 0 for each
// provider's own. backups, if any, are asked once every main has answered or
// backupHedge after the first miss, so that a silent main cannot use up the
// caller's time before anyone asks them.
func (c *Client) statAll(
	ctx context.Context, groups, backups []*providerGroup, id, payload []byte, ln Lane, window time.Duration,
	skipHosts *[4]string, skipCount *int, late *lateReplies,
) (hit *Response, cancelled bool) {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	results := make(chan probeResult, len(groups)+len(backups))
	waiting := 0
	ask := func(gs []*providerGroup) {
		for _, g := range gs {
			if late.miss.covers(g) || hostSkipped(g.skipID, skipHosts, *skipCount) {
				continue
			}
			if g.isQuotaExceeded() {
				*late.lastErr = fmt.Errorf("%s: %w", g.name, ErrQuotaExceeded)
				continue
			}
			waiting++
			window := window
			if g.escalationSuppressed(time.Now()) {
				window = 0
			}
			go func() {
				var r probeResult
				if g.p.Backup {
					r.resp, r.ok, r.cancelled = c.statBackup(ctx, g, id, payload, ln, window)
				} else {
					r.resp, r.ok, r.cancelled = c.tryGroupResilient(ctx, g, payload, nil, nil, ln, window, nil)
				}
				r.g = g
				results <- r
			}()
		}
	}
	askBackups := func() {
		ask(backups)
		backups = nil
	}
	ask(groups)
	var hedge <-chan time.Time
	for {
		if waiting == 0 && !cancelled {
			askBackups()
		}
		if waiting == 0 {
			return nil, cancelled
		}
		var r probeResult
		select {
		case <-hedge:
			askBackups()
			continue
		case r = <-results:
			waiting--
		}
		switch {
		case r.cancelled:
			cancelled = true
		case !r.ok:
			keepErr(late.lastErr, r.resp)
			late.noteSpent(r.g, r.resp, r.ok)
		case r.resp.Err != nil:
			*late.lastErr = r.resp.Err
		case r.resp.StatusCode == 223:
			return &r.resp, false
		case isMiss(r.resp.StatusCode):
			r.g.resetEscalationBreaker()
			c.nextIdx.Add(1)
			late.miss.add(r.g)
			if r.g.skipID != "" && *skipCount < len(skipHosts) {
				skipHosts[*skipCount] = r.g.skipID
				*skipCount++
			}
			*late.lastMiss, *late.hasMiss = r.resp, true
			if hedge == nil {
				hedge = time.After(backupHedge)
			}
		case r.resp.StatusCode == 502:
			_ = c.RemoveProvider(r.g.name)
			if r.g.p.ReconnectDelay > 0 {
				c.scheduleReconnect(r.g)
			}
			*late.lastErr = fmt.Errorf("%s: %w", r.g.name, ErrServiceUnavailable)
		default:
			*late.lastErr = fmt.Errorf("%s: %w", r.g.name, &Error{Code: r.resp.StatusCode, Message: r.resp.Status})
		}
	}
}

// backupsFor returns the backups in the order retention gives them for an
// article of that date.
func (c *Client) backupsFor(date, now time.Time) []*providerGroup {
	backups := *c.backupGroups.Load()
	if date.IsZero() || len(backups) == 0 {
		return backups
	}
	order := retentionOrder(backups, date, now)
	if order == nil {
		return backups
	}
	ordered := make([]*providerGroup, len(order))
	for i, idx := range order {
		ordered[i] = backups[idx]
	}
	return ordered
}

// noteSpent records an attempt that ran out at the widest window, so that
// confirmUnanswered does not pay for the same silence again.
func (l *lateReplies) noteSpent(g *providerGroup, resp Response, ok bool) {
	at, expired := responseExpiry(resp.Err)
	if ok || !expired || at.Timeout < confirmWindow {
		return
	}
	if l.timedOut == nil {
		l.timedOut = make(map[*providerGroup]bool)
	}
	l.timedOut[g] = true
	g.noteEscalationFruitless(time.Now())
}

type spreadStatsKey struct{}

// WithSpreadStats makes STATs sent under ctx count against a connection's
// Inflight like a BODY does, instead of pipelining to StatInflight, and asks
// all main providers at once. A hit is answered from an index and pipelines
// well; a miss is a slow lookup, and replies come in order, so a handful of
// misses on one connection are answered one after the other. Use it for
// articles that are likely to be gone. They hold at most half of a provider's
// connections, so that somebody watching something finds a free one.
func WithSpreadStats(ctx context.Context) context.Context {
	return context.WithValue(ctx, spreadStatsKey{}, true)
}

func spreadStats(ctx context.Context) bool {
	on, _ := ctx.Value(spreadStatsKey{}).(bool)
	return on
}

// takesBodySlot reports whether the request is bounded by Inflight.
func (req *Request) takesBodySlot() bool {
	return req.spread || !isCheapCommand(req.Payload)
}
