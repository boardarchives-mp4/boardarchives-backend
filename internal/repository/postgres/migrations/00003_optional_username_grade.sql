-- +goose Up
-- NULL: the uploader did not say.
ALTER TABLE submissions ALTER COLUMN instagram_username DROP NOT NULL;
ALTER TABLE videos ALTER COLUMN grade DROP NOT NULL;

-- +goose Down
UPDATE submissions SET instagram_username = '' WHERE instagram_username IS NULL;
UPDATE videos SET grade = '' WHERE grade IS NULL;
ALTER TABLE submissions ALTER COLUMN instagram_username SET NOT NULL;
ALTER TABLE videos ALTER COLUMN grade SET NOT NULL;
