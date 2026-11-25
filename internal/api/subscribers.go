package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"regexp"
	"time"
	_ "time/tzdata" // the distroless image has no zoneinfo; timezones are validated against this copy
	"unicode/utf8"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	rezifyv1 "github.com/rezify-labs/rezify/internal/gen/rezify/v1"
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
	st  *store.Store
	log *slog.Logger
}

func invalid(msg string) error { return connect.NewError(connect.CodeInvalidArgument, msg) }

// internal hides database details from callers; the log keeps the procedure only.
func (s *subscribers) internal(op string, err error) error {
	s.log.Error("api: "+op+" failed", "err", err)
	return connect.NewError(connect.CodeInternal, "internal error")
}

func validExternalID(id string) error {
	if id == "" || len(id) > 255 || !utf8.ValidString(id) {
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
	if tz := req.GetTimezone(); tz != "" {
		if _, err := time.LoadLocation(tz); err != nil || tz == "Local" || len(tz) > 64 {
			return nil, invalid("timezone must be an IANA name such as Asia/Dhaka")
		}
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
		return nil, s.internal("upsert subscriber", err)
	}
	sub, err := toSubscriber(row)
	if err != nil {
		return nil, s.internal("encode subscriber", err)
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
		return nil, s.internal("get subscriber", err)
	}
	sub, err := toSubscriber(row)
	if err != nil {
		return nil, s.internal("encode subscriber", err)
	}
	return &rezifyv1.GetSubscriberResponse{Subscriber: sub}, nil
}

// Which providers can deliver to which platforms.
var providerPlatforms = map[rezifyv1.Provider]map[rezifyv1.Platform]bool{
	rezifyv1.Provider_PROVIDER_FCM:     {rezifyv1.Platform_PLATFORM_ANDROID: true, rezifyv1.Platform_PLATFORM_IOS: true, rezifyv1.Platform_PLATFORM_WEB: true},
	rezifyv1.Provider_PROVIDER_APNS:    {rezifyv1.Platform_PLATFORM_IOS: true},
	rezifyv1.Provider_PROVIDER_WEBPUSH: {rezifyv1.Platform_PLATFORM_WEB: true},
	rezifyv1.Provider_PROVIDER_HMS:     {rezifyv1.Platform_PLATFORM_ANDROID: true},
}

var (
	platformNames = map[rezifyv1.Platform]string{rezifyv1.Platform_PLATFORM_ANDROID: "android", rezifyv1.Platform_PLATFORM_IOS: "ios", rezifyv1.Platform_PLATFORM_WEB: "web"}
	providerNames = map[rezifyv1.Provider]string{rezifyv1.Provider_PROVIDER_FCM: "fcm", rezifyv1.Provider_PROVIDER_APNS: "apns", rezifyv1.Provider_PROVIDER_WEBPUSH: "webpush", rezifyv1.Provider_PROVIDER_HMS: "hms"}
)

func validToken(token string) error {
	if token == "" || len(token) > maxTokenLen {
		return invalid("token must be 1 to 4096 characters")
	}
	return nil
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
	if err := validToken(req.GetToken()); err != nil {
		return nil, err
	}
	if ext := req.GetSubscriberExternalId(); ext != "" {
		if err := validExternalID(ext); err != nil {
			return nil, err
		}
	}
	if len(req.GetAppVersion()) > 64 || len(req.GetManufacturer()) > 64 {
		return nil, invalid("app_version and manufacturer must be at most 64 characters")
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
			Platform: platformNames[platform], Provider: providerNames[provider], Token: req.GetToken(),
			AppVersion: optional(req.GetAppVersion()), Manufacturer: optional(req.GetManufacturer()),
		})
		return err
	})
	if err != nil {
		return nil, s.internal("register device", err)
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
	if err := validToken(req.GetToken()); err != nil {
		return nil, err
	}
	var n int64
	err = s.st.InEnv(ctx, env, func(q *db.Queries) error {
		n, err = q.DeactivateDevice(ctx, db.DeactivateDeviceParams{EnvID: env, Provider: name, Token: req.GetToken()})
		return err
	})
	if err != nil {
		return nil, s.internal("deactivate device", err)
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
	for k := range attrs.GetFields() {
		if k == "" || len(k) > maxKeyLen {
			return nil, invalid("attribute names must be 1 to 64 characters")
		}
	}
	b, err := protojson.Marshal(attrs)
	if err != nil || len(b) > maxAttributeBytes {
		return nil, invalid("attributes must be at most 8 KiB as JSON")
	}
	return b, nil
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
