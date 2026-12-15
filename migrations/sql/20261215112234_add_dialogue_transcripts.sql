-- +goose Up
-- One searchable transcript per media file and language, derived from the
-- file's subtitles and rebuilt on demand. status, the lease columns and
-- retry_after let every node share one build per key and one backoff.
-- payload_version is the PayloadVersion of the server that claimed the row: a
-- server rebuilds older rows and never takes a newer one.
CREATE TABLE public.dialogue_transcripts (
    media_file_id    integer     NOT NULL REFERENCES public.media_files (id) ON DELETE CASCADE,
    language         text        NOT NULL,
    status           text        NOT NULL CHECK (status IN ('building', 'complete', 'failed')),
    payload_version  integer     NOT NULL CHECK (payload_version > 0),
    file_hash        text        NOT NULL,
    file_size        bigint      NOT NULL,
    duration_seconds integer     NOT NULL,
    source           jsonb       NOT NULL,
    cue_count        integer,
    payload          bytea,
    failure_count    integer     NOT NULL DEFAULT 0,
    last_error       text,
    retry_after      timestamptz,
    claimed_by       text,
    claim_expires_at timestamptz,
    updated_at       timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (media_file_id, language),
    CHECK (status <> 'complete' OR (payload IS NOT NULL AND cue_count IS NOT NULL))
);

-- +goose Down
DROP TABLE IF EXISTS public.dialogue_transcripts;
