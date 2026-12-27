TEST_DB = docker run --rm -d --name boardarchives-test-db --tmpfs /var/lib/postgresql -e POSTGRES_PASSWORD=test -p 127.0.0.1:55432:5432 postgres:18-alpine

.PHONY: build test test-all test-ffmpeg
build:
	go build -o bin/ ./cmd/...

# Skips the tests that need PostgreSQL or ffmpeg.
test:
	go vet ./... && go test ./...

# Everything except the ffmpeg tests, if ffmpeg is not installed.
test-all:
	$(TEST_DB)
	until docker exec boardarchives-test-db pg_isready -h 127.0.0.1 -q; do sleep 0.3; done
	TEST_DATABASE_URL=postgres://postgres:test@127.0.0.1:55432/postgres go test -race -count=1 ./...; \
		code=$$?; docker stop boardarchives-test-db >/dev/null; exit $$code

# The ffmpeg tests, in the image that runs in production.
test-ffmpeg:
	CGO_ENABLED=0 go test -c -o bin/ffmpeg.test ./internal/gateway/ffmpeg
	docker compose build worker
	docker run --rm -v ./bin/ffmpeg.test:/ffmpeg.test:ro boardarchives-backend /ffmpeg.test -test.v
