package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"regexp"
	"strings"
	"time"
	_ "time/tzdata" // the distroless image has no zoneinfo; timezones are validated against this copy
	"unicode/utf8"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	rezifyv1 "github.com/rezify-labs/rezify/internal/gen/rezify/v1"
	"github.com/rezify-labs/rezify/internal/provider/unifiedpush"
	"github.com/rezify-labs/rezify/internal/provider/webpush"
	"github.com/rezify-labs/rezify/internal/store"
	"github.com/rezify-labs/rezify/internal/store/db"
)

const (
	maxAttributes     = 50
	maxAttributeBytes = 8 << 10
	maxKeyLen         = 64
	maxTokenLen       = 4096
)

var localeRE = regexp.MustCompile(`^[A-Za-z]{2,3}(-[A-Za-z0-9]{2,8})*$`)

type subscribers struct {
	st          *store.Store
	log         *slog.Logger
	pushServers func() ([]string, bool) // allowed UnifiedPush servers; nil allows none
}

// allowedPushServers lists the allowed UnifiedPush servers (nil: none configured, which
// unifiedpush.Normalize reads as none allowed), and false while the list is not known.
func (s *subscribers) allowedPushServers() ([]string, bool) {
	if s.pushServers == nil {
		return nil, true
	}
	return s.pushServers()
}

func invalid(msg string) error { return connect.NewError(connect.CodeInvalidArgument, msg) }

// dbError turns database errors caused by the caller's input into InvalidArgument and
// hides everything else as an internal error; the log keeps the operation only.
func (s *subscribers) dbError(op string, err error) error {
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		switch {
		case pg.Code == "23514" && pg.ConstraintName == "subscribers_attributes_limit":
			return invalid("attributes would exceed 50 keys or about 8 KiB in total")
		case pg.Code == "23514" && (pg.ConstraintName == "notifications_audience_check" || pg.ConstraintName == "notifications_content_check"):
			return invalid("the notification is too large")
		case pg.Code == "22021" || pg.Code == "22P05": // bytes PostgreSQL text cannot hold
			return invalid("text must not contain NUL characters")
		}
	}
	s.log.Error("api: "+op+" failed", "err", err)
	return connect.NewError(connect.CodeInternal, "internal error")
}

// hasNUL reports a NUL byte, which PostgreSQL text and jsonb reject.
func hasNUL(s string) bool { return strings.IndexByte(s, 0) >= 0 }

func validExternalID(id string) error {
	if id == "" || len(id) > 255 || !utf8.ValidString(id) || hasNUL(id) {
		return invalid("external_id must be 1 to 255 characters")
	}
	return nil
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func (s *subscribers) UpsertSubscriber(ctx context.Context, req *rezifyv1.UpsertSubscriberRequest) (*rezifyv1.UpsertSubscriberResponse, error) {
	env, err := environment(ctx, req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	if err := validExternalID(req.GetExternalId()); err != nil {
		return nil, err
	}
	if l := req.GetLocale(); l != "" && (len(l) > 35 || !localeRE.MatchString(l)) {
		return nil, invalid("locale must be a BCP 47 tag such as bn-BD")
	}
	if err := validTimezone(req.GetTimezone()); err != nil {
		return nil, err
	}
	attrs, err := encodeAttributes(req.GetAttributes())
	if err != nil {
		return nil, err
	}
	var row db.Subscriber
	err = s.st.InEnv(ctx, env, func(q *db.Queries) error {
		row, err = q.UpsertSubscriber(ctx, db.UpsertSubscriberParams{
			ID: uuid.Must(uuid.NewV7()), EnvID: env, ExternalID: req.GetExternalId(),
			Locale: optional(req.GetLocale()), Timezone: optional(req.GetTimezone()), Attributes: attrs,
		})
		return err
	})
	if err != nil {
		return nil, s.dbError("upsert subscriber", err)
	}
	sub, err := toSubscriber(row)
	if err != nil {
		return nil, s.dbError("encode subscriber", err)
	}
	return &rezifyv1.UpsertSubscriberResponse{Subscriber: sub}, nil
}

func (s *subscribers) GetSubscriber(ctx context.Context, req *rezifyv1.GetSubscriberRequest) (*rezifyv1.GetSubscriberResponse, error) {
	env, err := environment(ctx, req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	if err := validExternalID(req.GetExternalId()); err != nil {
		return nil, err
	}
	var row db.Subscriber
	err = s.st.InEnv(ctx, env, func(q *db.Queries) error {
		row, err = q.GetSubscriberByExternalID(ctx, db.GetSubscriberByExternalIDParams{EnvID: env, ExternalID: req.GetExternalId()})
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, connect.NewError(connect.CodeNotFound, "subscriber not found")
	}
	if err != nil {
		return nil, s.dbError("get subscriber", err)
	}
	sub, err := toSubscriber(row)
	if err != nil {
		return nil, s.dbError("encode subscriber", err)
	}
	return &rezifyv1.GetSubscriberResponse{Subscriber: sub}, nil
}

// Which providers can deliver to which platforms.
// MaxServerDevicesPerSubscriber is how many devices a subscriber keeps active when
// backends register them; the client API keeps fewer (MaxDevicesPerSubscriber).
const MaxServerDevicesPerSubscriber = 100

var providerPlatforms = map[rezifyv1.Provider]map[rezifyv1.Platform]bool{
	rezifyv1.Provider_PROVIDER_FCM:         {rezifyv1.Platform_PLATFORM_ANDROID: true, rezifyv1.Platform_PLATFORM_IOS: true, rezifyv1.Platform_PLATFORM_WEB: true},
	rezifyv1.Provider_PROVIDER_APNS:        {rezifyv1.Platform_PLATFORM_IOS: true},
	rezifyv1.Provider_PROVIDER_WEBPUSH:     {rezifyv1.Platform_PLATFORM_WEB: true},
	rezifyv1.Provider_PROVIDER_HMS:         {rezifyv1.Platform_PLATFORM_ANDROID: true},
	rezifyv1.Provider_PROVIDER_XIAOMI:      {rezifyv1.Platform_PLATFORM_ANDROID: true},
	rezifyv1.Provider_PROVIDER_OPPO:        {rezifyv1.Platform_PLATFORM_ANDROID: true},
	rezifyv1.Provider_PROVIDER_VIVO:        {rezifyv1.Platform_PLATFORM_ANDROID: true},
	rezifyv1.Provider_PROVIDER_HONOR:       {rezifyv1.Platform_PLATFORM_ANDROID: true},
	rezifyv1.Provider_PROVIDER_UNIFIEDPUSH: {rezifyv1.Platform_PLATFORM_ANDROID: true},
}

var (
	platformNames = map[rezifyv1.Platform]string{rezifyv1.Platform_PLATFORM_ANDROID: "android", rezifyv1.Platform_PLATFORM_IOS: "ios", rezifyv1.Platform_PLATFORM_WEB: "web"}
	providerNames = map[rezifyv1.Provider]string{
		rezifyv1.Provider_PROVIDER_FCM: "fcm", rezifyv1.Provider_PROVIDER_APNS: "apns", rezifyv1.Provider_PROVIDER_WEBPUSH: "webpush",
		rezifyv1.Provider_PROVIDER_HMS: "hms", rezifyv1.Provider_PROVIDER_XIAOMI: "xiaomi", rezifyv1.Provider_PROVIDER_OPPO: "oppo",
		rezifyv1.Provider_PROVIDER_VIVO: "vivo", rezifyv1.Provider_PROVIDER_HONOR: "honor",
		rezifyv1.Provider_PROVIDER_UNIFIEDPUSH: "unifiedpush",
	}
)

// installationID checks an optional installation id and returns it as stored.
func installationID(id string) (*string, error) {
	if id == "" {
		return nil, nil
	}
	if len(id) > 128 || !utf8.ValidString(id) || hasNUL(id) {
		return nil, invalid("installation_id must be at most 128 bytes")
	}
	return &id, nil
}

func validToken(token string) error {
	if token == "" || len(token) > maxTokenLen || hasNUL(token) {
		return invalid("token must be 1 to 4096 characters")
	}
	return nil
}

// deviceToken checks a token being registered and returns the form it is stored in. A
// web push token is a subscription naming the URL Rezify will send to, so it must be on
// a known push service; it is stored in one canonical form so the same subscription is
// one device.
//
// A UnifiedPush token is the same JSON, naming a push server the app chose: it must be
// one an admin has allowed.
func (s *subscribers) deviceToken(provider rezifyv1.Provider, token string) (string, error) {
	if err := validToken(token); err != nil {
		return "", err
	}
	if provider == rezifyv1.Provider_PROVIDER_UNIFIEDPUSH {
		hosts, known := s.allowedPushServers()
		if !known {
			return "", connect.NewError(connect.CodeUnavailable, "the push server list is not available yet; try again")
		}
		n, err := unifiedpush.Normalize(token, hosts)
		if err != nil {
			return "", invalid("a UnifiedPush token must be the endpoint and keys as JSON, with an https endpoint on a push server an admin has allowed")
		}
		return n, nil
	}
	if provider != rezifyv1.Provider_PROVIDER_WEBPUSH {
		return token, nil
	}
	n, err := webpush.Normalize(token)
	if err != nil {
		return "", invalid("a web push token must be the browser's push subscription JSON, with an https endpoint on a known push service")
	}
	return n, nil
}

// storedToken finds the stored form of a token being deactivated. A web push
// subscription that no longer passes the checks is still looked up, as given.
func (s *subscribers) storedToken(provider rezifyv1.Provider, token string) (string, error) {
	if err := validToken(token); err != nil {
		return "", err
	}
	if provider == rezifyv1.Provider_PROVIDER_UNIFIEDPUSH {
		if hosts, _ := s.allowedPushServers(); hosts != nil {
			if n, err := unifiedpush.Normalize(token, hosts); err == nil {
				return n, nil
			}
		}
		return token, nil
	}
	if provider == rezifyv1.Provider_PROVIDER_WEBPUSH {
		if n, err := webpush.Normalize(token); err == nil {
			return n, nil
		}
	}
	return token, nil
}

func (s *subscribers) RegisterDevice(ctx context.Context, req *rezifyv1.RegisterDeviceRequest) (*rezifyv1.RegisterDeviceResponse, error) {
	env, err := environment(ctx, req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	platform, provider := req.GetPlatform(), req.GetProvider()
	if !providerPlatforms[provider][platform] {
		return nil, invalid("provider cannot deliver to this platform")
	}
	token, err := s.deviceToken(provider, req.GetToken())
	if err != nil {
		return nil, err
	}
	if ext := req.GetSubscriberExternalId(); ext != "" {
		if err := validExternalID(ext); err != nil {
			return nil, err
		}
	}
	if len(req.GetAppVersion()) > 64 || len(req.GetManufacturer()) > 64 || hasNUL(req.GetAppVersion()) || hasNUL(req.GetManufacturer()) {
		return nil, invalid("app_version and manufacturer must be at most 64 characters")
	}
	inst, err := installationID(req.GetInstallationId())
	if err != nil {
		return nil, err
	}
	var row db.Device
	err = s.st.InEnv(ctx, env, func(q *db.Queries) error {
		var subID *uuid.UUID
		if ext := req.GetSubscriberExternalId(); ext != "" {
			sub, err := q.UpsertSubscriber(ctx, db.UpsertSubscriberParams{
				ID: uuid.Must(uuid.NewV7()), EnvID: env, ExternalID: ext, Attributes: json.RawMessage(`{}`),
			})
			if err != nil {
				return err
			}
			subID = &sub.ID
		}
		row, err = q.UpsertDevice(ctx, db.UpsertDeviceParams{
			ID: uuid.Must(uuid.NewV7()), EnvID: env, SubscriberID: subID,
			Platform: platformNames[platform], Provider: providerNames[provider], Token: token,
			AppVersion: optional(req.GetAppVersion()), Manufacturer: optional(req.GetManufacturer()), InstallationID: inst,
		})
		if err != nil || subID == nil {
			return err
		}
		// Bounds what one subscriber costs every send: only the most recently seen
		// devices stay active.
		return q.DeactivateExcessDevices(ctx, db.DeactivateExcessDevicesParams{EnvID: env, SubscriberID: *subID, Keep: MaxServerDevicesPerSubscriber})
	})
	if err != nil {
		return nil, s.dbError("register device", err)
	}
	return &rezifyv1.RegisterDeviceResponse{Device: &rezifyv1.Device{
		Id: row.ID.String(), SubscriberExternalId: req.GetSubscriberExternalId(), Platform: platform,
		Provider: provider, Active: row.Active, LastSeenAt: timestamppb.New(row.LastSeenAt),
	}}, nil
}

func (s *subscribers) DeactivateDevice(ctx context.Context, req *rezifyv1.DeactivateDeviceRequest) (*rezifyv1.DeactivateDeviceResponse, error) {
	env, err := environment(ctx, req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	name, ok := providerNames[req.GetProvider()]
	if !ok {
		return nil, invalid("provider is required")
	}
	token, err := s.storedToken(req.GetProvider(), req.GetToken())
	if err != nil {
		return nil, err
	}
	var n int64
	err = s.st.InEnv(ctx, env, func(q *db.Queries) error {
		n, err = q.DeactivateDevice(ctx, db.DeactivateDeviceParams{EnvID: env, Provider: name, Token: token})
		return err
	})
	if err != nil {
		return nil, s.dbError("deactivate device", err)
	}
	return &rezifyv1.DeactivateDeviceResponse{Deactivated: n > 0}, nil
}

func encodeAttributes(attrs *structpb.Struct) (json.RawMessage, error) {
	if attrs == nil || len(attrs.GetFields()) == 0 {
		return json.RawMessage(`{}`), nil
	}
	if len(attrs.GetFields()) > maxAttributes {
		return nil, invalid("at most 50 attributes")
	}
	for k, v := range attrs.GetFields() {
		if k == "" || len(k) > maxKeyLen || hasNUL(k) {
			return nil, invalid("attribute names must be 1 to 64 characters without NUL")
		}
		if valueHasNUL(v) {
			return nil, invalid("attribute values must not contain NUL characters")
		}
	}
	b, err := protojson.Marshal(attrs)
	if err != nil || len(b) > maxAttributeBytes {
		return nil, invalid("attributes must be at most 8 KiB as JSON")
	}
	return b, nil
}

func valueHasNUL(v *structpb.Value) bool {
	switch k := v.GetKind().(type) {
	case *structpb.Value_StringValue:
		return hasNUL(k.StringValue)
	case *structpb.Value_StructValue:
		for name, f := range k.StructValue.GetFields() {
			if hasNUL(name) || valueHasNUL(f) {
				return true
			}
		}
	case *structpb.Value_ListValue:
		for _, e := range k.ListValue.GetValues() {
			if valueHasNUL(e) {
				return true
			}
		}
	}
	return false
}

func toSubscriber(row db.Subscriber) (*rezifyv1.Subscriber, error) {
	attrs := &structpb.Struct{}
	if err := protojson.Unmarshal(row.Attributes, attrs); err != nil {
		return nil, err
	}
	deref := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	return &rezifyv1.Subscriber{
		Id: row.ID.String(), ExternalId: row.ExternalID, Locale: deref(row.Locale), Timezone: deref(row.Timezone),
		Attributes: attrs, CreatedAt: timestamppb.New(row.CreatedAt), UpdatedAt: timestamppb.New(row.UpdatedAt),
	}, nil
}

// validTimezone accepts "" (keep the current one) or an IANA name.
func validTimezone(tz string) error {
	if tz == "" {
		return nil
	}
	if _, err := time.LoadLocation(tz); err != nil || tz == "Local" || len(tz) > 64 {
		return invalid("timezone must be an IANA name such as Asia/Dhaka")
	}
	return nil
}

// prefixEnd is the end of a prefix's range in the "C" collation: no valid UTF-8 text
// that starts with prefix sorts at or after prefix+U+10FFFF, save one starting with that
// very noncharacter.
func prefixEnd(prefix string) string { return prefix + "\U0010FFFF" }

func (s *subscribers) ListSubscribers(ctx context.Context, req *rezifyv1.ListSubscribersRequest) (*rezifyv1.ListSubscribersResponse, error) {
	env, err := environment(ctx, req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	n, err := pageSize(req.GetPageSize())
	if err != nil {
		return nil, err
	}
	prefix := req.GetPrefix()
	if len(prefix) > 255 || !utf8.ValidString(prefix) || strings.ContainsRune(prefix, 0) {
		return nil, invalid("prefix must be at most 255 characters")
	}
	var after string
	if tok := req.GetPageToken(); tok != "" {
		b, err := base64.RawURLEncoding.DecodeString(tok)
		if err != nil || validExternalID(string(b)) != nil {
			return nil, errBadPageToken
		}
		after = string(b)
	}
	hi := ""
	if prefix != "" {
		hi = prefixEnd(prefix)
	}
	var rows []db.Subscriber
	if err := s.st.InEnv(ctx, env, func(q *db.Queries) error {
		var err error
		rows, err = q.ListSubscribersPage(ctx, db.ListSubscribersPageParams{EnvID: env, After: after, Lo: prefix, Hi: hi, N: n + 1})
		return err
	}); err != nil {
		return nil, s.dbError("list subscribers", err)
	}
	out := &rezifyv1.ListSubscribersResponse{}
	if len(rows) > int(n) {
		rows = rows[:n]
		out.NextPageToken = base64.RawURLEncoding.EncodeToString([]byte(rows[n-1].ExternalID))
	}
	for _, r := range rows {
		sub, err := toSubscriber(r)
		if err != nil {
			return nil, s.dbError("encode subscriber", err)
		}
		out.Subscribers = append(out.Subscribers, sub)
	}
	return out, nil
}

func (s *subscribers) ListDevices(ctx context.Context, req *rezifyv1.ListDevicesRequest) (*rezifyv1.ListDevicesResponse, error) {
	env, err := environment(ctx, req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	if err := validExternalID(req.GetExternalId()); err != nil {
		return nil, err
	}
	var rows []db.ListSubscriberDevicesRow
	err = s.st.InEnv(ctx, env, func(q *db.Queries) error {
		sub, err := q.GetSubscriberByExternalID(ctx, db.GetSubscriberByExternalIDParams{EnvID: env, ExternalID: req.GetExternalId()})
		if err != nil {
			return err
		}
		rows, err = q.ListSubscriberDevices(ctx, db.ListSubscriberDevicesParams{EnvID: env, SubscriberID: sub.ID})
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, connect.NewError(connect.CodeNotFound, "subscriber not found")
	}
	if err != nil {
		return nil, s.dbError("list devices", err)
	}
	platforms, providers := map[string]rezifyv1.Platform{}, map[string]rezifyv1.Provider{}
	for k, v := range platformNames {
		platforms[v] = k
	}
	for k, v := range providerNames {
		providers[v] = k
	}
	out := &rezifyv1.ListDevicesResponse{}
	for _, r := range rows {
		d := &rezifyv1.Device{Id: r.ID.String(), SubscriberExternalId: req.GetExternalId(), Platform: platforms[r.Platform], Provider: providers[r.Provider], Active: r.Active, LastSeenAt: timestamppb.New(r.LastSeenAt)}
		if r.AppVersion != nil {
			d.AppVersion = *r.AppVersion
		}
		if r.Manufacturer != nil {
			d.Manufacturer = *r.Manufacturer
		}
		out.Devices = append(out.Devices, d)
	}
	return out, nil
}
