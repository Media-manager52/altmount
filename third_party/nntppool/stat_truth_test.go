package nntppool

import (
	"bytes"
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	missing     = "430 no such article"
	articleBody = "body" // answered with a real yEnc article
	hang        = "hang" // never answered
	hollow      = "222 0 <x@h>\r\n=ybegin part=2 total=2 line=128 size=9000 name=x.bin\r\n=ypart begin=8001 end=9000\r\n=yend size=1000 part=2 pcrc32=1a25a1ba\r\n."
)

// truthServer is a provider whose STAT and BODY answers are set separately.
type truthServer struct {
	stat, body string
	delay      time.Duration
	statDelay  time.Duration // for STAT alone

	mu   sync.Mutex
	cmds []string
}

func (s *truthServer) set(stat, body string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stat, s.body = stat, body
}

func (s *truthServer) count(prefix string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, c := range s.cmds {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func (s *truthServer) factory() ConnFactory {
	return func(context.Context) (net.Conn, error) {
		client, server := net.Pipe()
		go func() {
			defer func() { _ = server.Close() }()
			_, _ = server.Write([]byte("200 ready\r\n"))
			buf := make([]byte, 4096)
			for {
				n, err := server.Read(buf)
				if err != nil {
					return
				}
				cmd := strings.TrimRight(string(buf[:n]), "\r\n")
				if strings.HasPrefix(cmd, "DATE") {
					_, _ = server.Write([]byte("111 20240101000000\r\n"))
					continue
				}
				s.mu.Lock()
				s.cmds = append(s.cmds, cmd)
				reply, delay := s.stat, s.delay+s.statDelay
				if strings.HasPrefix(cmd, "BODY") {
					reply, delay = s.body, s.delay
				}
				s.mu.Unlock()
				time.Sleep(delay)
				switch reply {
				case hang:
				case articleBody:
					_, _ = server.Write(yencSinglePart(bytes.Repeat([]byte("X"), 64), "x.bin"))
				default:
					_, _ = server.Write([]byte(reply + "\r\n"))
				}
			}
		}()
		return client, nil
	}
}

func truthPool(t *testing.T, providers ...Provider) *Client {
	t.Helper()
	for i := range providers {
		providers[i].Connections = 1
		if providers[i].AttemptTimeout == 0 {
			providers[i].AttemptTimeout = 300 * time.Millisecond
		}
	}
	c, err := NewClient(context.Background(), providers, WithDispatchStrategy(DispatchFIFO))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

const exists = "223 0 <x@h>"

func TestStatDoesNotBelieveABackupThatCannotDeliver(t *testing.T) {
	main := &truthServer{stat: missing, body: missing}
	backup := &truthServer{stat: exists, body: missing}
	c := truthPool(t,
		Provider{Host: "main:1", Factory: main.factory()},
		Provider{Host: "backup:1", Factory: backup.factory(), Backup: true})

	for range 3 {
		if _, err := c.Exists(context.Background(), Req{MessageID: "x@h"}); !errors.Is(err, ErrArticleNotFound) {
			t.Fatalf("err = %v, want ErrArticleNotFound", err)
		}
	}
	// Once caught, the backup is asked for the body straight away.
	if s, b := backup.count("STAT"), backup.count("BODY"); s != 1 || b != 3 {
		t.Fatalf("backup got %d STAT and %d BODY, want 1 and 3", s, b)
	}

	backup.set(exists, articleBody)
	res, err := c.Exists(context.Background(), Req{MessageID: "x@h"})
	if err != nil || res.Provider != "backup:1" {
		t.Fatalf("res = %+v err = %v, want a hit at the backup", res, err)
	}
}

func TestStatTrustsABackupThatDelivers(t *testing.T) {
	main := &truthServer{stat: missing}
	backup := &truthServer{stat: exists, body: articleBody}
	c := truthPool(t,
		Provider{Host: "main:1", Factory: main.factory()},
		Provider{Host: "backup:1", Factory: backup.factory(), Backup: true})

	const total = provenHits + 3*provenSpotCheck
	for range total {
		if _, err := c.Exists(context.Background(), Req{MessageID: "x@h"}); err != nil {
			t.Fatal(err)
		}
	}
	if got, want := backup.count("BODY"), provenHits+3; got != want {
		t.Fatalf("backup served %d bodies for %d checks, want %d", got, total, want)
	}
}

func TestStatAsksTheNextBackupAfterAMiss(t *testing.T) {
	main := &truthServer{stat: missing}
	first := &truthServer{stat: exists, body: missing}
	second := &truthServer{stat: exists, body: articleBody}
	c := truthPool(t,
		Provider{Host: "main:1", Factory: main.factory()},
		Provider{Host: "b1:1", Factory: first.factory(), Backup: true},
		Provider{Host: "b2:1", Factory: second.factory(), Backup: true})
	res, err := c.Exists(context.Background(), Req{MessageID: "x@h"})
	if err != nil || res.Provider != "b2:1" {
		t.Fatalf("res = %+v err = %v, want a hit at the second backup", res, err)
	}
}

func TestStatAsksTheOtherMainsAtOnce(t *testing.T) {
	const delay = 150 * time.Millisecond
	servers := make([]*truthServer, 4)
	providers := make([]Provider, 4)
	for i, host := range []string{"a:1", "b:1", "c:1", "d:1"} {
		servers[i] = &truthServer{stat: missing, delay: delay}
		providers[i] = Provider{Host: host, Factory: servers[i].factory(), AttemptTimeout: 2 * time.Second}
	}
	c := truthPool(t, providers...)
	start := time.Now()
	if _, err := c.Exists(context.Background(), Req{MessageID: "x@h"}); !errors.Is(err, ErrArticleNotFound) {
		t.Fatalf("err = %v, want ErrArticleNotFound", err)
	}
	if took := time.Since(start); took > 3*delay {
		t.Errorf("took %v, want about %v", took, 2*delay)
	}
	for i, s := range servers {
		if s.count("STAT") != 1 {
			t.Errorf("provider %d got %d STATs, want 1", i, s.count("STAT"))
		}
	}

	servers[3].set(exists, articleBody)
	res, err := c.Exists(context.Background(), Req{MessageID: "x@h"})
	if err != nil || res.Provider != "d:1" {
		t.Fatalf("res = %+v err = %v, want a hit at the last main", res, err)
	}
}

func TestStatOutageIsNotAMiss(t *testing.T) {
	oldWindow := confirmWindow
	confirmWindow = 40 * time.Millisecond
	t.Cleanup(func() { confirmWindow = oldWindow })
	for _, tc := range []struct {
		name          string
		quiet         string // which provider never answers
		group         string // storage group the mains share
		wantUndecided bool
	}{
		{"second main", "b:1", "", true},
		{"first main", "a:1", "", true},
		{"backup", "z:1", "", true},
		{"same storage as one that answered", "b:1", "shared", false},
		{"nobody", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var ps []Provider
			servers := map[string]*truthServer{}
			for _, host := range []string{"a:1", "b:1", "z:1"} {
				s := &truthServer{stat: missing, body: missing}
				if host == tc.quiet {
					s.stat, s.body = hang, hang
				}
				servers[host] = s
				p := Provider{Host: host, Factory: s.factory(), Backup: host == "z:1", AttemptTimeout: 30 * time.Millisecond}
				if !p.Backup {
					p.StorageGroup = tc.group
				}
				ps = append(ps, p)
			}
			c := truthPool(t, ps...)
			ask := func() error {
				_, err := c.Exists(context.Background(), Req{MessageID: "x@h"})
				return err
			}
			err := ask()
			if got := errors.Is(err, ErrArticleUnconfirmed); got != tc.wantUndecided {
				t.Fatalf("err = %v, undecided = %v, want %v", err, got, tc.wantUndecided)
			}
			if got := errors.Is(err, ErrArticleNotFound); got == tc.wantUndecided {
				t.Fatalf("err = %v, not found = %v", err, got)
			}
			if !tc.wantUndecided {
				return
			}

			// A provider that has been gone for long no longer holds verdicts up,
			// but a few unanswered requests far apart do not mean that.
			old := silentGrace
			silentGrace = time.Nanosecond
			for range silentRun - 2 {
				if err := ask(); !errors.Is(err, ErrArticleUnconfirmed) {
					t.Fatalf("after a short run err = %v, want ErrArticleUnconfirmed", err)
				}
			}
			err = ask()
			silentGrace = old
			if !errors.Is(err, ErrArticleNotFound) {
				t.Fatalf("after the grace period err = %v, want ErrArticleNotFound", err)
			}

			// An answer starts the grace period over.
			servers[tc.quiet].set(missing, missing)
			if err := ask(); !errors.Is(err, ErrArticleNotFound) {
				t.Fatalf("back again: err = %v, want ErrArticleNotFound", err)
			}
			servers[tc.quiet].set(hang, hang)
			if err := ask(); !errors.Is(err, ErrArticleUnconfirmed) {
				t.Fatalf("second outage: err = %v, want ErrArticleUnconfirmed", err)
			}
		})
	}
}

func TestBodyTriesEveryProviderThatClaimsTheArticle(t *testing.T) {
	first := &truthServer{stat: missing, body: missing}
	liar := &truthServer{stat: exists, body: missing}
	holder := &truthServer{stat: exists, body: articleBody, delay: 30 * time.Millisecond}
	c := truthPool(t,
		Provider{Host: "a:1", Factory: first.factory()},
		Provider{Host: "b:1", Factory: liar.factory()},
		Provider{Host: "c:1", Factory: holder.factory()})
	body, err := c.Fetch(context.Background(), Req{MessageID: "x@h"})
	if err != nil {
		t.Fatal(err)
	}
	if body.BytesDecoded != 64 {
		t.Fatalf("decoded %d bytes, want 64", body.BytesDecoded)
	}
}

// A silent main must not keep a spread STAT from the backup that has the
// article until the caller's time is up.
func TestSpreadStatAsksBackupsDespiteASilentMain(t *testing.T) {
	c := truthPool(t,
		Provider{Host: "a:1", Factory: (&truthServer{stat: missing}).factory()},
		Provider{Host: "b:1", Factory: (&truthServer{stat: hang}).factory()},
		Provider{Host: "z:1", Factory: (&truthServer{stat: exists, body: articleBody}).factory(), Backup: true})
	ctx, cancel := context.WithTimeout(WithSpreadStats(context.Background()), 5*time.Second)
	defer cancel()
	res, err := c.Exists(ctx, Req{MessageID: "x@h"})
	if err != nil || res.Provider != "z:1" {
		t.Fatalf("res = %+v err = %v, want a hit at the backup", res, err)
	}
}

// Replies on one connection come in order, so slow lookups must not share one.
func TestSpreadStatsUseSeparateConnections(t *testing.T) {
	const delay = 200 * time.Millisecond
	ids := []string{"1@h", "2@h", "3@h", "4@h"}
	sweep := func(ctx context.Context, inflight, warm int) time.Duration {
		s := &truthServer{stat: missing, delay: delay}
		c, err := NewClient(context.Background(), []Provider{{Host: "a:1", Factory: s.factory(),
			Connections: 4, MinConnections: warm, Inflight: inflight, StatInflight: 100, AttemptTimeout: 5 * time.Second}})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
		time.Sleep(50 * time.Millisecond) // connections up
		start := time.Now()
		for r := range c.ExistsMany(ctx, ids, ManyOptions{}) {
			if !errors.Is(r.Err, ErrArticleNotFound) {
				t.Fatalf("%s: err = %v", r.MessageID, r.Err)
			}
		}
		return time.Since(start)
	}
	// Four lookups on the two connections a sweep may hold, also at a provider
	// that lets a connection carry several bodies.
	for _, inflight := range []int{1, 10} {
		for _, warm := range []int{0, 1, 4} {
			if took := sweep(WithSpreadStats(context.Background()), inflight, warm); took > 2*delay+delay/2 {
				t.Errorf("inflight %d, %d warm: spread sweep took %v, want about %v", inflight, warm, took, 2*delay)
			}
		}
	}
}

// A spread sweep asks every main at the widest window straight away, so a
// silent one must not be waited for a second time.
func TestSpreadStatDoesNotWaitTwiceForASilentProvider(t *testing.T) {
	oldWindow := confirmWindow
	confirmWindow = 300 * time.Millisecond
	t.Cleanup(func() { confirmWindow = oldWindow })
	answers := &truthServer{stat: missing}
	silent := &truthServer{stat: hang}
	c := truthPool(t,
		Provider{Host: "a:1", Factory: answers.factory(), AttemptTimeout: 50 * time.Millisecond},
		Provider{Host: "b:1", Factory: silent.factory(), AttemptTimeout: 50 * time.Millisecond})
	start := time.Now()
	_, err := c.Exists(WithSpreadStats(context.Background()), Req{MessageID: "x@h"})
	if !errors.Is(err, ErrArticleUnconfirmed) {
		t.Fatalf("err = %v, want ErrArticleUnconfirmed", err)
	}
	if took := time.Since(start); took > confirmWindow+confirmWindow/2 {
		t.Fatalf("took %v, want about %v", took, confirmWindow)
	}
	if n := silent.count("STAT"); n != 1 {
		t.Fatalf("silent provider got %d STATs, want 1", n)
	}

	// Another provider that has the article ends the wait, once it has proven
	// what nobody else confirms.
	answers.set(exists, articleBody)
	start = time.Now()
	if _, err := c.Exists(WithSpreadStats(context.Background()), Req{MessageID: "x@h"}); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > secondOpinion+confirmWindow/2 {
		t.Fatalf("a hit took %v although a provider answered at once", took)
	}
}

// Abandoned lookups keep their place until they have drained, and then give it
// back.
func TestSpreadStatsReturnTheirPlaces(t *testing.T) {
	s := &truthServer{stat: missing, delay: 20 * time.Millisecond}
	c, err := NewClient(context.Background(), []Provider{{Host: "a:1", Factory: s.factory(), Connections: 4, Inflight: 1}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	g := (*c.mainGroups.Load())[0]
	var wg sync.WaitGroup
	for i := range 60 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(WithSpreadStats(context.Background()), time.Duration(i)*3*time.Millisecond)
			defer cancel()
			_, _ = c.Exists(ctx, Req{MessageID: "x@h"})
			if held := len(g.spreadSem); held > 2 {
				t.Errorf("%d places held, want at most half of 4 connections", held)
			}
		}()
	}
	wg.Wait()
	for deadline := time.Now().Add(5 * time.Second); len(g.spreadSem) != 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%d places were never given back", len(g.spreadSem))
		}
	}
}

func TestSilenceRecord(t *testing.T) {
	var s silenceRecord
	at := time.Now()
	ask := func(after time.Duration) bool { at = at.Add(after); return s.lasting(at) }
	ask(0)
	// Twenty minutes nobody asked, then a burst during a hiccup.
	ask(20 * time.Minute)
	for range 2 * silentRun {
		if ask(time.Second) {
			t.Fatal("a hiccup after an idle spell counted as a lasting outage")
		}
	}
	for range 3 {
		ask(6 * time.Minute)
	}
	if !ask(time.Minute) {
		t.Fatal("many unanswered requests over eighteen minutes are a lasting outage")
	}
	s.end()
	if ask(time.Minute) {
		t.Fatal("an answer must start the count over")
	}
}

// Bodies a suspect backup delivers without having claimed anything say nothing
// about its word, so it starts from nothing once the false hit is forgotten.
func TestSuspectBackupEarnsNoTrust(t *testing.T) {
	backup := &truthServer{stat: exists, body: missing}
	c := truthPool(t,
		Provider{Host: "main:1", Factory: (&truthServer{stat: missing}).factory()},
		Provider{Host: "backup:1", Factory: backup.factory(), Backup: true})
	g := (*c.backupGroups.Load())[0]
	ask := func() { _, _ = c.Exists(context.Background(), Req{MessageID: "x@h"}) }
	ask()
	backup.set(exists, articleBody)
	for range provenHits + 1 {
		ask()
	}
	if n := g.hits.proven.Load(); n != 0 {
		t.Fatalf("proven = %d after unclaimed bodies, want 0", n)
	}
}

// A false hit comes faster than the honest mains' denials, so being first must
// not be enough.
func TestSpreadStatDoesNotBelieveOneMainThatCannotDeliver(t *testing.T) {
	honest := &truthServer{stat: missing, body: missing, delay: 100 * time.Millisecond}
	liar := &truthServer{stat: exists, body: missing}
	c := truthPool(t,
		Provider{Host: "honest:1", Factory: honest.factory(), AttemptTimeout: 2 * time.Second},
		Provider{Host: "liar:1", Factory: liar.factory(), AttemptTimeout: 2 * time.Second})
	sweep := WithSpreadStats(context.Background())
	if _, err := c.Exists(sweep, Req{MessageID: "x@h"}); !errors.Is(err, ErrArticleNotFound) {
		t.Fatalf("err = %v, want ErrArticleNotFound", err)
	}
	if n := liar.count("BODY"); n != 1 {
		t.Fatalf("liar got %d BODYs, want 1", n)
	}

	// Now that it is caught, its word is doubted in ordinary checks too,
	// whichever provider they happen to ask first.
	for range 4 {
		if _, err := c.Exists(context.Background(), Req{MessageID: "x@h"}); !errors.Is(err, ErrArticleNotFound) {
			t.Fatalf("ordinary check: err = %v, want ErrArticleNotFound", err)
		}
	}

	liar.set(exists, articleBody)
	if res, err := c.Exists(sweep, Req{MessageID: "x@h"}); err != nil || res.Provider != "liar:1" {
		t.Fatalf("res = %+v err = %v, want a hit once it delivers", res, err)
	}
}

func TestSuspectMainAskedFirstNeedsASecondOpinion(t *testing.T) {
	liar := &truthServer{stat: exists, body: missing}
	honest := &truthServer{stat: missing, body: missing}
	c := truthPool(t,
		Provider{Host: "liar:1", Factory: liar.factory()},
		Provider{Host: "honest:1", Factory: honest.factory()})
	ask := func() error {
		_, err := c.Exists(context.Background(), Req{MessageID: "x@h"})
		return err
	}
	if err := ask(); err != nil {
		t.Fatalf("a main nobody has caught: err = %v, want a hit", err)
	}
	(*c.mainGroups.Load())[0].hits.noteFalse(time.Now())
	if err := ask(); !errors.Is(err, ErrArticleNotFound) {
		t.Fatalf("a main caught before: err = %v, want ErrArticleNotFound", err)
	}
	bodies := liar.count("BODY")
	honest.set(exists, articleBody)
	if err := ask(); err != nil {
		t.Fatalf("seconded hit: err = %v", err)
	}
	if n := liar.count("BODY") + honest.count("BODY"); n != bodies {
		t.Fatalf("a seconded hit cost %d bodies, want none", n-bodies)
	}
}

// A sweep over a whole release must not pay for a second lookup per article
// because one of the mains was caught once.
func TestStatOpensWithAMainThatWasNotCaught(t *testing.T) {
	liar := &truthServer{stat: exists, body: missing}
	honest := &truthServer{stat: exists, body: articleBody}
	c := truthPool(t,
		Provider{Host: "liar:1", Factory: liar.factory()},
		Provider{Host: "honest:1", Factory: honest.factory()})
	mains := *c.mainGroups.Load()
	mains[0].hits.noteFalse(time.Now())
	for range 5 {
		if res, err := c.Exists(context.Background(), Req{MessageID: "x@h"}); err != nil || res.Provider != "honest:1" {
			t.Fatalf("res = %+v err = %v, want a hit at the honest main", res, err)
		}
	}
	if n := liar.count(""); n != 0 {
		t.Fatalf("the caught main was asked %d times, want none", n)
	}
	// With every main caught, dispatch keeps its own order.
	mains[1].hits.noteFalse(time.Now())
	if _, err := c.Exists(context.Background(), Req{MessageID: "x@h"}); err != nil {
		t.Fatalf("two caught mains that agree: err = %v, want a hit", err)
	}
	if liar.count("STAT") != 1 || liar.count("BODY")+honest.count("BODY") != 0 {
		t.Fatal("want one STAT at the first main and no bodies")
	}
}

// Where the mains agree a sweep must cost no bodies and no waiting.
func TestSpreadStatBelievesTwoMainsThatAgree(t *testing.T) {
	a := &truthServer{stat: exists, body: articleBody}
	b := &truthServer{stat: exists, body: articleBody}
	c := truthPool(t,
		Provider{Host: "a:1", Factory: a.factory()},
		Provider{Host: "b:1", Factory: b.factory()})
	start := time.Now()
	for range 5 {
		if _, err := c.Exists(WithSpreadStats(context.Background()), Req{MessageID: "x@h"}); err != nil {
			t.Fatal(err)
		}
	}
	if took := time.Since(start); took > secondOpinion {
		t.Errorf("five hits took %v", took)
	}
	if n := a.count("BODY") + b.count("BODY"); n != 0 {
		t.Errorf("got %d BODYs, want none", n)
	}
}

func TestSpreadStatBelievesTheOnlyMain(t *testing.T) {
	s := &truthServer{stat: exists, body: articleBody}
	c := truthPool(t, Provider{Host: "a:1", Factory: s.factory()})
	if _, err := c.Exists(WithSpreadStats(context.Background()), Req{MessageID: "x@h"}); err != nil {
		t.Fatal(err)
	}
	if n := s.count("BODY"); n != 0 {
		t.Errorf("got %d BODYs, want none", n)
	}
}

// A proof that gets no answer is no answer, not a miss and not a hit.
func TestUnansweredProofIsUnconfirmed(t *testing.T) {
	oldWindow := confirmWindow
	confirmWindow = 300 * time.Millisecond
	t.Cleanup(func() { confirmWindow = oldWindow })
	c := truthPool(t,
		Provider{Host: "honest:1", Factory: (&truthServer{stat: missing}).factory()},
		Provider{Host: "mute:1", Factory: (&truthServer{stat: exists, body: hang}).factory()})
	_, err := c.Exists(WithSpreadStats(context.Background()), Req{MessageID: "x@h"})
	if err == nil || errors.Is(err, ErrArticleNotFound) {
		t.Fatalf("err = %v, want an unconfirmed answer", err)
	}
}

// Two accounts on one storage repeat each other's stale index, so they do not
// vouch for each other; where all mains are one storage nobody can, and a hit
// is taken as it always was.
func TestSecondOpinionMustComeFromAnotherStorage(t *testing.T) {
	stale := func() ConnFactory { return (&truthServer{stat: exists, body: missing}).factory() }
	honest := &truthServer{stat: missing, body: missing, delay: 50 * time.Millisecond}
	c := truthPool(t,
		Provider{Host: "a:1", StorageGroup: "one", Factory: stale()},
		Provider{Host: "b:1", StorageGroup: "one", Factory: stale()},
		Provider{Host: "c:1", Factory: honest.factory()})
	if _, err := c.Exists(WithSpreadStats(context.Background()), Req{MessageID: "x@h"}); !errors.Is(err, ErrArticleNotFound) {
		t.Fatalf("err = %v, want ErrArticleNotFound", err)
	}

	// One server on two ports is one storage as well.
	c = truthPool(t,
		Provider{Host: "a:119", Factory: stale()},
		Provider{Host: "a:563", Factory: stale()},
		Provider{Host: "c:1", Factory: honest.factory()})
	if _, err := c.Exists(WithSpreadStats(context.Background()), Req{MessageID: "x@h"}); !errors.Is(err, ErrArticleNotFound) {
		t.Fatalf("two ports: err = %v, want ErrArticleNotFound", err)
	}

	only := &truthServer{stat: exists, body: articleBody}
	c = truthPool(t,
		Provider{Host: "a:1", StorageGroup: "one", Factory: only.factory()},
		Provider{Host: "b:1", StorageGroup: "one", Factory: only.factory()})
	if _, err := c.Exists(WithSpreadStats(context.Background()), Req{MessageID: "x@h"}); err != nil {
		t.Fatal(err)
	}
	if n := only.count("BODY"); n != 0 {
		t.Fatalf("got %d BODYs, want none", n)
	}
}

// Being the only provider whose retention reaches the article does not make a
// caught one honest.
func TestSuspectMainLeftAloneByRetentionIsProven(t *testing.T) {
	liar := &truthServer{stat: exists, body: missing}
	c := truthPool(t,
		Provider{Host: "short:1", MaxArticleAge: 240 * time.Hour, StrictMaxAge: true, Factory: (&truthServer{stat: exists, body: articleBody}).factory()},
		Provider{Host: "liar:1", Factory: liar.factory()})
	(*c.mainGroups.Load())[1].hits.noteFalse(time.Now())
	old := Req{MessageID: "x@h", ArticleDate: time.Now().Add(-1000 * 24 * time.Hour)}
	for name, ctx := range map[string]context.Context{"ordinary": context.Background(), "sweep": WithSpreadStats(context.Background())} {
		if _, err := c.Exists(ctx, old); !errors.Is(err, ErrArticleNotFound) {
			t.Errorf("%s: err = %v, want ErrArticleNotFound", name, err)
		}
	}
}

// A body somebody is waiting for must wake a cold connection rather than queue
// behind a slow lookup on a warm one that could carry both.
func TestPlaybackDoesNotQueueBehindASpreadStat(t *testing.T) {
	const delay = time.Second
	s := &truthServer{stat: missing, body: articleBody, statDelay: delay}
	c, err := NewClient(context.Background(), []Provider{{Host: "a:1", Factory: s.factory(),
		Connections: 2, Inflight: 10, StatInflight: 100, AttemptTimeout: 5 * time.Second}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	go func() { _, _ = c.Exists(WithSpreadStats(context.Background()), Req{MessageID: "x@h"}) }()
	time.Sleep(100 * time.Millisecond) // the lookup is on the wire
	start := time.Now()
	if _, err := c.Fetch(context.Background(), Req{MessageID: "y@h", Lane: LanePriority}); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > delay/2 {
		t.Fatalf("the body took %v", took)
	}
}

func TestRawStatWithExtraSpaceDoesNotPanic(t *testing.T) {
	c := truthPool(t,
		Provider{Host: "a:1", Factory: (&truthServer{stat: exists, body: missing}).factory()},
		Provider{Host: "b:1", Factory: (&truthServer{stat: missing}).factory()})
	(*c.mainGroups.Load())[0].hits.noteFalse(time.Now())
	<-c.Send(context.Background(), SendReq{Payload: []byte("STAT  <x@h>\r\n")})
}

// A caught main's hit that arrives late is no better than one in time.
func TestLateHitFromASuspectMainIsNoAnswer(t *testing.T) {
	c := truthPool(t, Provider{Host: "a:1", Factory: (&truthServer{stat: exists}).factory()})
	g := (*c.mainGroups.Load())[0]
	collect := func() bool {
		var lastErr error
		l := &lateReplies{miss: &missSet{}, lastMiss: &Response{}, hasMiss: new(bool), lastErr: &lastErr}
		g.lateInflight.Add(1)
		l.pending = &lateReply{group: g, req: &Request{}, cancel: func() {}, timer: time.NewTimer(time.Hour)}
		return l.collect(c, Response{StatusCode: 223}, true)
	}
	if !collect() {
		t.Error("a main nobody has caught was not believed")
	}
	g.hits.noteFalse(time.Now())
	if collect() {
		t.Error("a main caught before was believed")
	}
}

// Some providers keep an article's yEnc header and trailer and lose what was
// between them. That is a miss, and the next provider's copy must get through.
func TestHollowArticleIsAMiss(t *testing.T) {
	empty := &truthServer{stat: exists, body: hollow}
	whole := &truthServer{stat: exists, body: articleBody}
	c := truthPool(t,
		Provider{Host: "empty:1", Factory: empty.factory()},
		Provider{Host: "whole:1", Factory: whole.factory()})
	want := bytes.Repeat([]byte("X"), 64)
	for range 3 {
		body, err := c.Fetch(context.Background(), Req{MessageID: "x@h"})
		if err != nil || !bytes.Equal(body.Bytes, want) {
			t.Fatalf("buffered: err = %v", err)
		}
		var streamed bytes.Buffer
		metas := 0
		_, err = c.Fetch(context.Background(), Req{MessageID: "x@h", Writer: &streamed, OnMeta: func(m YEncMeta) {
			metas++
			if m.PartSize != 64 {
				t.Errorf("got the hollow article's header: %+v", m)
			}
		}})
		if err != nil || !bytes.Equal(streamed.Bytes(), want) || metas != 1 {
			t.Fatalf("streamed: err = %v, %d bytes, %d headers", err, streamed.Len(), metas)
		}
	}

	c = truthPool(t, Provider{Host: "empty:1", Factory: empty.factory()})
	if _, err := c.Fetch(context.Background(), Req{MessageID: "x@h"}); !errors.Is(err, ErrArticleNotFound) {
		t.Fatalf("err = %v, want ErrArticleNotFound", err)
	}
}

// Nor does a hollow article prove a provider's word.
func TestHollowArticleProvesNothing(t *testing.T) {
	c := truthPool(t,
		Provider{Host: "honest:1", Factory: (&truthServer{stat: missing, body: missing}).factory()},
		Provider{Host: "empty:1", Factory: (&truthServer{stat: exists, body: hollow}).factory()})
	if _, err := c.Exists(WithSpreadStats(context.Background()), Req{MessageID: "x@h"}); !errors.Is(err, ErrArticleNotFound) {
		t.Fatalf("err = %v, want ErrArticleNotFound", err)
	}
}
