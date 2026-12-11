# Notes for working on hpb-live

## Public repository

- Never commit real domains, IP addresses, secrets, tokens, room names or other data from a
  real installation (debug bundles, logs, screenshots included). Examples use
  `cloud.example.com`, `turn.example.com` and documentation addresses (192.0.2.0/24).
- The debug bundle (`/api/debug`) must stay shareable: new snapshot fields are redacted by
  the generic pass in `internal/web/debug.go`; check the bundle after adding data.

## Keep in step with every change

- **`docker-compose.example.yml`** lists every environment variable read in
  `internal/config/config.go`, grouped by topic, commented out with its default (active only
  where the example needs it). Update it in the same commit as the option.
- **README**: the configuration table lists every option; setup steps and troubleshooting
  describe new behaviour. `internal/config/docs_test.go` fails if an option is missing from
  the compose example or the README table.
- **Screenshots** in `docs/screenshots/`: whenever a change alters what the dashboard looks
  like, regenerate them with `docs/screenshots/capture.js` against a test setup with
  simulated clients (never a production instance) and commit them with the change. Only
  commit images whose content changed; static assets are embedded, so rebuild the binary
  before capturing.
- **Images**: `:edge` is built from every push to `main`, `:latest` and `:X.Y.Z` from
  `vX.Y.Z` tags (`.github/workflows/docker.yml`). Keep README and workflow in step.

## Workflow

- Every change goes to `main` through a pull request from the working branch, never by a
  direct push. Once the `build` workflow (tests and image) is green on the PR, merge it
  (squash) without asking again; if CI fails, fix it on the branch first.
- After a PR is merged, start the next change from the latest `main`.

## Before committing

`gofmt -l .` (must be empty), `go vet ./...`, `go test ./...`, and after dependency or Go
updates `go run golang.org/x/vuln/cmd/govulncheck@latest ./...` (with the newest Go 1.26.x).

## Behaviour that must not change silently

- hpb-live changes files in the HPB container only when enabled (`JANUS_PATCH_CONFIG`,
  `JANUS_TURN`), only the settings it marks (`# hpb-live`), and never settings written by
  someone else.
- Janus is restarted only with `JANUS_AUTO_RESTART=true`, only while no call is active and at
  most once in 10 minutes. The HPB container itself is never restarted.
- Client IP addresses are shown in the dashboard but never stored in the database.
