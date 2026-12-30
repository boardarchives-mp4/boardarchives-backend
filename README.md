# Board Archives backend

Go API and worker behind [openapi.yaml](openapi.yaml): anonymous users submit climbing videos,
moderators review them, approved ones are published to Instagram.

## Run it locally

```sh
cp .env.example .env          # then set APP_SECRET: openssl rand -base64 32
docker compose up --build     # PostgreSQL, a local S3 bucket, API, worker
docker compose exec api admin moderator create -email you@example.com -name You
```

Then start the frontend with `pnpm dev`; it proxies `/v1` to `localhost:8080`.
Without Instagram settings, approved videos wait in the queue; without SMTP, emails are only logged.

`make test` runs the unit tests, `make test-all` adds the integration tests on a throwaway PostgreSQL,
and `make test-ffmpeg` runs the conversion tests in the Docker image.

## Structure

```
cmd/api, cmd/worker, cmd/admin   entry points; the only place where the parts are wired together
internal/domain                  entities and rules, no dependencies
internal/usecase                 what the application does; ports.go lists the interfaces it needs
internal/repository/postgres     repositories, job queue, rate limiter, migrations
internal/gateway/*               R2, Instagram, Turnstile, ffmpeg, SMTP
internal/transport/httpapi       Gin handlers
internal/worker                  job runner
internal/integration             tests of the whole, checked against openapi.yaml
```

Dependencies point inwards: `usecase` knows neither Gin, PostgreSQL nor Instagram.

## How it works

- **Jobs** are rows in PostgreSQL, created in the same transaction as the status change that calls for
  them. A worker holds a lease on its job; if it dies, another takes over. Failures are retried with a
  growing delay (3 attempts for processing, 5 for publishing). Errors that retrying cannot fix, such as
  a file that is not a video, fail at once.
- **Processing** converts to H.264/AAC MP4, at most 1920 px and 60 fps, HDR converted to SDR, under
  280 MB, and drops all metadata (phones record the GPS position). Videos shorter than 3 s or longer than
  15 min, Instagram's limits for Reels, are refused.
- **Publishing** saves the container ID, and asks Instagram for its status before every step. If the answer to
  the publish call is lost, the post is looked up rather than sent again. Posts go out one at a time. The
  daily quota is read from Instagram, whose documentation gives both 50 and 100; past it, videos stay
  `approved` and are tried again every 30 minutes.
- **Posts**: a moderator approves a submission as a whole, after rejecting the videos that should not be
  posted. One video makes a Reel; several make a carousel, which counts once in the quota. The first video of a
  post carries its Instagram state and its job (`videos.post_id`). A takedown removes the whole post.
- **Songs** come from Instagram's own catalog (`GET /songs`) and can only be added to a Reel, so to a submission
  of one video. The song plays on top of the video's own sound. They need `INSTAGRAM_LOGIN=facebook`: Instagram
  has no Audio API for the direct login, with which `GET /songs` answers 503 and the rest works as usual.
- **Storage** is limited to `STORAGE_LIMIT_MB` (10 GB by default). A submission reserves twice the size of its
  files, corrected to the real size after processing. When there is no room left, new submissions get a 507
  until older files are deleted; shorter `RETENTION_*` periods free space sooner. Only files recorded in the
  database are counted, so nothing else should be stored in the same bucket.
- **Status changes** are conditional `UPDATE`s: of two moderators clicking together, one gets a 409.

## Going to production

1. **R2**: create a private bucket and an API token limited to it. Apply [deploy/r2-cors.json](deploy/r2-cors.json)
   with your origin. Add a lifecycle rule deleting `originals/` after 90 days, as a safety net: a signed URL can
   be used again until it expires, even after the file was deleted.
2. **Turnstile**: create a widget. The site key goes to the frontend, the secret to `TURNSTILE_SECRET_KEY`.
   Test keys are refused in production.
3. **Instagram** (start early, Meta may require an app review): the account must be Business or Creator.
   - `INSTAGRAM_LOGIN=facebook`: account linked to a Page. The token needs `instagram_basic`,
     `instagram_content_publish` and `pages_read_engagement`. Prefer a Page token obtained from a
     long-lived user token: it does not expire, so store it with `-expires-in-days 0`.
   - `INSTAGRAM_LOGIN=instagram`: direct login, no Page, and no songs. The token needs `instagram_business_basic` and
     `instagram_business_content_publish`, and lasts 60 days.

   Set `INSTAGRAM_USER_ID`, then store and test the token. It is encrypted in the database, and refreshed
   from 20 days before it expires; a failing refresh is logged as an error every 12 hours.

   ```sh
   docker compose exec api admin instagram set-token
   docker compose exec api admin instagram check
   ```
4. **Hosting**: serve the frontend and the API from one origin; [deploy/Caddyfile](deploy/Caddyfile) is an example.
   A subdomain (`api.example.com`) works too, as it is still the same site for the cookie. A different
   domain does not. Set `TRUSTED_PROXIES`, or all visitors share the same rate limits.
5. Set `APP_ENV=production` and run `admin migrate` before each new version. `compose.yaml` is for
   development: use a managed or backed-up PostgreSQL.

To manage moderators: `admin moderator list | create | reset-password | disable | enable`.
Disabling and resetting end the open sessions.

## Decisions to review

| Topic | Choice | Where |
| --- | --- | --- |
| Files of published and failed videos | deleted after 30 days | `RETENTION_*` |
| Files of rejected, removed and expired videos | deleted at once | |
| Uploader's username, message and IP hash | erased after 180 days if nothing was published | `RETENTION_UPLOADER_DATA_DAYS` |
| Record of consent of published and removed videos (time, submission, username if given, IP hash) | kept, as proof in a dispute | |
| Takedown contact email, details and note | erased 180 days after the decision | `RETENTION_TAKEDOWN_DATA_DAYS` |
| Reply to a takedown request | by hand: moderators see the address, nothing is sent automatically | |
| Emails to moderators | one every 5 minutes at most, to all active moderators, if there is something new | `cmd/worker` |
| Rate limits per IP | 10 submissions/h, 5 takedowns/h, 20 logins/15 min; and 10 logins/15 min per email | `usecase/limits.go` |

IP addresses are never stored readable: only as a hash keyed with `APP_SECRET`. Where GDPR applies, these
periods belong in the privacy notice.
