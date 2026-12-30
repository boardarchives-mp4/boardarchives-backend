-- +goose Up
-- The videos approved together make one Instagram post. post_id is the ID of its
-- first video, which carries the ig_* columns and the publish job of the post.
ALTER TABLE videos ADD COLUMN post_id uuid REFERENCES videos;
UPDATE videos SET post_id = id WHERE status IN ('approved', 'publishing', 'published', 'publishing_failed', 'removed');
CREATE INDEX videos_post ON videos (post_id);

-- In a carousel, each video has its own container besides the one of the post.
ALTER TABLE videos ADD COLUMN ig_item_id text, ADD COLUMN ig_item_created_at timestamptz;

-- A song of Instagram's catalog, for posts of one video.
ALTER TABLE videos ADD COLUMN song_id text, ADD COLUMN song_title text, ADD COLUMN song_artist text;

-- +goose Down
ALTER TABLE videos DROP COLUMN post_id, DROP COLUMN ig_item_id, DROP COLUMN ig_item_created_at,
    DROP COLUMN song_id, DROP COLUMN song_title, DROP COLUMN song_artist;
