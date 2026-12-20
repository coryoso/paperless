# Commands

Use the root Makefile for everything; it needs Go and Bun. `make help` lists all targets.

| When | Run |
| --- | --- |
| After editing Go or frontend files | `make fmt` |
| Before finishing any change | `make fmt-check lint` (read-only) |
| Full validation, including tests | `make check` |
| Frontend-only work | `make web-fmt`, `web-fmt-check`, `web-lint`, `web-test` |
| Type check and build the frontend | `make web-build` |
| After changing OCR code | `make test-ocr` (needs Tesseract, Poppler, and qpdf) |
| After changing dependencies or the Go toolchain | `make vulncheck` |
| After changing SQL migrations or queries | `make sqlc` |

`make test-unit` skips the OCR acceptance tests. CI runs them in a separate job.

# Frontend

- Edit the source in `web/`. Never edit `internal/app/webdist/`: it is generated, ignored by Git, and embedded in the Go binary.
- The Makefile builds these assets before Go builds, tests, and vet. Before running Go commands directly in a fresh checkout, run `make web-build`.
- Type checking, linting, and formatting use the tools built into Bun. Lint rules are in `web/bunfig.toml`; explain any rule you turn off in a comment there.
- Commit dependency changes together with `web/bun.lock`.

# Toolchain versions

- The `toolchain` line in `go.mod` pins the Go release for CI and releases. `make go-update` moves it to the latest patch release. The `go` line is only the minimum supported version.
- `.bun-version` pins Bun for CI and is the minimum version for local work.

# Pull requests and workflows

- Use Conventional Commits for pull request titles, such as `feat(web): ...` or `fix: ...`. CI turns them into release labels, which alone decide the next version and the release notes, and fails pull requests without one.
- Keep the sections in `.github/release-drafter.yml` and `.github/release.yml` in sync.
- Pin GitHub Actions to a full commit SHA with the release in a trailing comment, such as `uses: owner/action@<sha> # v1.2.3`.
