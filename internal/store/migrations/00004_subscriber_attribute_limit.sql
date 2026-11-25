-- +goose Up

-- The API limits each request's attributes, but upserts merge them into the stored
-- object, so the limit must hold on the stored value. This CHECK is that limit, for every
-- code path. 10240 bytes of jsonb text is about 8 KiB of compact JSON.
-- +goose StatementBegin
CREATE FUNCTION rezify_jsonb_key_count(j jsonb) RETURNS integer
    LANGUAGE sql IMMUTABLE STRICT PARALLEL SAFE
    AS $$ SELECT count(*)::integer FROM jsonb_object_keys(j) $$;
-- +goose StatementEnd

ALTER TABLE subscribers ADD CONSTRAINT subscribers_attributes_limit
    CHECK (rezify_jsonb_key_count(attributes) <= 50 AND octet_length(attributes::text) <= 10240);

-- +goose Down
ALTER TABLE subscribers DROP CONSTRAINT subscribers_attributes_limit;
DROP FUNCTION rezify_jsonb_key_count(jsonb);
