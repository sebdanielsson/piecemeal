-- +goose Up

-- Per-torrent speed limits in bytes per second, 0 for none. They apply on
-- top of the global limits (anacrolix/torrent v1.64.0 and later).
ALTER TABLE torrents ADD COLUMN download_limit INTEGER NOT NULL DEFAULT 0;
ALTER TABLE torrents ADD COLUMN upload_limit INTEGER NOT NULL DEFAULT 0;
-- super_seeding: BEP 16 initial seeding, in effect while the torrent is
-- complete.
ALTER TABLE torrents ADD COLUMN super_seeding INTEGER NOT NULL DEFAULT 0;

-- +goose Down

ALTER TABLE torrents DROP COLUMN super_seeding;
ALTER TABLE torrents DROP COLUMN upload_limit;
ALTER TABLE torrents DROP COLUMN download_limit;
