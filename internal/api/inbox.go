package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/timestamppb"

	rezifyv1 "github.com/rezify-labs/rezify/internal/gen/rezify/v1"
	"github.com/rezify-labs/rezify/internal/pipeline"
	"github.com/rezify-labs/rezify/internal/ratelimit"
	"github.com/rezify-labs/rezify/internal/store/db"
)

const (
	defaultInboxPage = 20
	maxInboxPage     = 50
	maxInboxIDs      = 50
	// MarkAllInboxRead marks at most inboxReadSteps times inboxReadStep items per call.
	inboxReadStep  = 1000
	inboxReadSteps = 10
)

// inboxCaller is the verified subscriber of an inbox call, within its rate limit.
func (c *clientDevices) inboxCaller(ctx context.Context) (clientCaller, error) {
	who, err := verifiedSubscriber(ctx)
	if err != nil {
		return who, err
	}
	if d := c.lim.inbox(ctx, who); !d.Allowed {
		info, _ := connect.CallInfoForServerContext(ctx)
		return who, tooMany(info, d, "too many inbox requests for this user")
	}
	return who, nil
}

// inbox charges one inbox call to the subscriber.
func (l *limits) inbox(ctx context.Context, who clientCaller) ratelimit.Decision {
	// Hashed: external ids never reach Redis.
	sum := sha256.Sum256([]byte(who.env.String() + "\x00" + who.subscriber))
	return l.checkOn(l.o.DeviceLimiter, ctx, false, bucketInbox+hex.EncodeToString(sum[:16]), l.o.InboxPerSubscriber)
}

func (c *clientDevices) ListInbox(ctx context.Context, req *rezifyv1.ClientServiceListInboxRequest) (*rezifyv1.ClientServiceListInboxResponse, error) {
	who, err := c.inboxCaller(ctx)
	if err != nil {
		return nil, err
	}
	n := req.GetPageSize()
	if n == 0 {
		n = defaultInboxPage
	}
	if n < 0 || n > maxInboxPage {
		return nil, invalid("page_size must be 1 to 50")
	}
	view := req.GetView()
	if _, ok := rezifyv1.InboxView_name[int32(view)]; !ok {
		return nil, invalid("view must be unread or archived, or unset")
	}
	// Nothing is newer than a minute from now: the first page starts there.
	before, beforeID := time.Now().Add(time.Minute), uuid.Max
	if tok := req.GetPageToken(); tok != "" {
		if before, beforeID, err = parseLogCursor(tok); err != nil {
			return nil, err
		}
	}
	out := &rezifyv1.ClientServiceListInboxResponse{}
	var sub db.Subscriber
	var items []db.ListInboxItemsRow
	contents := map[uuid.UUID]pipeline.Content{}
	err = c.subs.st.InEnv(ctx, who.env, func(q *db.Queries) error {
		var err error
		sub, err = q.GetSubscriberByExternalID(ctx, db.GetSubscriberByExternalIDParams{EnvID: who.env, ExternalID: who.subscriber})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // no subscriber yet: an empty inbox, and nothing revealed
		}
		if err != nil {
			return err
		}
		if items, err = inboxPage(ctx, q, view, db.ListInboxItemsParams{
			EnvID: who.env, SubscriberID: sub.ID, BeforeAt: before, BeforeID: beforeID, N: n + 1,
		}); err != nil {
			return err
		}
		unread, err := q.CountUnreadInbox(ctx, db.CountUnreadInboxParams{EnvID: who.env, SubscriberID: sub.ID})
		if err != nil {
			return err
		}
		out.Unread = int32(unread) //nolint:gosec // at most 100
		if len(items) > int(n) {
			items = items[:n]
			last := items[n-1]
			out.NextPageToken = logCursor(last.CreatedAt, last.NotificationID)
		}
		if len(items) == 0 {
			return nil
		}
		ids, ats := make([]uuid.UUID, len(items)), make([]time.Time, len(items))
		for i, it := range items {
			ids[i], ats[i] = it.NotificationID, it.CreatedAt
		}
		rows, err := q.ListInboxContents(ctx, db.ListInboxContentsParams{EnvID: who.env, Ids: ids, Ats: ats, Locales: localesOf(sub)})
		if err != nil {
			return err
		}
		for _, r := range rows {
			var pc pipeline.Content
			if json.Unmarshal(r.Content, &pc) != nil || json.Unmarshal(r.Localized, &pc.Localized) != nil {
				continue
			}
			contents[r.ID] = pc
		}
		return nil
	})
	if err != nil {
		return nil, c.subs.dbError("list inbox", err)
	}
	// Rendered outside the transaction, which holds a database connection.
	attrs := renderAttributes(sub)
	var hidden []uuid.UUID // unread, and not shown: cancelled, or no longer rendering
	var hiddenAt []time.Time
	for _, it := range items {
		pc, ok := contents[it.NotificationID]
		var m pipeline.Message
		if ok {
			m, ok = renderInbox(pc, sub, attrs)
		}
		if !ok {
			if it.ReadAt == nil {
				hidden, hiddenAt = append(hidden, it.NotificationID), append(hiddenAt, it.CreatedAt)
			}
			continue
		}
		out.Items = append(out.Items, &rezifyv1.InboxItem{
			NotificationId: it.NotificationID.String(), Title: m.Title, Body: m.Body, ImageUrl: m.ImageURL, Data: m.Data,
			Category: pc.Category, CreatedAt: timestamppb.New(it.CreatedAt), Read: it.ReadAt != nil, Archived: it.ArchivedAt != nil,
		})
	}
	if len(hidden) > 0 {
		// The user could never clear these from the unread count.
		if out.Unread, err = c.changeInbox(ctx, who, func(q *db.Queries, sub uuid.UUID) (bool, error) {
			_, err := q.SetInboxRead(ctx, db.SetInboxReadParams{EnvID: who.env, SubscriberID: sub, Ids: hidden, Ats: hiddenAt, Read: true})
			return false, err
		}); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func renderInbox(pc pipeline.Content, sub db.Subscriber, attrs map[string]any) (pipeline.Message, bool) {
	r, err := pipeline.NewRenderer(pc)
	if err != nil {
		return pipeline.Message{}, false
	}
	locale := ""
	if sub.Locale != nil {
		locale = *sub.Locale
	}
	m, err := r.Message(locale, attrs)
	return m, err == nil
}

func inboxPage(ctx context.Context, q *db.Queries, view rezifyv1.InboxView, p db.ListInboxItemsParams) ([]db.ListInboxItemsRow, error) {
	if view != rezifyv1.InboxView_INBOX_VIEW_UNREAD {
		p.Archived = view == rezifyv1.InboxView_INBOX_VIEW_ARCHIVED
		return q.ListInboxItems(ctx, p)
	}
	rows, err := q.ListUnreadInboxItems(ctx, db.ListUnreadInboxItemsParams{
		EnvID: p.EnvID, SubscriberID: p.SubscriberID, BeforeAt: p.BeforeAt, BeforeID: p.BeforeID, N: p.N,
	})
	out := make([]db.ListInboxItemsRow, len(rows))
	for i, r := range rows {
		out[i] = db.ListInboxItemsRow(r)
	}
	return out, err
}

// localesOf are the variants a subscriber can get: the exact locale and its language.
func localesOf(sub db.Subscriber) []string {
	if sub.Locale == nil || *sub.Locale == "" {
		return []string{}
	}
	out := []string{*sub.Locale}
	if lang, _, cut := strings.Cut(*sub.Locale, "-"); cut {
		out = append(out, lang)
	}
	return out
}

// renderAttributes is the subscriber as templates read it (see deliver).
func renderAttributes(sub db.Subscriber) map[string]any {
	attrs := map[string]any{}
	if len(sub.Attributes) > 0 {
		_ = json.Unmarshal(sub.Attributes, &attrs)
	}
	if attrs == nil { // a stored null
		attrs = map[string]any{}
	}
	attrs["external_id"] = sub.ExternalID
	return attrs
}

func (c *clientDevices) UpdateInbox(ctx context.Context, req *rezifyv1.ClientServiceUpdateInboxRequest) (*rezifyv1.ClientServiceUpdateInboxResponse, error) {
	who, err := c.inboxCaller(ctx)
	if err != nil {
		return nil, err
	}
	if len(req.GetNotificationIds()) == 0 || len(req.GetNotificationIds()) > maxInboxIDs {
		return nil, invalid("notification_ids must list 1 to 50 ids")
	}
	ids, ats := make([]uuid.UUID, 0, maxInboxIDs), make([]time.Time, 0, maxInboxIDs)
	for _, s := range req.GetNotificationIds() {
		id, err := uuid.Parse(s)
		if err != nil || len(s) != 36 {
			return nil, invalid("notification_ids must be notification ids")
		}
		if at, ok := createdAt(id); ok { // anything else is not a notification's id: ignored
			ids, ats = append(ids, id), append(ats, at)
		}
	}
	var change func(q *db.Queries, sub uuid.UUID) error
	read := func(v bool) func(*db.Queries, uuid.UUID) error {
		return func(q *db.Queries, sub uuid.UUID) error {
			_, err := q.SetInboxRead(ctx, db.SetInboxReadParams{EnvID: who.env, SubscriberID: sub, Ids: ids, Ats: ats, Read: v})
			return err
		}
	}
	archive := func(v bool) func(*db.Queries, uuid.UUID) error {
		return func(q *db.Queries, sub uuid.UUID) error {
			_, err := q.SetInboxArchived(ctx, db.SetInboxArchivedParams{EnvID: who.env, SubscriberID: sub, Ids: ids, Ats: ats, Archived: v})
			return err
		}
	}
	switch req.GetAction() {
	case rezifyv1.InboxAction_INBOX_ACTION_READ:
		change = read(true)
	case rezifyv1.InboxAction_INBOX_ACTION_UNREAD:
		change = read(false)
	case rezifyv1.InboxAction_INBOX_ACTION_ARCHIVE:
		change = archive(true)
	case rezifyv1.InboxAction_INBOX_ACTION_UNARCHIVE:
		change = archive(false)
	default:
		return nil, invalid("action must be read, unread, archive or unarchive")
	}
	unread, err := c.changeInbox(ctx, who, func(q *db.Queries, sub uuid.UUID) (bool, error) { return false, change(q, sub) })
	if err != nil {
		return nil, err
	}
	return &rezifyv1.ClientServiceUpdateInboxResponse{Unread: unread}, nil
}

func (c *clientDevices) MarkAllInboxRead(ctx context.Context, req *rezifyv1.ClientServiceMarkAllInboxReadRequest) (*rezifyv1.ClientServiceMarkAllInboxReadResponse, error) {
	who, err := c.inboxCaller(ctx)
	if err != nil {
		return nil, err
	}
	if req.GetBefore().CheckValid() != nil {
		return nil, invalid("before is required: the created_at of the newest item seen")
	}
	before := req.GetBefore().AsTime()
	unread, err := c.changeInbox(ctx, who, func(q *db.Queries, sub uuid.UUID) (bool, error) {
		n, err := q.MarkInboxReadBefore(ctx, db.MarkInboxReadBeforeParams{EnvID: who.env, SubscriberID: sub, Before: before, N: inboxReadStep})
		return n == inboxReadStep, err
	})
	if err != nil {
		return nil, err
	}
	return &rezifyv1.ClientServiceMarkAllInboxReadResponse{Unread: unread}, nil
}

var busLogged throttle

// changeInbox runs step, each time in its own transaction, until it reports nothing more
// (bounded), and returns the unread count after it.
func (c *clientDevices) changeInbox(ctx context.Context, who clientCaller, step func(q *db.Queries, sub uuid.UUID) (bool, error)) (int32, error) {
	var unread int64
	var id uuid.UUID
	more := true
	defer func() { // also after a later step failed: the earlier ones are committed
		if c.bus == nil || id == uuid.Nil {
			return
		}
		// The user's other devices. Only a hint, so a failure does not fail the call.
		if err := c.bus.Publish(ctx, who.env, []uuid.UUID{id}); err != nil && busLogged.ok() {
			c.subs.log.Warn("api: inbox change not announced", "err", err)
		}
	}()
	for i := 0; more && i < inboxReadSteps; i++ {
		err := c.subs.st.InEnv(ctx, who.env, func(q *db.Queries) error {
			more = false
			sub, err := q.GetSubscriberByExternalID(ctx, db.GetSubscriberByExternalIDParams{EnvID: who.env, ExternalID: who.subscriber})
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			id = sub.ID
			if more, err = step(q, sub.ID); err != nil {
				return err
			}
			unread, err = q.CountUnreadInbox(ctx, db.CountUnreadInboxParams{EnvID: who.env, SubscriberID: sub.ID})
			return err
		})
		if err != nil {
			return 0, c.subs.dbError("change inbox", err)
		}
	}
	return int32(unread), nil //nolint:gosec // at most 100
}
