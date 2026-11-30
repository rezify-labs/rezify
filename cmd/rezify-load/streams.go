package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rezify-labs/rezify/internal/api"
	"github.com/rezify-labs/rezify/internal/idv"
)

// streams are open inbox streams of the first -streams subscribers. Each reads its inbox
// when told of an unread item, as an app does.
type streams struct {
	e      *env
	wg     sync.WaitGroup
	opened atomic.Int64
	failed atomic.Int64
	ended  atomic.Int64
	reads  atomic.Int64
	badRds atomic.Int64

	mu    sync.Mutex
	first []time.Time // when each stream first heard of its item
	errs  map[string]int
	conns []net.Conn
	took  []time.Duration // of the reads
}

func (s *streams) fail(n *atomic.Int64, err error) {
	n.Add(1)
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.errs) < 10 {
		s.errs[err.Error()]++
	}
}

func (e *env) openStreams(ctx context.Context) (*streams, error) {
	s := &streams{e: e, errs: map[string]int{}}
	start := time.Now()
	sem := make(chan struct{}, 200)
	client := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 256, MaxConnsPerHost: 256}}
	for i := 1; i <= e.o.streams; i++ {
		sem <- struct{}{}
		s.wg.Go(func() { s.run(ctx, client, i, sync.OnceFunc(func() { <-sem })) })
	}
	for s.opened.Load()+s.failed.Load() < int64(e.o.streams) {
		if err := ctx.Err(); err != nil {
			return s, err
		}
		time.Sleep(50 * time.Millisecond)
	}
	fmt.Fprintf(e.report, "## Streams\n\n- %d open in %s, %d failed; realtime process %s\n", s.opened.Load(), time.Since(start).Round(time.Millisecond), s.failed.Load(), e.rss())
	// The first events (unread 0) are spread; the broadcast is measured after them.
	time.Sleep(time.Duration(e.o.streams/2000+3) * time.Second)
	if s.failed.Load() > 0 {
		return s, fmt.Errorf("streams failed: %v", s.errs)
	}
	return s, nil
}

func (s *streams) run(ctx context.Context, client *http.Client, i int, opened func()) {
	defer opened()
	ext := "load-" + strconv.Itoa(i)
	hash := idv.Sign(s.e.idvSecret, ext)
	// One address has some 28,000 ports: use many of the loopback's.
	d := net.Dialer{LocalAddr: &net.TCPAddr{IP: net.IPv4(127, 0, 1, byte(1+i%200))}, KeepAlive: -1} //nolint:gosec // at most 200
	c, err := d.DialContext(ctx, "tcp", strings.TrimPrefix(s.e.realtimeURL, "http://"))
	if err != nil {
		s.fail(&s.failed, err)
		return
	}
	defer func() { _ = c.Close() }()
	s.mu.Lock()
	s.conns = append(s.conns, c)
	s.mu.Unlock()
	_, _ = fmt.Fprintf(c, "GET %s HTTP/1.1\r\nHost: load\r\n%s: %s\r\n%s: %s\r\n%s: %s\r\n\r\n", api.InboxStreamPath,
		api.HeaderAppKey, s.e.publicKey, api.HeaderSubscriberID, ext, api.HeaderSubscriberHash, hash)
	r := bufio.NewReaderSize(c, 512)
	line, err := r.ReadString('\n')
	if err != nil || !strings.Contains(line, " 200 ") {
		s.fail(&s.failed, fmt.Errorf("%q %w", line, err))
		return
	}
	s.opened.Add(1)
	opened()
	heard := false
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			s.ended.Add(1)
			return
		}
		if heard || !strings.HasPrefix(line, "data: ") || strings.Contains(line, `"unread":0}`) {
			continue
		}
		heard = true
		at := time.Now()
		err = s.read(ctx, client, ext, hash)
		if err != nil {
			s.fail(&s.badRds, err)
		}
		s.mu.Lock()
		s.first, s.took = append(s.first, at), append(s.took, time.Since(at))
		s.mu.Unlock()
	}
}

func (s *streams) read(ctx context.Context, client *http.Client, ext, hash string) error {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, s.e.apiURL+"/v1/client/inbox", nil)
	req.Header.Set(api.HeaderAppKey, s.e.publicKey)
	req.Header.Set(api.HeaderSubscriberID, ext)
	req.Header.Set(api.HeaderSubscriberHash, hash)
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := bufio.NewReader(resp.Body).ReadString(0)
	if resp.StatusCode != http.StatusOK || !strings.Contains(b, "Hello from rezify-load") {
		return fmt.Errorf("read inbox: %d (%w)", resp.StatusCode, err)
	}
	s.reads.Add(1)
	return nil
}

// check waits until every stream heard of its item, and reports how long it took.
func (s *streams) check(sent time.Time) error {
	want := s.e.o.streams
	for end := time.Now().Add(90 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		s.mu.Lock()
		n := len(s.first)
		s.mu.Unlock()
		if n >= want {
			break
		}
	}
	mem, ended := s.e.rss(), s.ended.Load()
	s.mu.Lock()
	for _, c := range s.conns {
		_ = c.Close()
	}
	slices.SortFunc(s.first, time.Time.Compare)
	slices.Sort(s.took)
	heard := len(s.first)
	if heard > 0 {
		at := func(q float64) time.Duration {
			return s.first[int(q*float64(heard-1))].Sub(sent).Round(time.Millisecond)
		}
		tk := func(q float64) time.Duration { return s.took[int(q*float64(heard-1))].Round(time.Millisecond) }
		fmt.Fprintf(s.e.report, "- heard after the send: first %s, median %s, p99 %s, last %s\n- inbox read: median %s, p99 %s; %d ok\n- realtime process after it: %s\n\n",
			at(0), at(.5), at(.99), at(1), tk(.5), tk(.99), s.reads.Load(), mem)
	}
	s.mu.Unlock()
	return errors.Join(
		s.e.check(heard == want, "%d of %d streams heard of their item", heard, want),
		s.e.check(ended == 0, "%d streams were cut off", ended),
		s.e.check(s.badRds.Load() == 0, "%d inbox reads failed %v", s.badRds.Load(), s.errs),
	)
}

// rss is the realtime process's memory.
func (e *env) rss() string {
	if e.realtime == nil || e.realtime.Process == nil {
		return ""
	}
	b, _ := os.ReadFile(fmt.Sprintf("/proc/%d/status", e.realtime.Process.Pid))
	for l := range strings.SplitSeq(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, "VmRSS:"); ok {
			return "RSS " + strings.TrimSpace(v)
		}
	}
	return ""
}
