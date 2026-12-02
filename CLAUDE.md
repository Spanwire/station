# CLAUDE.md

Spanwire Station: one page and one MCP connector for the Claude Code sessions on every server. `hub/` is the Next.js app on next-app-kit (sign-in, page, MCP, REST, the stations' API); `station/` is the Go binary on each server. Why: `docs/adr/`.

## Commands

- Hub (in `hub/`): `npm run dev`, `npm run build`, `npm run typecheck`, `npm run lint`, `npm test` (vitest), `npm run test:e2e` (Playwright), `npm run generate` (rewrites `openapi.json`; CI fails on a difference).
- Station: Go is not installed on the coordinator; use the image: `docker run --rm -v "$PWD/station":/src -w /src golang:1 go test ./...` (and `go vet ./...`, `go build ./cmd/station`).
- Format: `npx prettier@3 --write .` (TypeScript, Markdown, YAML), `gofmt -w` through the same image for Go.
- Image: `docker build -t station .`

## Rules

- The wire between hub and station is pinned by `testdata/wire/*.json`; both sides test against them. Change a fixture and both sides in the same pull request.
- A station carries out only its fixed actions (`start`, `stop`, `cleanup`, `kill_tmux`, `refresh`). Never add an action that takes a command or a path.
- Every external command a station runs goes through `station/internal/run` as an argument vector, never a shell.
- Hub surfaces (MCP, REST, page) call `hub/backend/domain.ts` only. Tools return `guidance`. REST mirrors the tools.
- Env vars are `STATION_*`, except `PUBLIC_URL`, `DATA_DIR`, `PORT`, `TZ`. Keep `.env.example`, `compose.yaml` and `docs/install.md` in step.
- Code, identifiers, logs and docs are English; UI text in German and English through the kit's language support.
- Specs and plans (`docs/superpowers/`, `.superpowers/`) are never committed. Decisions go to `docs/adr/`.
- Merge only when Marcel says so, except Dependabot's patch and minor updates, which merge themselves once CI passes.
