# Exposure service, stage 3

Go (standard library only). The image is built with network access and runs with none.

## Build and run

From this directory:

```sh
docker build -t exposure-s3 . && docker run --rm -p 8080:8080 -e PORT=8080 exposure-s3
```

Check it: `curl -s localhost:8080/health` returns `200`.

- `PORT` is the listen port (default `8080`), bound on `0.0.0.0`.
- `DATA_DIR` is where the service keeps its durable state (default `/data`, created in the
  image). The container's own disk is enough: stop and start the same container (or
  `docker kill -s KILL <name>` then `docker start <name>`) and every accepted response still
  holds. To keep state across containers as well, mount a volume:
  `docker run -p 8080:8080 -e PORT=8080 -v exposure-data:/data exposure-s3`.

## Dashboard

`GET /dashboard` serves the operations dashboard (no token needed to load the page). Open
`http://localhost:8080/dashboard`, paste the ops token and press Open. The page is one
self-contained document served by the service: inline CSS and JS, nothing loaded from any other
host, and the token is kept only in the page's memory.

## Reading the past

`GET /exposures`, `GET /summary` and `GET /deployments/{id}` accept `as_of=<day>` and answer as
the fleet stood at the end of that day. The service keeps that history in its durable state.

## Upgrading from an earlier stage

`POST /_test/import` accepts a document exported by the stage-1 or stage-2 service as well as one
exported by this service. Stage-1 packages are placed in the `plain` ecosystem, releases in older
documents require nothing, and responses completed before the export are replayed exactly as
they were sent. An earlier document has no history, so `as_of` must be at least its highest day.

## Durability

Every accepted state change, including idempotent refusals and their exact responses, is
appended to a write-ahead log under `DATA_DIR` and fsynced (group commit) before the HTTP
response is written. `/_test/reset` and `/_test/import` replace the durable state atomically
(temp file, fsync, rename, fsync of the directory). On start the service loads the snapshot,
replays the log (a torn last record is cut off) and only then begins to listen.

## Tests

`go test ./...` runs the unit and integration tests; no network is needed.
