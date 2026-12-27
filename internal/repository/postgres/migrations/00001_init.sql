-- +goose Up
CREATE TABLE boards (
    id            text PRIMARY KEY,
    name          text NOT NULL,
    position      int  NOT NULL UNIQUE,
    angle_min     int,
    angle_max     int,
    angle_default int,
    CHECK (num_nulls(angle_min, angle_max, angle_default) IN (0, 3)),
    CHECK (angle_default BETWEEN angle_min AND angle_max)
);

INSERT INTO boards (id, name, position, angle_min, angle_max, angle_default) VALUES
    ('kilterboard', 'Kilterboard', 1, 0, 70, 40),
    ('moonboard',   'Moonboard',   2, NULL, NULL, NULL),
    ('personal',    'Personal',    3, NULL, NULL, NULL),
    ('outdoor',     'Outdoor',     4, NULL, NULL, NULL);

CREATE TABLE moderators (
    id            uuid PRIMARY KEY,
    email         text NOT NULL UNIQUE CHECK (email = lower(email)),
    display_name  text NOT NULL,
    password_hash text NOT NULL,
    disabled_at   timestamptz,
    created_at    timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE sessions (
    token_hash   bytea PRIMARY KEY,
    moderator_id uuid NOT NULL REFERENCES moderators ON DELETE CASCADE,
    expires_at   timestamptz NOT NULL,
    created_at   timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX sessions_moderator ON sessions (moderator_id);

-- One row per POST /uploads. Also the record of consent: who (username), when,
-- and from where (keyed hash of the IP address).
CREATE TABLE submissions (
    id                 uuid PRIMARY KEY,
    instagram_username text NOT NULL,
    message            text,
    upload_token_hash  bytea NOT NULL,
    consent_at         timestamptz NOT NULL,
    consent_ip_hash    bytea,
    anonymized_at      timestamptz,
    created_at         timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE videos (
    id                uuid PRIMARY KEY,
    submission_id     uuid NOT NULL REFERENCES submissions,
    status            text NOT NULL DEFAULT 'pending_upload' CHECK (status IN (
        'pending_upload', 'processing', 'pending_review', 'approved', 'publishing', 'published',
        'rejected', 'expired', 'processing_failed', 'publishing_failed', 'removed')),
    content_type      text NOT NULL,
    size_bytes        bigint NOT NULL,
    boulder_name      text NOT NULL,
    grade             text NOT NULL,
    board_id          text NOT NULL REFERENCES boards,
    angle             int,
    upload_expires_at timestamptz NOT NULL,

    duration_seconds  double precision,
    width             int,
    height            int,
    processed_at      timestamptz,
    files_deleted_at  timestamptz,

    caption           text,
    reviewed_by       uuid REFERENCES moderators,
    reviewed_at       timestamptz,
    rejection_reason  text,
    rejection_note    text,
    last_error        text,

    ig_container_id         text,
    ig_container_created_at timestamptz,
    ig_publish_requested_at timestamptz,
    ig_media_id             text UNIQUE,
    instagram_url           text,
    instagram_shortcode     text UNIQUE,

    moderators_notified_at timestamptz,
    created_at        timestamptz NOT NULL DEFAULT now(),
    updated_at        timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX videos_queue ON videos (status, created_at, id);
CREATE INDEX videos_submission ON videos (submission_id);

CREATE TABLE takedown_requests (
    id                  uuid PRIMARY KEY,
    status              text NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'removed', 'declined')),
    video_id            uuid REFERENCES videos,
    instagram_url       text NOT NULL,
    instagram_shortcode text,
    reason              text NOT NULL,
    details             text,
    contact_email       text,
    note                text,
    resolved_by         uuid REFERENCES moderators,
    resolved_at         timestamptz,
    anonymized_at       timestamptz,
    moderators_notified_at timestamptz,
    created_at          timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX takedowns_queue ON takedown_requests (status, created_at, id);

CREATE TABLE jobs (
    id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    kind         text NOT NULL CHECK (kind IN ('process', 'publish', 'delete_files')),
    video_id     uuid NOT NULL REFERENCES videos,
    status       text NOT NULL DEFAULT 'queued' CHECK (status IN ('queued', 'running', 'done', 'failed')),
    attempts     int NOT NULL DEFAULT 0,
    max_attempts int NOT NULL,
    run_at       timestamptz NOT NULL DEFAULT now(),
    locked_until timestamptz,
    last_error   text,
    created_at   timestamptz NOT NULL DEFAULT now(),
    finished_at  timestamptz
);
-- A video never has two active jobs of the same kind.
CREATE UNIQUE INDEX jobs_one_active ON jobs (kind, video_id) WHERE status IN ('queued', 'running');
-- Posts go out one at a time, even with several workers.
CREATE UNIQUE INDEX jobs_one_publishing ON jobs (kind) WHERE kind = 'publish' AND status = 'running';
CREATE INDEX jobs_due ON jobs (kind, run_at) WHERE status IN ('queued', 'running');

CREATE TABLE rate_limits (
    key       text PRIMARY KEY,
    count     int NOT NULL,
    resets_at timestamptz NOT NULL
);

-- At most one row: the account the app publishes to.
CREATE TABLE instagram_token (
    singleton    boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    ciphertext   bytea NOT NULL,
    expires_at   timestamptz,
    refreshed_at timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE instagram_token, rate_limits, jobs, takedown_requests, videos, submissions, sessions, moderators, boards;
