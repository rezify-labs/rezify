package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"regexp"
	"strconv"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/rezify-labs/rezify/internal/auth"
	rezifyv1 "github.com/rezify-labs/rezify/internal/gen/rezify/v1"
	"github.com/rezify-labs/rezify/internal/pipeline"
	"github.com/rezify-labs/rezify/internal/store"
	"github.com/rezify-labs/rezify/internal/store/db"
	"github.com/rezify-labs/rezify/internal/template"
)

var errCriticalTemplate = connect.NewError(connect.CodePermissionDenied,
	"a critical workflow sends this template: saving it needs the "+auth.ScopeWorkflowsCritical+" scope")

// keyRE is the form of template, workflow and category keys (migration 00017).
var keyRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

type templates struct {
	st  *store.Store
	log *slog.Logger
}

func (t *templates) dbError(op string, err error) error {
	return (&subscribers{st: t.st, log: t.log}).dbError(op, err)
}

func auditAs(ctx context.Context, q *db.Queries, env uuid.UUID, action, target string, meta map[string]any) error {
	who, _ := ctx.Value(ctxKey{}).(caller)
	kind, id := who.actor()
	m, _ := json.Marshal(meta)
	return q.AppendAudit(ctx, db.AppendAuditParams{
		ID: uuid.Must(uuid.NewV7()), ActorType: kind, ActorID: id,
		Action: action, Target: target, EnvID: &env, Meta: m,
	})
}

// templateContent checks a template as content is checked, then parses every field.
func templateContent(c *rezifyv1.Content) (pipeline.Content, bool, error) {
	out, err := content(c)
	if err != nil {
		return out, false, err
	}
	srcs := []string{out.Title, out.Body, out.ImageURL}
	for _, v := range out.Data {
		srcs = append(srcs, v)
	}
	for _, v := range out.Localized {
		srcs = append(srcs, v.Title, v.Body, v.ImageURL)
	}
	uses := false
	for _, s := range srcs {
		tm, err := template.Parse(s)
		if err != nil {
			return out, false, invalid(err.Error())
		}
		uses = uses || tm.UsesSubscriber()
	}
	return out, uses, nil
}

func (t *templates) SaveTemplate(ctx context.Context, req *rezifyv1.SaveTemplateRequest) (*rezifyv1.SaveTemplateResponse, error) {
	env, err := environment(ctx, req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	if !keyRE.MatchString(req.GetKey()) {
		return nil, invalid("key must be 1 to 64 lowercase letters, digits, _ and -, starting with a letter or digit")
	}
	if req.GetContent() == nil {
		return nil, invalid("content is required")
	}
	c, uses, err := templateContent(req.GetContent())
	if err != nil {
		return nil, err
	}
	body, _ := json.Marshal(c)
	who, _ := ctx.Value(ctxKey{}).(caller)
	mayCritical := mayCritical(ctx, env)
	var version int32
	for try := 0; ; try++ {
		err = t.st.InEnv(ctx, env, func(q *db.Queries) error {
			if err := q.LockTemplateKey(ctx, db.LockTemplateKeyParams{Env: env.String(), Key: req.GetKey()}); err != nil {
				return err
			}
			// A critical workflow ignores preferences: what it sends is decided only by a
			// key that may manage critical workflows.
			if !mayCritical {
				used, err := q.CriticalWorkflowUsesTemplate(ctx, db.CriticalWorkflowUsesTemplateParams{EnvID: env, TemplateKey: req.GetKey()})
				if err != nil {
					return err
				}
				if used {
					return errCriticalTemplate
				}
			}
			var err error
			version, err = q.InsertTemplateVersion(ctx, db.InsertTemplateVersionParams{
				ID: uuid.Must(uuid.NewV7()), EnvID: env, Key: req.GetKey(), Content: body, UsesSubscriber: uses,
				CreatedBy: actorRef(who),
			})
			if err != nil {
				return err
			}
			return auditAs(ctx, q, env, "template.saved", "template:"+req.GetKey(), map[string]any{"version": version})
		})
		// Saves are serialised by the lock; this only covers an unexpected conflict.
		if pg := (*pgconn.PgError)(nil); try < 3 && errors.As(err, &pg) && pg.Code == "23505" {
			continue
		}
		break
	}
	if errors.Is(err, errCriticalTemplate) {
		return nil, errCriticalTemplate
	}
	if err != nil {
		return nil, t.dbError("save template", err)
	}
	return &rezifyv1.SaveTemplateResponse{Version: version}, nil
}

func (t *templates) GetTemplate(ctx context.Context, req *rezifyv1.GetTemplateRequest) (*rezifyv1.GetTemplateResponse, error) {
	env, err := environment(ctx, req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	if !keyRE.MatchString(req.GetKey()) || req.GetVersion() < 0 {
		return nil, invalid("key must be a template key and version 0 or more")
	}
	var row db.GetTemplateVersionRow
	err = t.st.InEnv(ctx, env, func(q *db.Queries) error {
		var err error
		row, err = q.GetTemplateVersion(ctx, db.GetTemplateVersionParams{EnvID: env, Key: req.GetKey(), Version: req.GetVersion()})
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, connect.NewError(connect.CodeNotFound, "template not found")
	}
	if err != nil {
		return nil, t.dbError("get template", err)
	}
	var c pipeline.Content
	if err := json.Unmarshal(row.Content, &c); err != nil {
		return nil, t.dbError("template content", err)
	}
	pc := &rezifyv1.Content{Title: c.Title, Body: c.Body, Data: c.Data, ImageUrl: c.ImageURL}
	for loc, v := range c.Localized {
		if pc.Localized == nil {
			pc.Localized = map[string]*rezifyv1.LocalizedContent{}
		}
		pc.Localized[loc] = &rezifyv1.LocalizedContent{Title: v.Title, Body: v.Body, ImageUrl: v.ImageURL}
	}
	return &rezifyv1.GetTemplateResponse{Template: &rezifyv1.Template{
		Key: row.Key, Version: row.Version, Content: pc, UsesSubscriber: row.UsesSubscriber, CreatedAt: timestamppb.New(row.CreatedAt),
	}}, nil
}

func (t *templates) SaveWorkflow(ctx context.Context, req *rezifyv1.SaveWorkflowRequest) (*rezifyv1.SaveWorkflowResponse, error) {
	env, err := environment(ctx, req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	w := req.GetWorkflow()
	if !keyRE.MatchString(req.GetKey()) || !keyRE.MatchString(w.GetCategory()) || !keyRE.MatchString(w.GetTemplateKey()) {
		return nil, invalid("key, workflow.category and workflow.template_key must be 1 to 64 lowercase letters, digits, _ and -")
	}
	if w.GetKey() != "" && w.GetKey() != req.GetKey() {
		return nil, invalid("workflow.key must be empty or match the key in the path")
	}
	lane, ok := laneNames[w.GetLane()]
	if !ok {
		return nil, invalid("workflow.lane must be transactional or bulk")
	}
	if w.GetCritical() && lane != "transactional" {
		return nil, invalid("a critical workflow must be transactional")
	}
	var capCount, capWindow *int32
	if fc := w.GetFrequencyCap(); fc != nil {
		if fc.GetCount() < 1 || fc.GetCount() > 100 || fc.GetWindowSeconds() < 60 || fc.GetWindowSeconds() > 604800 {
			return nil, invalid("workflow.frequency_cap needs a count of 1 to 100 and window_seconds of 60 to 604800")
		}
		if w.GetCritical() {
			return nil, invalid("a critical workflow ignores frequency caps: it cannot have one")
		}
		c, s := fc.GetCount(), fc.GetWindowSeconds()
		capCount, capWindow = &c, &s
	}
	mayCritical := mayCritical(ctx, env)
	errCritical := connect.NewError(connect.CodePermissionDenied, "critical workflows need the "+auth.ScopeWorkflowsCritical+" scope, or an admin role on the app")
	if w.GetCritical() && !mayCritical {
		return nil, errCritical
	}
	err = t.st.InEnv(ctx, env, func(q *db.Queries) error {
		// The template's lock orders this save against saves of the template, which check
		// whether a critical workflow sends it (SaveTemplate).
		if err := q.LockTemplateKey(ctx, db.LockTemplateKeyParams{Env: env.String(), Key: w.GetTemplateKey()}); err != nil {
			return err
		}
		// A critical workflow is changed only with the scope, decided by the upsert
		// itself: otherwise a key that edits copy could point it at another template and
		// keep it past preferences, or race a critical save and clear it.
		if _, err := q.UpsertWorkflow(ctx, db.UpsertWorkflowParams{
			ID: uuid.Must(uuid.NewV7()), EnvID: env, Key: req.GetKey(), Category: w.GetCategory(), Lane: lane,
			Critical: w.GetCritical(), TemplateKey: w.GetTemplateKey(), MayCritical: mayCritical,
			CapCount: capCount, CapWindowSeconds: capWindow, Inbox: w.GetInbox(),
		}); errors.Is(err, pgx.ErrNoRows) {
			return errCritical
		} else if err != nil {
			return err
		}
		return auditAs(ctx, q, env, "workflow.saved", "workflow:"+req.GetKey(), map[string]any{
			"category": w.GetCategory(), "lane": lane, "critical": w.GetCritical(), "template": w.GetTemplateKey(),
			"cap_count": capCount, "cap_window_seconds": capWindow, "inbox": w.GetInbox(),
		})
	})
	if errors.Is(err, errCritical) {
		return nil, errCritical
	}
	if err != nil {
		return nil, t.dbError("save workflow", err)
	}
	return &rezifyv1.SaveWorkflowResponse{}, nil
}

func (t *templates) GetWorkflow(ctx context.Context, req *rezifyv1.GetWorkflowRequest) (*rezifyv1.GetWorkflowResponse, error) {
	env, err := environment(ctx, req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	if !keyRE.MatchString(req.GetKey()) {
		return nil, invalid("key must be a workflow key")
	}
	var w db.Workflow
	err = t.st.InEnv(ctx, env, func(q *db.Queries) error {
		var err error
		w, err = q.GetWorkflow(ctx, db.GetWorkflowParams{EnvID: env, Key: req.GetKey()})
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, connect.NewError(connect.CodeNotFound, "workflow not found")
	}
	if err != nil {
		return nil, t.dbError("get workflow", err)
	}
	return &rezifyv1.GetWorkflowResponse{Workflow: workflowOut(w)}, nil
}

func workflowOut(w db.Workflow) *rezifyv1.Workflow {
	lane := rezifyv1.Lane_LANE_BULK
	if w.Lane == "transactional" {
		lane = rezifyv1.Lane_LANE_TRANSACTIONAL
	}
	out := &rezifyv1.Workflow{Key: w.Key, Category: w.Category, Lane: lane, Critical: w.Critical, TemplateKey: w.TemplateKey, Inbox: w.Inbox}
	if w.CapCount != nil && w.CapWindowSeconds != nil {
		out.FrequencyCap = &rezifyv1.FrequencyCap{Count: *w.CapCount, WindowSeconds: *w.CapWindowSeconds}
	}
	return out
}

// pageSize is a request's page size: 0 means the default, more than the maximum is refused.
func pageSize(n int32) (int32, error) {
	switch {
	case n == 0:
		return defaultLogPage, nil
	case n < 0 || n > maxLogPage:
		return 0, invalid("page_size must be 1 to 100")
	}
	return n, nil
}

// keyCursor is a page token over keys; a key is only [a-z0-9_-], checked on the way back.
func keyCursor(key string) string { return base64.RawURLEncoding.EncodeToString([]byte(key)) }

func parseKeyCursor(tok string) (string, error) {
	if tok == "" {
		return "", nil
	}
	b, err := base64.RawURLEncoding.DecodeString(tok)
	if err != nil || !keyRE.Match(b) {
		return "", errBadPageToken
	}
	return string(b), nil
}

func (t *templates) ListTemplates(ctx context.Context, req *rezifyv1.ListTemplatesRequest) (*rezifyv1.ListTemplatesResponse, error) {
	env, err := environment(ctx, req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	n, err := pageSize(req.GetPageSize())
	if err != nil {
		return nil, err
	}
	after, err := parseKeyCursor(req.GetPageToken())
	if err != nil {
		return nil, err
	}
	var rows []db.ListTemplatesPageRow
	if err := t.st.InEnv(ctx, env, func(q *db.Queries) error {
		var err error
		rows, err = q.ListTemplatesPage(ctx, db.ListTemplatesPageParams{EnvID: env, After: after, N: n + 1})
		return err
	}); err != nil {
		return nil, t.dbError("list templates", err)
	}
	out := &rezifyv1.ListTemplatesResponse{}
	if len(rows) > int(n) {
		rows = rows[:n]
		out.NextPageToken = keyCursor(rows[n-1].Key)
	}
	for _, r := range rows {
		out.Templates = append(out.Templates, &rezifyv1.TemplateSummary{
			Key: r.Key, Version: r.Version, Title: r.Title, UsesSubscriber: r.UsesSubscriber, UpdatedAt: timestamppb.New(r.CreatedAt),
		})
	}
	return out, nil
}

func (t *templates) ListTemplateVersions(ctx context.Context, req *rezifyv1.ListTemplateVersionsRequest) (*rezifyv1.ListTemplateVersionsResponse, error) {
	env, err := environment(ctx, req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	if !keyRE.MatchString(req.GetKey()) {
		return nil, invalid("key must be a template key")
	}
	n, err := pageSize(req.GetPageSize())
	if err != nil {
		return nil, err
	}
	var before int64
	if tok := req.GetPageToken(); tok != "" {
		b, err := base64.RawURLEncoding.DecodeString(tok)
		if err == nil {
			before, err = strconv.ParseInt(string(b), 10, 32)
		}
		if err != nil || before < 2 {
			return nil, errBadPageToken
		}
	}
	var rows []db.ListTemplateVersionsPageRow
	if err := t.st.InEnv(ctx, env, func(q *db.Queries) error {
		var err error
		rows, err = q.ListTemplateVersionsPage(ctx, db.ListTemplateVersionsPageParams{EnvID: env, Key: req.GetKey(), Before: int32(before), N: n + 1}) //nolint:gosec // parsed with bitSize 32
		return err
	}); err != nil {
		return nil, t.dbError("list template versions", err)
	}
	if len(rows) == 0 && before == 0 {
		return nil, connect.NewError(connect.CodeNotFound, "template not found")
	}
	out := &rezifyv1.ListTemplateVersionsResponse{}
	if len(rows) > int(n) {
		rows = rows[:n]
		out.NextPageToken = base64.RawURLEncoding.EncodeToString([]byte(strconv.Itoa(int(rows[n-1].Version))))
	}
	for _, r := range rows {
		out.Versions = append(out.Versions, &rezifyv1.TemplateVersion{Version: r.Version, CreatedBy: r.CreatedBy, CreatedAt: timestamppb.New(r.CreatedAt)})
	}
	return out, nil
}

// maxPreviewSample bounds the sample payload and subscriber of a preview, as a send's
// payload is bounded.
const maxPreviewSample = 64 << 10

func (t *templates) RenderPreview(ctx context.Context, req *rezifyv1.RenderPreviewRequest) (*rezifyv1.RenderPreviewResponse, error) {
	if _, err := environment(ctx, req.GetEnvironmentId()); err != nil {
		return nil, err
	}
	c, uses, err := templateContent(req.GetContent())
	if err != nil {
		return nil, err
	}
	payload, err := protojson.Marshal(req.GetPayload())
	if err != nil || len(payload) > maxPreviewSample {
		return nil, invalid("payload must be a JSON object of at most 64 KiB")
	}
	var subscriber map[string]any
	if s := req.GetSubscriber(); s != nil {
		if b, err := protojson.Marshal(s); err != nil || len(b) > maxPreviewSample {
			return nil, invalid("subscriber must be a JSON object of at most 64 KiB")
		}
		subscriber = s.AsMap()
	}
	if loc := req.GetLocale(); loc != "" {
		if _, ok := c.Localized[loc]; !ok {
			return nil, invalid("the content has no variant for this locale")
		}
	}
	c.Templated, c.Payload = true, payload
	r, err := pipeline.NewRenderer(c)
	if err == nil {
		var m pipeline.Message
		if m, err = r.Message(req.GetLocale(), subscriber); err == nil {
			return &rezifyv1.RenderPreviewResponse{Title: m.Title, Body: m.Body, ImageUrl: m.ImageURL, Data: m.Data, UsesSubscriber: uses}, nil
		}
	}
	// A render error names the rule a template broke (a limit, a size), never data.
	return nil, invalid(err.Error())
}

func (t *templates) ListWorkflows(ctx context.Context, req *rezifyv1.ListWorkflowsRequest) (*rezifyv1.ListWorkflowsResponse, error) {
	env, err := environment(ctx, req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	n, err := pageSize(req.GetPageSize())
	if err != nil {
		return nil, err
	}
	after, err := parseKeyCursor(req.GetPageToken())
	if err != nil {
		return nil, err
	}
	var rows []db.Workflow
	if err := t.st.InEnv(ctx, env, func(q *db.Queries) error {
		var err error
		rows, err = q.ListWorkflowsPage(ctx, db.ListWorkflowsPageParams{EnvID: env, After: after, N: n + 1})
		return err
	}); err != nil {
		return nil, t.dbError("list workflows", err)
	}
	out := &rezifyv1.ListWorkflowsResponse{}
	if len(rows) > int(n) {
		rows = rows[:n]
		out.NextPageToken = keyCursor(rows[n-1].Key)
	}
	for _, w := range rows {
		out.Workflows = append(out.Workflows, workflowOut(w))
	}
	return out, nil
}

// actorRef is the caller as one string, such as "service:<id>" or "member:<id>".
func actorRef(c caller) string {
	kind, id := c.actor()
	return kind + ":" + id
}
