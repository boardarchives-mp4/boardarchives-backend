-- +goose Up
-- What the files of a video count for in the storage limit: an estimate until
-- the video is processed, then their real size. Ignored once files_deleted_at is set.
ALTER TABLE videos ADD COLUMN stored_bytes bigint NOT NULL DEFAULT 0;
UPDATE videos SET stored_bytes = 2 * size_bytes;
ALTER TABLE videos ALTER COLUMN stored_bytes DROP DEFAULT;

-- +goose Down
ALTER TABLE videos DROP COLUMN stored_bytes;
