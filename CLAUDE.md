# Notes for working on hpb-live

- This repository is public. Never commit real domains, IP addresses, secrets, tokens, room
  names or other data from a real installation (debug bundles, logs, screenshots included).
  Examples use `cloud.example.com`, `turn.example.com` and documentation addresses.
- Keep the README screenshots in `docs/screenshots/` current: whenever a change alters what
  the dashboard looks like, regenerate them with `docs/screenshots/capture.js` against a test
  setup with simulated clients (never a production instance) and commit them with the change.
- Before committing: `gofmt -l .` (must be empty), `go vet ./...`, `go test ./...`.
- Images: `:edge` is built from every push to `main`, `:latest` and `:X.Y.Z` from `vX.Y.Z`
  tags (`.github/workflows/docker.yml`). Keep README and workflow in step.
