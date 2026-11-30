package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

func (e *env) post(ctx context.Context, path, body string) (int, []byte, error) {
	return e.request(ctx, http.MethodPost, path, body)
}

func (e *env) request(ctx context.Context, method, path, body string) (int, []byte, error) {
	req, _ := http.NewRequestWithContext(ctx, method, e.apiURL+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+e.key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, b, nil
}

// counts returns a notification's delivery rows by status.
func (e *env) counts(ctx context.Context, id uuid.UUID) (map[string]int64, error) {
	rows, err := e.super.Query(ctx, `SELECT status, count(*) FROM deliveries WHERE env_id = $1 AND notification_id = $2 GROUP BY status`, e.envID, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var s string
		var n int64
		if err := rows.Scan(&s, &n); err != nil {
			return nil, err
		}
		out[s] = n
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var held int64
	if err := e.super.QueryRow(ctx, `SELECT COALESCE(sum(cardinality(subscriber_ids)), 0) FROM held_sends WHERE env_id = $1 AND notification_id = $2`, e.envID, id).Scan(&held); err != nil {
		return nil, err
	}
	out["held"] = held
	return out, nil
}

func (e *env) check(ok bool, format string, a ...any) error {
	mark := "PASS"
	if !ok {
		mark = "FAIL"
	}
	fmt.Fprintf(e.report, "- %s: %s\n", mark, fmt.Sprintf(format, a...))
	if !ok {
		return fmt.Errorf(format, a...)
	}
	return nil
}

// broadcast sends one notification to every phone and waits until each has a final
// outcome: every phone must be sent to exactly once.
func (e *env) broadcast(ctx context.Context) error {
	quiet, err := e.setQuiet(ctx)
	if err != nil {
		return err
	}
	var hooks *hookReceiver
	if e.o.webhooks {
		if hooks, err = e.startHooks(ctx); err != nil {
			return err
		}
		defer hooks.close()
	}
	var live *streams
	if e.o.streams > 0 {
		if !e.o.inbox || e.o.streams > e.o.phones {
			return errors.New("-streams needs -inbox and at least as many -phones")
		}
		if live, err = e.openStreams(ctx); err != nil {
			return err
		}
	}
	id, sent, err := e.sendAll(ctx)
	if err != nil {
		return err
	}
	final, err := e.waitFinal(ctx, id, int64(e.o.phones))
	if err != nil {
		return err
	}
	var first, last time.Time
	if err := e.super.QueryRow(ctx, `SELECT min(ts), max(ts) FROM deliveries WHERE env_id = $1 AND notification_id = $2`, e.envID, id).Scan(&first, &last); err != nil {
		return err
	}
	took := last.Sub(sent)
	fmt.Fprintf(e.report, "## Broadcast\n\n| | |\n|---|---|\n| phones | %d |\n| accepted → last delivery | %s |\n| first delivery after | %s |\n| throughput | %.0f phones/s |\n| outcomes | %v |\n| fakes accepted | %d |\n\n",
		e.o.phones, took.Round(time.Millisecond), first.Sub(sent).Round(time.Millisecond), float64(e.o.phones)/took.Seconds(), final, e.fakes.Accepted())
	var distinct int64
	if err := e.super.QueryRow(ctx, `SELECT count(DISTINCT device_id) FROM deliveries WHERE env_id = $1 AND notification_id = $2 AND status = 'sent'`, e.envID, id).Scan(&distinct); err != nil {
		return err
	}
	if e.o.capped {
		return e.cappedAgain(ctx, final)
	}
	if hooks != nil {
		return e.checkHooks(ctx, hooks, id, last)
	}
	if e.o.quiet > 0 {
		var maxHeld int64
		if err := e.super.QueryRow(ctx, `SELECT count(*) FROM held_sends WHERE env_id = $1`, e.envID).Scan(&maxHeld); err != nil {
			return err
		}
		fmt.Fprintf(e.report, "Quiet hours: %d subscribers in a window ending at %s were held and released.\n\n", quiet, e.quietEnd.Format("15:04 UTC"))
		return errors.Join(
			e.check(final["sent"] == int64(e.o.phones), "sent %d of %d phones, the held ones included", final["sent"], e.o.phones),
			e.check(distinct == int64(e.o.phones), "%d distinct devices sent to", distinct),
			e.check(e.fakes.Accepted() == int64(e.o.phones), "the fakes accepted %d: none lost or sent twice", e.fakes.Accepted()),
			e.check(maxHeld == 0, "no held send left (%d rows)", maxHeld),
			e.check(!last.Before(e.quietEnd), "the last delivery (%s) came after the quiet hours ended", last.UTC().Format("15:04:05")),
		)
	}
	if e.o.inbox {
		var items int64
		if err := e.super.QueryRow(ctx, `SELECT count(*) FROM inbox_items WHERE env_id = $1 AND notification_id = $2`, e.envID, id).Scan(&items); err != nil {
			return err
		}
		if err := e.check(items == int64(e.o.phones), "%d inbox items, one per subscriber", items); err != nil {
			return err
		}
		if live != nil {
			if err := live.check(sent); err != nil {
				return err
			}
		}
	}
	var opted int64
	if e.o.optedOut > 0 {
		if err := e.super.QueryRow(ctx, `SELECT count(*) FROM preferences WHERE env_id = $1 AND NOT enabled`, e.envID).Scan(&opted); err != nil {
			return err
		}
		return errors.Join(
			e.check(final["skipped"] == opted, "skipped %d phones, the %d that opted out", final["skipped"], opted),
			e.check(final["sent"]+opted == int64(e.o.phones), "sent %d + skipped %d = %d phones", final["sent"], opted, e.o.phones),
			e.check(final["failed"] == 0 && final["invalid"] == 0, "nothing failed or invalid (%d, %d)", final["failed"], final["invalid"]),
			e.check(e.fakes.Accepted() == final["sent"], "the fakes accepted %d: no message lost, sent twice or sent to an opted-out phone", e.fakes.Accepted()),
		)
	}
	return errors.Join(
		e.check(final["sent"] == int64(e.o.phones), "sent %d of %d phones", final["sent"], e.o.phones),
		e.check(distinct == int64(e.o.phones), "%d distinct devices sent to", distinct),
		e.check(final["failed"] == 0 && final["invalid"] == 0, "nothing failed or invalid (%d, %d)", final["failed"], final["invalid"]),
		e.check(e.fakes.Accepted() == int64(e.o.phones), "the fakes accepted %d: no message lost or sent twice", e.fakes.Accepted()),
	)
}

// setQuiet gives a share of subscribers quiet hours (UTC) that began 10 minutes ago and
// end two to three minutes from now, so their sends are held and then released.
func (e *env) setQuiet(ctx context.Context) (int64, error) {
	if e.o.quiet <= 0 {
		return 0, nil
	}
	now := time.Now().UTC()
	m := now.Hour()*60 + now.Minute()
	start, end := (m-10+1440)%1440, (m+3)%1440
	e.quietEnd = now.Truncate(time.Minute).Add(3 * time.Minute)
	tag, err := e.super.Exec(ctx, `
		UPDATE subscribers SET timezone = 'UTC', quiet_start = $2, quiet_end = $3
		WHERE env_id = $1 AND substr(external_id, 6)::bigint % 1000 < $4`, e.envID, start, end, int(e.o.quiet*1000))
	return tag.RowsAffected(), err
}

func (e *env) workflowBody() string {
	if e.o.capped {
		return `{"workflow":{"category":"load","templateKey":"load","frequencyCap":{"count":1,"windowSeconds":86400}}}`
	}
	return `{"workflow":{"category":"load","templateKey":"load"}}`
}

// cappedAgain checks the first capped broadcast, then sends a second: every phone is at
// its cap, so each must be skipped and nothing may reach the fakes.
func (e *env) cappedAgain(ctx context.Context, first map[string]int64) error {
	if err := errors.Join(
		e.check(first["sent"] == int64(e.o.phones), "first capped broadcast: sent %d of %d phones", first["sent"], e.o.phones),
		e.check(e.fakes.Accepted() == int64(e.o.phones), "first capped broadcast: the fakes accepted %d", e.fakes.Accepted()),
	); err != nil {
		return err
	}
	mem := e.redisMemory(ctx)
	id, sent, err := e.sendAll(ctx)
	if err != nil {
		return err
	}
	final, err := e.waitFinal(ctx, id, int64(e.o.phones))
	if err != nil {
		return err
	}
	var last time.Time
	if err := e.super.QueryRow(ctx, `SELECT max(ts) FROM deliveries WHERE env_id = $1 AND notification_id = $2`, e.envID, id).Scan(&last); err != nil {
		return err
	}
	var capped int64
	if err := e.super.QueryRow(ctx, `SELECT count(*) FROM deliveries WHERE env_id = $1 AND notification_id = $2 AND error_class = 'frequency_cap'`, e.envID, id).Scan(&capped); err != nil {
		return err
	}
	took := last.Sub(sent)
	fmt.Fprintf(e.report, "## Second broadcast, every phone at its cap\n\n| | |\n|---|---|\n| accepted → last outcome | %s |\n| throughput | %.0f phones/s |\n| outcomes | %v |\n| Redis memory after the first broadcast | %s |\n\n",
		took.Round(time.Millisecond), float64(e.o.phones)/took.Seconds(), final, mem)
	return errors.Join(
		e.check(capped == int64(e.o.phones), "skipped %d of %d phones as frequency_cap", capped, e.o.phones),
		e.check(e.fakes.Accepted() == int64(e.o.phones), "the fakes accepted %d in all: nothing sent past the cap", e.fakes.Accepted()),
	)
}

// redisMemory reports Redis's used memory, or why it could not.
func (e *env) redisMemory(ctx context.Context) string {
	opts, err := redis.ParseURL(e.redisURL)
	if err != nil {
		return err.Error()
	}
	rdb := redis.NewClient(opts)
	defer rdb.Close() //nolint:errcheck // report only
	info, err := rdb.Info(ctx, "memory").Result()
	if err != nil {
		return err.Error()
	}
	for _, l := range strings.Split(info, "\r\n") {
		if v, ok := strings.CutPrefix(l, "used_memory_human:"); ok {
			return v
		}
	}
	return "unknown"
}

func (e *env) sendAll(ctx context.Context) (uuid.UUID, time.Time, error) {
	send := `{"audience":{"all":true},"content":{"title":"Load test","body":"Hello from rezify-load"},"lane":"LANE_BULK"}`
	if e.o.template != "" {
		title := map[string]string{"payload": "Load test {{run}}", "subscriber": "Hi {{subscriber.external_id}}"}[e.o.template]
		if title == "" {
			return uuid.Nil, time.Time{}, fmt.Errorf("-template must be payload or subscriber")
		}
		base := "/v1/environments/" + e.envID.String()
		for _, r := range [][2]string{
			{base + "/templates/load", `{"content":{"title":"` + title + `","body":"Hello from {{who | default \"rezify-load\"}}"}}`},
			{base + "/workflows/load", e.workflowBody()},
		} {
			if code, body, err := e.request(ctx, http.MethodPut, r[0], r[1]); err != nil || code != http.StatusOK {
				return uuid.Nil, time.Time{}, fmt.Errorf("set up %s: %d %s: %w", r[0], code, body, err)
			}
		}
		send = `{"audience":{"all":true},"workflow":"load","payload":{"run":1}}`
	}
	if e.o.inbox {
		send = strings.TrimSuffix(send, "}") + `,"inbox":true}`
	}
	sent := time.Now()
	code, body, err := e.post(ctx, "/v1/environments/"+e.envID.String()+"/notifications", send)
	if err != nil || code != http.StatusOK {
		return uuid.Nil, sent, fmt.Errorf("send: %d %s: %w", code, body, err)
	}
	var r struct {
		Notification struct {
			ID string `json:"id"`
		} `json:"notification"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return uuid.Nil, sent, err
	}
	id, err := uuid.Parse(r.Notification.ID)
	return id, sent, err
}

// waitFinal waits until want phones have a final outcome (replaced rows are hand-offs
// to another identity), or nothing moves for two minutes.
func (e *env) waitFinal(ctx context.Context, id uuid.UUID, want int64) (map[string]int64, error) {
	deadline := time.Now().Add(e.o.timeout)
	var last int64 = -1
	moved := time.Now()
	for {
		c, err := e.counts(ctx, id)
		if err != nil {
			return nil, err
		}
		done := c["sent"] + c["failed"] + c["invalid"] + c["skipped"]
		if done >= want {
			return c, nil
		}
		if done != last || c["held"] > 0 { // held sends wait on purpose
			last, moved = done, time.Now()
			fmt.Fprintf(os.Stderr, "[%s] %d of %d\n", time.Since(e.started).Round(time.Second), done, want)
		}
		if time.Since(moved) > 2*time.Minute || time.Now().After(deadline) {
			return c, fmt.Errorf("stalled at %d of %d: %v", done, want, c)
		}
		select {
		case <-ctx.Done():
			return c, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// k6 runs a script in test/load with the run's address and key, and returns k6's
// summary of http_reqs and failures.
func (e *env) k6(ctx context.Context, script string, extra ...string) (map[string]any, error) {
	summary := filepath.Join(e.o.out, "k6-summary.json")
	args := append([]string{"run", "--quiet", "--summary-export", summary,
		"-e", "BASE=" + e.apiURL, "-e", "KEY=" + e.key, "-e", "ENV=" + e.envID.String(),
		"-e", "RATE=" + strconv.Itoa(e.o.rate), "-e", "DURATION=" + e.o.duration.String(), "-e", "PHONES=" + strconv.Itoa(e.o.phones)},
		extra...)
	args = append(args, filepath.Join("test", "load", script))
	cmd := exec.CommandContext(ctx, "k6", args...) //nolint:gosec // our own script
	logf, err := os.Create(filepath.Join(e.o.out, "k6.log"))
	if err != nil {
		return nil, err
	}
	defer func() { _ = logf.Close() }()
	cmd.Stdout, cmd.Stderr = logf, logf
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("k6 (see %s): %w", logf.Name(), err)
	}
	b, err := os.ReadFile(summary) //nolint:gosec // our own output
	if err != nil {
		return nil, err
	}
	var s struct {
		Metrics map[string]any `json:"metrics"`
	}
	return s.Metrics, json.Unmarshal(b, &s)
}

func metric(m map[string]any, name, field string) float64 {
	v, _ := m[name].(map[string]any)
	f, _ := v[field].(float64)
	return f
}

// transactional triggers one phone each at -rate per second for -duration and measures
// accept → provider hand-off from the database: a delivery row is written right after
// its send, so ts − created_at bounds the hand-off from above.
func (e *env) transactional(ctx context.Context) error {
	m, err := e.k6(ctx, "trigger.js")
	if err != nil {
		return err
	}
	accepted := int64(metric(m, "accepted", "count"))
	deadline := time.Now().Add(e.o.timeout)
	var notifications, sent, failed int64
	for {
		if err := e.super.QueryRow(ctx, `
			SELECT (SELECT count(*) FROM notifications WHERE env_id = $1 AND lane = 'transactional'),
			       count(*) FILTER (WHERE status = 'sent'), count(*) FILTER (WHERE status IN ('failed', 'invalid'))
			FROM deliveries WHERE env_id = $1`, e.envID).Scan(&notifications, &sent, &failed); err != nil {
			return err
		}
		if sent+failed >= notifications || time.Now().After(deadline) {
			break
		}
		time.Sleep(time.Second)
	}
	var p50, p95, p99, pmax float64
	if err := e.super.QueryRow(ctx, `
		SELECT percentile_cont(0.5) WITHIN GROUP (ORDER BY s), percentile_cont(0.95) WITHIN GROUP (ORDER BY s),
		       percentile_cont(0.99) WITHIN GROUP (ORDER BY s), max(s)
		FROM (SELECT extract(epoch FROM d.ts - n.created_at) AS s FROM deliveries d
		      JOIN notifications n ON n.env_id = d.env_id AND n.id = d.notification_id
		      WHERE d.env_id = $1 AND d.status = 'sent' AND n.lane = 'transactional') x`, e.envID).Scan(&p50, &p95, &p99, &pmax); err != nil {
		return err
	}
	var plan50, plan99, send50, send99 float64
	if err := e.super.QueryRow(ctx, `
		SELECT percentile_cont(0.5) WITHIN GROUP (ORDER BY p), percentile_cont(0.99) WITHIN GROUP (ORDER BY p),
		       percentile_cont(0.5) WITHIN GROUP (ORDER BY s), percentile_cont(0.99) WITHIN GROUP (ORDER BY s)
		FROM (SELECT extract(epoch FROM n.planned_at - n.created_at) AS p, extract(epoch FROM d.ts - n.planned_at) AS s
		      FROM deliveries d JOIN notifications n ON n.env_id = d.env_id AND n.id = d.notification_id
		      WHERE d.env_id = $1 AND d.status = 'sent' AND n.lane = 'transactional') x`, e.envID).Scan(&plan50, &plan99, &send50, &send99); err != nil {
		return err
	}
	fmt.Fprintf(e.report, "Stages, p50 / p99: accept → planned %.0f / %.0f ms; planned → hand-off %.0f / %.0f ms.\n\n", plan50*1000, plan99*1000, send50*1000, send99*1000)
	fmt.Fprintf(e.report, "## Transactional\n\n| | |\n|---|---|\n| target rate | %d/s for %s |\n| achieved | %.0f/s |\n| accepted (200) | %d |\n| API p95 | %.1f ms |\n| accept → hand-off p50 / p95 / p99 / max | %.0f / %.0f / %.0f / %.0f ms |\n| notifications / sent / failed | %d / %d / %d |\n\n",
		e.o.rate, e.o.duration, metric(m, "http_reqs", "rate"), accepted, metric(m, "http_req_duration", "p(95)"),
		p50*1000, p95*1000, p99*1000, pmax*1000, notifications, sent, failed)
	return errors.Join(
		e.check(accepted == notifications, "every accepted trigger stored (%d of %d)", notifications, accepted),
		e.check(sent == notifications && failed == 0, "every trigger delivered once (%d sent, %d failed, of %d)", sent, failed, notifications),
		e.check(e.fakes.Accepted() == notifications, "the fakes accepted %d", e.fakes.Accepted()),
		e.check(p99 < 1, "accept → hand-off p99 %.0f ms < 1 s", p99*1000),
	)
}

// register registers new devices at -rate per second for -duration.
func (e *env) register(ctx context.Context) error {
	m, err := e.k6(ctx, "register.js")
	if err != nil {
		return err
	}
	accepted := int64(metric(m, "accepted", "count"))
	failed := int64(metric(m, "server_errors", "count"))
	var rows int64
	if err := e.super.QueryRow(ctx, `SELECT count(*) FROM devices WHERE env_id = $1 AND token LIKE 'reg-%'`, e.envID).Scan(&rows); err != nil {
		return err
	}
	fmt.Fprintf(e.report, "## Token registration\n\n| | |\n|---|---|\n| target rate | %d/s for %s |\n| achieved | %.0f/s |\n| accepted (200) | %d |\n| 5xx | %d |\n| p50 / p95 / p99 | %.1f / %.1f / %.1f ms |\n| device rows | %d |\n\n",
		e.o.rate, e.o.duration, metric(m, "http_reqs", "rate"), accepted, failed,
		metric(m, "http_req_duration", "med"), metric(m, "http_req_duration", "p(95)"), metric(m, "http_req_duration", "p(99)"), rows)
	return errors.Join(
		e.check(failed == 0, "no 5xx (%d)", failed),
		e.check(rows == accepted, "a device row for every accepted registration (%d of %d)", rows, accepted),
	)
}

var planRE = regexp.MustCompile(`duration: ([0-9.]+) ms\s+plan:`)

// explain samples the plans of Rezify's own queries while a broadcast to -phones runs
// for -duration, and flags sequential scans of the large tables.
func (e *env) explain(ctx context.Context) error {
	for _, q := range []string{
		`ALTER ROLE rezify SET auto_explain.log_min_duration = 0`,
		`ALTER ROLE rezify SET auto_explain.log_analyze = on`,
		`ALTER ROLE rezify SET auto_explain.log_buffers = on`,
		`ALTER ROLE rezify SET auto_explain.sample_rate = ` + strconv.FormatFloat(e.o.sample, 'f', -1, 64),
	} {
		if _, err := e.super.Exec(ctx, q); err != nil {
			return err
		}
	}
	// The settings apply to new sessions: restart Rezify so every connection has them.
	e.stopProcs()
	if err := e.spawn(ctx); err != nil {
		return err
	}
	id, _, err := e.sendAll(ctx)
	if err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(e.o.duration):
	}
	// GetNotification counts outcomes: sample its plan too.
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, e.apiURL+"/v1/environments/"+e.envID.String()+"/notifications/"+id.String(), nil)
	req.Header.Set("Authorization", "Bearer "+e.key)
	for range 50 {
		if resp, err := http.DefaultClient.Do(req); err == nil {
			_ = resp.Body.Close()
		}
	}
	logs, err := e.pg.Logs(ctx)
	if err != nil {
		return err
	}
	raw, _ := io.ReadAll(logs)
	_ = os.WriteFile(filepath.Join(e.o.out, "plans.log"), raw, 0o600)
	type stat struct {
		n          int
		max, total float64
		seq        bool
	}
	stats := map[string]*stat{}
	var cur *stat
	sc := bufio.NewScanner(strings.NewReader(string(raw)))
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	var dur float64
	for sc.Scan() {
		line := sc.Text()
		if m := planRE.FindStringSubmatch(line); m != nil {
			dur, _ = strconv.ParseFloat(m[1], 64)
			cur = nil
			continue
		}
		if i := strings.Index(line, "Query Text: "); i >= 0 && cur == nil {
			name := line[i+len("Query Text: "):]
			if j := strings.Index(name, "-- name: "); j >= 0 {
				name = strings.Fields(name[j+len("-- name: "):])[0]
			} else {
				name = strings.Join(strings.Fields(name), " ")
				name = name[:min(len(name), 60)]
			}
			if stats[name] == nil {
				stats[name] = &stat{}
			}
			cur = stats[name]
			cur.n++
			cur.total += dur
			cur.max = max(cur.max, dur)
			continue
		}
		if cur != nil && regexp.MustCompile(`Seq Scan on (devices|subscribers|deliveries|notifications)\b`).MatchString(line) {
			cur.seq = true
		}
	}
	names := make([]string, 0, len(stats))
	for n := range stats {
		names = append(names, n)
	}
	sort.Slice(names, func(i, j int) bool { return stats[names[i]].max > stats[names[j]].max })
	fmt.Fprintf(e.report, "## Query plans at %d phones\n\nSampled %.0f%% of Rezify's queries for %s of a broadcast. Full plans: `plans.log`.\n\n| query | samples | mean ms | max ms | seq scan of a large table |\n|---|---|---|---|---|\n",
		e.o.phones, e.o.sample*100, e.o.duration)
	var seqs []string
	for _, n := range names {
		s := stats[n]
		fmt.Fprintf(e.report, "| `%s` | %d | %.2f | %.2f | %v |\n", n, s.n, s.total/float64(s.n), s.max, s.seq)
		if s.seq {
			seqs = append(seqs, n)
		}
	}
	fmt.Fprintln(e.report)
	return e.check(len(seqs) == 0, "no sequential scans of devices, subscribers, deliveries or notifications %v", seqs)
}

// topQueries reports the queries Rezify spent the most database time on.
func (e *env) topQueries(ctx context.Context) {
	rows, err := e.super.Query(ctx, `
		SELECT coalesce(substring(query FROM '-- name: (\w+)'), left(regexp_replace(query, '\s+', ' ', 'g'), 50)),
		       calls, total_exec_time, mean_exec_time, rows
		FROM pg_stat_statements s JOIN pg_roles r ON r.oid = s.userid
		WHERE r.rolname = 'rezify' ORDER BY total_exec_time DESC LIMIT 12`)
	if err != nil {
		fmt.Fprintf(e.report, "(pg_stat_statements unavailable: %v)\n", err)
		return
	}
	defer rows.Close()
	fmt.Fprintf(e.report, "## Database time by query\n\n| query | calls | total ms | mean ms | rows |\n|---|---|---|---|---|\n")
	for rows.Next() {
		var name string
		var calls, nrows int64
		var total, mean float64
		if rows.Scan(&name, &calls, &total, &mean, &nrows) == nil {
			fmt.Fprintf(e.report, "| `%s` | %d | %.0f | %.3f | %d |\n", name, calls, total, mean, nrows)
		}
	}
	fmt.Fprintln(e.report)
}
