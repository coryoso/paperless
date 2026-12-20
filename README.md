# Paperless

Paperless is a local-first document archive for macOS. It accepts scans and uploads, keeps the original document, cleans and straightens scanned pages, reads scans with OCRia-nano or Tesseract, creates a searchable PDF, and uses Ollama, Bonsai, or Apple Foundation Models to suggest a filename and archive destination. Documents remain on the Mac or in a folder that is locally available through Finder.

## Install with Homebrew

Homebrew is the recommended installation method. It installs the signed, notarized Paperless binary and the OCR/PDF tools without requiring Go, Bun, or access to the source repository.

```bash
brew tap coryoso/homebrew https://github.com/coryoso/homebrew.git
brew install coryoso/homebrew/paperless
```

Paperless defaults to Ollama for local document classification. Skip the installation command if the Ollama app is already installed and running, or if you plan to select Bonsai or Apple Foundation Models in Setup.

```bash
brew install ollama
brew services start ollama
```

Start Paperless now and automatically whenever you log in:

```bash
brew services start coryoso/homebrew/paperless
```

Print and open the configured dashboard address:

```bash
paperless url
open "$(paperless url)"
```

The default is [http://127.0.0.1:8844](http://127.0.0.1:8844). On first launch, Paperless opens an in-app setup guide. The first step asks you to choose the base documents directory. This can be a normal local folder, a mounted SMB share, or a locally synced Dropbox, Google Drive, iCloud Drive, OneDrive, or similar folder. No provider or personal path is built into Paperless.

The guide walks through four steps:

1. **Documents:** choose your archive folder.
2. **Scanner:** follow the macOS SMB sharing instructions, or skip this step and upload files instead.
3. **Model:** choose Ollama, install Bonsai, use Apple Foundation Models, or continue with local rules and add AI later.
4. **Ready:** review your choices and open your archive.

Progress is saved between steps and resumes after a refresh or restart. Inbox processing and uploads stay paused until you finish the guide. Setup reloads work with both `paperless run` / `paperless serve` and background services. Existing configurations with a documents folder keep opening the archive directly; settings remain available from **Setup**.

Upgrade after a new stable release with:

```bash
brew update
brew upgrade coryoso/homebrew/paperless
```

Upgrades automatically restart an existing Homebrew-managed Paperless service
to load the new version. A stopped service stays stopped. This applies to the
per-user service started with `brew services start`; foreground runs and the
separate `paperless service` LaunchAgent are not managed by the Homebrew hook.

## Usage

### Add and review documents

Drop a PDF, PNG, or JPEG into the scanner inbox, or upload it in the dashboard. Paperless preserves the raw input and sends the document through OCR, classification, and review.

The review screen lets you:

- inspect the original or searchable PDF, OCR overlay, saved JSON blocks, formatted text, and consolidated metadata;
- correct the recipient and their personal or business capacity;
- choose or create a relative archive folder;
- adjust the recipient, folder, and filename;
- approve filing or reject and permanently delete the document.

Email and portal PDFs keep their existing text layer when it is complete. Scanned and mixed-content PDFs use the OCR pipeline.

Phone photos are turned the way the camera recorded them, then straightened and cropped to the document, even on a gray or unevenly lit table. When Tesseract is unsure which way up a page is, Paperless reads it in all four directions and keeps the one with clearly more legible text.

For multipage scans, pages are individually straightened and cropped, then fitted to a shared page format before OCR. The majority page size determines that format; if crops vary too much, the original scan sizes provide the fallback. When neither has a majority, a shared canvas accommodates every cleaned page. Smaller crops receive white margins, larger pages are scaled proportionally to fit, and portrait/landscape orientation is preserved. Single-page scans keep their individual crop size.

Receipts are detected from their scan geometry and point-of-sale text and receive receipt-oriented filing suggestions.

**Reprocess document** runs OCR and classification again while keeping the previously archived file. When approving the new review, **Replace previous file** saves the reviewed PDF under the chosen name and folder and removes the previous archive copy. Choose **Keep both files** to retain it and save another copy; the document record then points to the new copy. The review shows the previous path and defaults to replacement. Unrelated filename collisions receive a numbered suffix.

Filing is intentionally conservative. Approved decisions become local routing examples, but conflicting destinations, unknown recipients, and ambiguous business capacities continue to require review. Moving a file directly in Finder does not teach Paperless.

Recipient detection considers both the addressee and the document's business context: multiple names can represent a private household or business partners, including a GbR without an explicit legal suffix. Joint business obligations use business filing areas; personal correspondence stays separate. Inferred partnerships and shared personal/business names require confirmation when the identity remains ambiguous.

In **Setup → Recipients & learning**, add **Shared postal addresses** for locations receiving mail for several people, or edit a recipient to save addresses for that person/business. Enter the street and house number followed by the postcode and city, with a blank line between addresses. Detection prioritizes names immediately above matching postal address blocks and recognizes common spellings such as `Straße` and `Str.`. Address associations currently support numeric 4–5 digit postcodes. A shared address never chooses a person by itself; conflicting identities or personal/business evidence still require review. The detected address is shown with the document, and saved address changes apply to subsequent classifications without restarting.

### Text recognition

Scans are read with [OCRia-nano](https://www.llamaindex.ai/blog/introducing-ocria-nano-1-5) through LiteParse, entirely on this Mac. It also groups the page into headings, paragraphs, and tables. `paperless init` installs it; existing installations can use **Settings → Text recognition** or run `paperless ocr install`. The download is about 115 MB, pinned by checksum, and stored in the Paperless state directory. Paperless does not bundle the models, which have their own licence: free for personal use and smaller companies, with limits for larger ones.

Until OCRia is installed, and for any page it cannot read, Paperless uses Tesseract. Set `ocr.engine = "tesseract"` to always use Tesseract. Tesseract also detects page orientation, so it remains a dependency.

### Structured document JSON

In the document preview, **Overlay → Bounding boxes** shows the saved
grouping of OCR words. With OCRia, groups are the headings, paragraphs, and
tables it found. With Tesseract, words are grouped by proximity: the automatic distance is each page's median
word height. The default distance is applied automatically, without viewer controls. Words join when the
Euclidean gap between their rectangles is within that distance, including
connections through neighboring words. Groups never cross pages.

**Text → JSON** shows the same groups with a **Save JSON** download. Each object
contains `id`, `page`, `type`, `representation`, `position: {x, y}`,
`size: {width, height}`, and `content`. Coordinates use source-image pixels from
the top-left corner. Groups follow page order, then top-to-bottom and left-to-right,
retaining line breaks within each group.

Each block gets one role: `sender`, `address`, `recipient`, `subject`, `reference`,
`items`, `totals`, `text`, or `footer`. `representation` separately describes a
`paragraph` or `table`. Labels appear on the bounding boxes and in the JSON. They
only describe the document; the original text and geometry are preserved.

#### Block labels with d1-2B

Labels come from [d1-2B](https://huggingface.co/LiquidAI/d1-2B), a small decision
model by Liquid AI. It chooses between the listed roles and generates no text. Install
it in **Settings → Block labels** or with `paperless labels install`. The download is
1.9 GB and pinned by checksum. Paperless starts the model when a document needs it,
on a private loopback port, and stops it after five idle minutes. It works with any
classification provider on Apple silicon and Linux. Its licence is free for personal
use and for companies below $10 million in yearly revenue.

The extracted fields decide which block is the subject and the recipient, so the
overlay and the fields agree. The model also does two more things:

- It recognizes receipts. One without a printed title is named `Kassenbon`.
- It looks for the subject a second time. If it finds a different title, the document
  asks for review and shows the alternative. The subject itself is not changed.

Labels remain predictions, so inspect them against the scan. A block that the OCR
engine read across two columns can only get one label.

#### Block labels with Bonsai

Without d1-2B, or with `labels.engine = "bonsai"`, Bonsai labels one block at a time
as `text`, `sender`, `recipient`, `date`, `subject`, `reference`, or `payment`. This is
slower and less accurate. Short fragments initially labeled `text` get a second pass
with up to three preceding and three following blocks from the same page.

The running server's tokenizer and context size are checked with space reserved
for output. Oversized input is rejected explicitly, never silently truncated.
Requests are limited to 256 blocks and a 1 MiB request body; text capacity is
checked against the actual token window. Any invalid model response rejects the
whole result.
Bonsai 8B supports a 65,536-token context window. To use it, configure
`llm.context_tokens = 65536` and start the model runtime with the same context size
(the managed installer uses this setting when creating its LaunchAgent).

The JSON array is persisted in SQLite with its OCR source revision. Labels and
geometry survive reloads and are included in database backups. The overlay renders
these same saved coordinates. OCR words are clustered at the default distance,
labelled, then consolidated into a separately persisted `unified_json` document.
Same-role metadata fragments contained in a more complete occurrence are merged;
conflicting values and distinct body paragraphs remain separate. Every consolidated
entry retains all contributing block IDs. Original blocks remain unchanged.

On letter-sized first pages, the recipient comes from the address window of a
German business letter. One constrained model request then reads the sender,
recipient, subject, and date from the document, choosing the date from those
printed on it. An addressee that matches a saved recipient decides where the
document is filed. Approving a review only teaches Paperless spelling variants of
a recipient's own name.
Values unsupported by source content are dropped; incomplete extraction stays
visible for review. Text offers **Formatted**, **JSON**, and **Fields** views.
Fields shows normalized date, subject, sender and recipient details, plus consolidated references, payment information and source blocks;
original OCR blocks and extracted values remain unchanged. Both JSON representations can be downloaded. The document title uses its subject,
with multiline sender and recipient details shown separately. Proposed filenames use
`date__sender__subject.pdf`, retaining the subject's language and normalizing unsafe
filename characters. Missing subjects use `document`, not a translated summary.

New documents no longer generate or store Markdown. Raw OCR and searchable PDFs
remain source artifacts. Native-text PDFs use paragraph blocks with null position
and size. Existing records without unified metadata can be reprocessed; legacy
Markdown-only records can still be imported once for compatibility. Block
labels need d1-2B or Bonsai; structured metadata extraction needs Bonsai or Ollama.

### Similar previously approved documents

In **Setup → Compare similar documents**, enable local document similarity after installing Ollama and its embedding model:

```bash
brew install ollama
brew services start ollama
ollama pull embeddinggemma
```

If Ollama is already running, only the model download is needed. Save the similarity settings after active uploads finish; Paperless checks the model and restarts. Similarity uses a separate embedding model and works alongside **Apple Foundation Models, Bonsai, Ollama, or local rules** for classification. The first version supports Ollama embeddings on a loopback address only. Selecting FM or Bonsai does not install or start Ollama automatically.

The review panel shows up to five closest previously approved documents, their approved folders and recipients, and the matching block text. These are comparisons, not filing-confidence scores: related documents can have different purposes or recipients. Similarity does not change classification, auto-filing, or your review choices.

Existing approved documents and documents awaiting review are indexed in the background. Persisted unified JSON supplies deduplicated entry text for embeddings; long entries split into overlapping sections without truncation. Older records fall back to deterministic consolidation until reprocessed. JSON syntax, labels and coordinates are not embedded. Each stored chunk retains all contributing source block IDs, whose metadata and coordinates remain in the original JSON. The index is stored in the local SQLite database using sqlite-vec cosine distance and is included in database backups. JSON hashes and installed model digests trigger reindexing when the saved document or model weights change. Saving JSON atomically invalidates previous vectors, and the versioned index rebuilds previous Markdown embeddings. Deleting a document also deletes its embedding records. Missing text and service outages are shown without blocking review; the service retries indexing every 30 seconds. Text exceeding 2 MiB or 256 sections is reported as unavailable for similarity rather than silently truncated.

Under **Embedding model settings**, you can select another installed Ollama embedding model or local server address. Configuration is separate from `[llm]` and `[bonsai]`:

```toml
[embeddings]
enabled = true
endpoint = "http://127.0.0.1:11434"
model = "embeddinggemma"
timeout_seconds = 120
```

Similarity is optional and disabled by default. Disabling it stops indexing and comparisons while retaining the rebuildable index. Search first selects up to 32 approved documents by their mean section vector, then compares passages within those candidates. This bounds passage comparison work as the archive grows, but can omit a matching passage in a document with otherwise different content. Existing caches without document vectors rebuild automatically after upgrading. Retrieval quality should be evaluated on your archive before using similarity to influence filing suggestions.

### Connect a network scanner

The default inbox is `~/Paperless/inbox`. Paperless checks whether it is published as an SMB share and shows the configured folder in Setup.

1. Open **System Settings → General → Sharing**.
2. Turn on **File Sharing**.
3. Add the Paperless inbox as a shared folder.
4. Open **Options** and enable **Share files and folders using SMB**.
5. Enable the macOS account the scanner should use.
6. Configure the scanner with the Mac's hostname or IP address, that account, and the inbox share name.

The Mac and scanner must be reachable on the same network. A dedicated macOS account with access limited to the inbox is preferable when the scanner supports authenticated SMB credentials.

### Storage and backups

The live SQLite database stays outside the selected documents directory:

```text
~/Library/Application Support/Paperless/paperless.sqlite
```

Keeping the live database local prevents cloud-sync conflicts from corrupting SQLite or its write-ahead state. Completed PDFs are filed below the user-selected documents directory.

The raw, processing, review, rejected, duplicates, log, and state folders are private to your macOS user, because they hold scans and extracted text. Paperless restricts existing folders when it starts. It does not change the permissions of the inbox or the documents directory. If one of the private folders contains the inbox, the documents directory, or your home directory, Paperless leaves it readable and logs a warning; move the inbox out of that folder to keep its other contents private.

Paperless creates a transactionally consistent database snapshot shortly after startup and every 24 hours. It validates each snapshot, copies it under a temporary name, and atomically renames it into `<documents directory>/.paperless-backups`. The newest 14 backups are retained, so sync clients see only complete database files. Use **Back up now** in Setup or run:

```bash
paperless backup
```

### Configuration and dashboard port

The private user configuration is `~/.paperless/config.toml` in the home directory of the user running Paperless (unless overridden with `paperless --config /path/to/config.toml …`). On a fresh installation, Paperless uses built-in defaults without creating this file. The setup guide creates it when you choose the documents folder; `paperless configure` also creates it. The `.paperless` folder is hidden in Finder; use **Go → Go to Folder** and enter `~/.paperless`. The dashboard binds to loopback port `8844` by default, but its URL is derived from the configured host and port rather than being fixed in the application. `paperless url` always prints the address for the current configuration.

Only the default configuration file may be missing. If the file given with `--config` does not exist, Paperless reports an error instead of starting with defaults. To use a new location, create the file first, then finish the guide in the browser:

```bash
paperless --config /path/to/config.toml init
paperless --config /path/to/config.toml run
```

`paperless configure` also creates a new file. Pass `--skip-install` to `init` to create the file and folders without installing tools or a model.

Paths in the configuration may start with `~/` or a variable such as `$HOME`; variables later in such a path are expanded too. In any other path, including every absolute path, a dollar sign is part of the folder name, so a folder called `Cash $money` works. Absolute paths that contain variables, such as `/Users/$USER/Paperless`, are no longer expanded; write `$HOME/Paperless` instead.

`service.poll_seconds`, `service.file_stability_seconds`, and `llm.timeout_seconds` must be between 1 and 86400. Zero or an omitted value selects the default.

When configured to listen on a network interface, the dashboard supports document review, classification, backups, model installation, and settings changes from another machine. Only **Choose documents directory** and **Open Sharing settings** require opening Paperless on the Mac running the service, because they open native windows there. Browser writes must originate from the dashboard itself; cross-origin writes are rejected. This is not a login mechanism: anyone who can reach the dashboard has access to its network-enabled actions, so use a trusted network or an authenticated proxy.

To stop malicious websites from reaching the dashboard through DNS rebinding, Paperless answers only to hostnames it recognizes and returns `403` for any other `Host` header. These always work, on any port:

- `localhost` and any IP address
- this Mac's `.local` name, shown under **System Settings → General → Sharing**
- the name in `service.host`, if you set one
- this Mac's system hostname, such as `mac.fritz.box` or `mac`, when `service.host` is a network address such as `0.0.0.0`

Add any other name, such as a reverse proxy's, a Tailscale name, or a custom DNS entry, to the configuration and restart Paperless:

```toml
[service]
allowed_hosts = ["paperless.example.com"]
```

List exact hostnames without `https://`; wildcards are not supported. **If you upgrade and already use a proxy or custom name, add it before upgrading, or the dashboard will return `403` through that name.** Proxies must preserve the browser-facing Host header, because the origin check for writes also uses it. The dashboard can only be embedded in a frame by pages from its own address.

The dashboard receives live change notifications over Server-Sent Events at `/api/dashboard/events`, then fetches a fresh snapshot. The processing pipeline explicitly publishes after saving each document stage, including received, processing, OCR complete, classified, review, archived, duplicate, and failed. Approval, rejection, recipient edits, folder refreshes, and backups also publish after their changes succeed. There are no database triggers, filesystem watchers, or periodic dashboard checks.

Within the service these notifications go directly to connected browsers. Separate CLI processes relay their pipeline notifications to the running service using a private discovery record in the state directory and an authenticated internal HTTP endpoint. This works with the configured host and port and keeps different state directories separate. An unavailable dashboard never fails document processing; reconnecting clients fetch a fresh snapshot.

Each browser tab shares one SSE connection for dashboard notifications and progress from all its uploads, keeping HTTP/1.1 connections available for API requests even during large upload batches. The browser reconnects automatically after interruptions and catches up when a hidden tab becomes visible again. Every processing step is also saved in the database, for uploads and inbox scans alike, and is part of the dashboard snapshot. Reloading the page or opening it on another device therefore shows the current step immediately, and the history continues after a service restart. The stream only delivers newer steps; reconnecting replays them without duplicates.

Each view has its own address: `/`, `/processing`, `/review`, `/documents`, and `/settings`. The open document's ID follows the view, such as `/review/<id>`, so reloading, bookmarks, and the browser's back button return to the same document. SSE uses the dashboard's own host and port, so it also works when accessing a reachable service from another machine. Reverse proxies must allow streaming responses without buffering; the service sends idle heartbeats and an `X-Accel-Buffering: no` header.

Choose a different port during command-line setup with:

```bash
paperless configure --port 9988
```

For an existing installation, change `service.port` in the TOML file and restart Paperless:

```bash
brew services restart coryoso/homebrew/paperless
```

The archive root must be selected by the user. Relative filing destinations are constrained below that root; absolute paths and paths that escape it are rejected.

### Apple Foundation Models

In **Setup → Choose your local model**, select **Apple Foundation Models** and click **Save model**. Paperless checks `fm available --model system`, saves the choice, and restarts. This requires a Mac with Apple Intelligence enabled and an installed `fm` command supporting `respond`, `count-tokens`, and structured schemas. Check availability in Terminal first:

```bash
fm available --model system
```

For a new command-line setup, use `paperless configure --llm-provider fm` or `make setup LLM_PROVIDER=fm`. For an existing configuration, change `provider = "fm"` in the `[llm]` section of `~/.paperless/config.toml` and restart Paperless. Paperless uses the `system` model and leaves the Ollama model in `llm.model` unchanged. `paperless doctor` checks the selected provider.

Paperless calls `fm respond` directly, with document text passed through standard input and an enforced output schema. No `fm serve`, Ollama service, or Ollama model download is needed. The existing recipient, folder, filename, and retention policies still apply. Ollama-specific endpoint, context, reasoning, output, and keep-alive settings are ignored; `timeout_seconds` applies to all providers.

Apple's on-device model has a smaller context window than the default Qwen configuration. Paperless counts tokens and shortens long document excerpts or filing context as needed; these documents always require review. A missing command, unavailable model, refusal, timeout, or invalid response falls back to local rules and is reported in processing progress. Select Ollama again in Setup to return to the Ollama model in `llm.model`, which is Qwen 3.5 unless you set another tag in the configuration.

### Bonsai (PrismML)

In **Setup → Choose your local model**, select **Bonsai · PrismML**, then **Install & use Bonsai 8B**. Keep the page open while installation runs. Paperless downloads the [Bonsai 8B 1-bit model](https://huggingface.co/prism-ml/Bonsai-8B-gguf) (about 1.16 GB) and PrismML's llama.cpp runtime, starts a local server, verifies readiness, and saves the provider. Interrupted model downloads resume when you retry. A failed installation leaves the selected provider unchanged.

For a new command-line setup:

```bash
make setup LLM_PROVIDER=bonsai
# Or, with an installed Paperless binary:
paperless configure --llm-provider bonsai
paperless init
```

Automatic installation requires macOS and the Command Line Tools (`git` and `curl`). It uses a pinned [Bonsai-demo](https://github.com/PrismML-Eng/Bonsai-demo) revision and verified model weights, stored under `<state_dir>/bonsai`. The installer downloads the text inference components; Python, MLX, Open WebUI, and the demo's code interpreter are not needed. The per-user LaunchAgent `com.paperless.bonsai` starts the server at login on `127.0.0.1`. Installation tries the configured port (8080 by default) and automatically chooses a free local port if it is occupied. After the server is ready, both browser and command-line installation save the selected address as `bonsai.endpoint` in the active configuration file. The LaunchAgent retains that port across restarts. Installation and server logs are at `<state_dir>/bonsai-install.log` (browser installs) and `<state_dir>/bonsai/server.log`.

To connect an existing Bonsai-demo llama.cpp server, set the following in your config and use **Save model** in Setup. Both a server root URL and a URL ending in `/v1` work. Set `model` to its exact `/v1/models` ID, or launch the upstream server with `--alias Bonsai-8B`. Other Bonsai families, including Bonsai 2, can use their own model ID here. Managed installation always installs Bonsai 8B on a local loopback address.

```toml
[llm]
provider = "bonsai"

[bonsai]
endpoint = "http://127.0.0.1:8080"
model = "Bonsai-8B"
```

Bonsai's configuration is separate from Ollama's `llm.endpoint` and `llm.model`, so switching between them preserves those settings. `llm.timeout_seconds` and `llm.max_output_tokens` control Bonsai requests; `llm.context_tokens` sets the managed server's context when installed. Bonsai uses constrained JSON with thinking disabled. Recipient, folder, filename, and retention policies still apply locally. Shortened document excerpts require review; unavailable servers or invalid results fall back to local rules. `paperless doctor` checks the selected server and model.

For Bonsai 8B on the pinned runtime, launch an existing server with `--no-jinja` so structured JSON works with its non-thinking template. Managed installations include this flag automatically.

The Bonsai service remains installed when switching providers. To stop it and prevent startup at login:

```bash
launchctl bootout "gui/$(id -u)" "$HOME/Library/LaunchAgents/com.paperless.bonsai.plist"
rm "$HOME/Library/LaunchAgents/com.paperless.bonsai.plist"
```

### Command-line operations

```bash
paperless doctor               # Check tools, model, and configured paths
paperless process-once         # Process the inbox once and exit
paperless dry-run example.pdf  # Analyze a document without creating a job
paperless backup               # Create an immediate SQLite snapshot
paperless url                  # Print the configured dashboard URL
```

Run `paperless help` for the complete command list.

Homebrew manages its own background service. For a binary installed without Homebrew, `paperless service install` writes the LaunchAgent `com.paperless.scanner`. LaunchAgents written by earlier versions lack the search path for the Homebrew OCR tools; run these commands once to update one:

```bash
paperless service install
paperless service stop
paperless service start
```

## Development

Building from source requires Go, Bun, the OCR/PDF tools, and Ollama, Bonsai, or an available Apple Foundation Models `fm` command. Node.js is not needed. `go.mod` pins the Go release used for builds, and any Go from 1.21 downloads it automatically; `.bun-version` records the Bun version used in CI, which is also the minimum: type checking, linting, and formatting use the tools built into Bun 1.5. The Makefile is the main development entry point:

```bash
make help
make setup
make run
```

`make setup` builds Paperless, opens the native macOS folder chooser, writes the private user configuration, installs missing runtime dependencies, downloads the configured Ollama model, installs Bonsai, or checks `fm` for Apple Foundation Models, creates the SQLite database, and prepares the runtime folders.

Use a disposable configuration for development or testing:

```bash
make setup \
  CONFIG=/tmp/paperless-demo/config.toml \
  BASE=/tmp/paperless-demo/runtime \
  ARCHIVE=/tmp/paperless-demo/archive \
  PORT=9988

make run CONFIG=/tmp/paperless-demo/config.toml
make open CONFIG=/tmp/paperless-demo/config.toml
```

Common checks:

```bash
make fmt
make fmt-check
make lint
make test-unit
make test
make web-test
make test-ocr
make acceptance FILE=/path/to/a/real-scan.pdf
make vulncheck
make check
```

`make fmt` formats Go with gofmt and the frontend with `bun fmt`. `make fmt-check` and `make lint` are read-only checks; both run in CI and before release builds. Frontend-only commands are `make web-fmt`, `make web-fmt-check`, and `make web-lint`. `make check` runs formatting checks, linting, frontend tests, and the full Go test suite.

`make test-ocr` runs the OCR tests that use generated pages, and CI runs them too. They are skipped when Tesseract, Poppler, or qpdf is missing. `make acceptance` also runs the tests that need a real scan, which stay local.

`make vulncheck` scans the Go code, the pinned Go release, and the frontend dependencies for known vulnerabilities. CI runs it every Monday, and on changes to dependencies or toolchain versions, so a new advisory does not fail unrelated pull requests. When it reports a Go standard library problem, run `make go-update` to move `go.mod` to the latest patch release.

To check real inference against a running Bonsai 8B server using a synthetic invoice:

```bash
PAPERLESS_BONSAI_TEST_ENDPOINT=http://127.0.0.1:8080 go test -count=1 ./internal/classify -run '^TestBonsaiLiveClassification$'
```

The React dashboard source lives in `web/` and is built with Bun and embedded into the Go binary. Generated files in `internal/app/webdist/` are ignored by Git and rebuilt in CI and for every release. The Makefile installs frontend dependencies from the lockfile and builds these assets before Go builds, tests, and vet checks. If invoking Go directly from a fresh checkout, run `make web-build` first.

For frontend development, run the API and Bun development server separately:

```bash
make serve
make web-dev
```

SQL migrations live in `internal/db/migrations/`, queries in `internal/db/queries/`, and generated sqlc code in `internal/db/sqlc/`. After changing SQL, run `make sqlc` and `make test`.

The OCR pipeline retains the raw text and searchable PDF separately from the saved block JSON. Formatted text renders saved blocks directly; Markdown is not generated. Inbox files and dashboard uploads share a processing queue with two OCR workers by default; configure `ocr.workers` from 1–8 to change concurrency. Classification runs one document at a time while other documents continue OCR. The inbox checks file stability across each batch and keeps discovering new files while queued documents process.

The processing folder is a workspace. After OCR, Paperless removes the input copy, rendered pages and single-page PDFs; the untouched original stays in `raw`. Cleaned page images and OCR word positions remain for the overlay view. Those images are lossless, and OCR reads them. Searchable PDFs show large pages with grain, such as photos, as high-quality JPEGs so that they open quickly; clean print stays lossless. Dry runs remove their workspace when they finish. Each service start also clears leftovers from earlier versions and interrupted dry runs older than a day, keeping the files of failed and unfinished documents.

The queue is stored in the same SQLite database as the documents, using the embedded [goqite](https://github.com/maragudk/goqite) library, so it needs no separate service. Queued documents survive restarts and upgrades. A document interrupted by a restart starts again from its raw copy; after a crash this can take up to a minute, until the stopped process's reservation expires. A document that stops the process three times is marked as failed and can be retried from the dashboard. `paperless process-once` also finishes work left in the queue.

## Releases and the Homebrew tap

The Paperless repository is the source of truth for releases. Every merge to `main` updates a draft on the [Releases page](https://github.com/coryoso/paperless/releases) with the next version and its release notes. To release, open the draft, check it, and publish it.

Publishing a stable semantic-versioned GitHub release, such as `v1.2.3`, triggers one workflow that:

1. checks formatting and linting, tests the application, builds the web assets from source, and embeds them in native Apple silicon/Intel binaries;
2. signs the binaries with Developer ID and waits for Apple notarization, or ad-hoc signs them with a warning when no certificate is configured;
3. verifies the signatures again after packaging and publishes checksums;
4. updates `Formula/paperless.rb` directly in `coryoso/homebrew`.

Prereleases receive downloadable artifacts but do not update Homebrew. The tap contains only formula definitions and does not create duplicate releases of its own. Signing setup and rotation are documented in [docs/CODE_SIGNING.md](docs/CODE_SIGNING.md).

The dashboard header shows the running version; **Settings → About Paperless** also shows its commit and build time. Every release archive includes a `build.json` manifest with the same metadata embedded in the binary. Use `paperless version` for the version or `paperless version --json` for the manifest. Local `make build` builds use `dev`, the current Git commit, and the UTC build time; override these with `VERSION`, `COMMIT`, and `BUILT_AT` when building a release manually. Direct `go build` builds default to `dev` with unrecorded commit and build time.

The [Release Drafter workflow](.github/workflows/release-drafter.yml) maintains the draft. It creates no tag and builds nothing; GitHub creates the tag from `main` when the draft is published. The version depends only on the labels of the merged pull requests: `feature` and `breaking` raise the minor version while Paperless is below 1.0, and everything else raises the patch version. Label a pull request `major` or `minor` to force a larger bump. Publish from the Releases page, because releases published by a workflow with the default `GITHUB_TOKEN` do not start the release workflow.

Drafts and GitHub's **Generate release notes** button produce the same notes, grouped by pull request label in [.github/release.yml](.github/release.yml). The [pull request workflow](.github/workflows/pull-request.yml) sets those labels from the pull request title and fails when a pull request ends up without one:

| Title | Label | Section |
| --- | --- | --- |
| `feat!: ...`, or any type with `!` | `breaking` | 💥 Breaking Changes |
| `feat: ...` | `feature` | 🚀 Features |
| `fix: ...` | `fix` | 🐛 Bug Fixes |
| `perf: ...` | `performance` | ⚡ Performance |
| `chore(deps): ...`, `build(deps): ...` | `dependencies` | ⬆️ Dependencies |
| `docs: ...` | `documentation` | 📚 Documentation |
| `chore`, `ci`, `build`, `refactor`, `test`, `style`, `revert` | `maintenance` | 🧰 Maintenance |

Scopes such as `feat(web): ...` work with every type. Label a pull request `skip-changelog` to leave it out of the notes. The version rules and label patterns are in [.github/release-drafter.yml](.github/release-drafter.yml); keep its sections in sync with `.github/release.yml`.

Document categories have been removed from extraction schemas, review controls,
SQLite routing examples and learned routing keys. Routing uses sender, recipient,
capacity and destination. Paper retention requires review rather than a category rule.
The normalized metadata projection removes salutations and normalizes shouting-case
names and postal lines while preserving mixed-case spelling and short organization
acronyms. Postal addresses retain ordered lines instead of assuming a country-specific
address schema. Saved recipient profiles override the normalized identity on approval;
the extracted identity and source OCR are preserved. Original upload names are available
in a labeled disclosure; the header shows the current proposed filename.


Postal addresses persist explicit `street_name`, `house_number`, `postal_code` and
`city` components alongside source lines. Unknown components stay empty. The most
complete address is primary (first occurrence breaks ties); alternatives remain
available. The recipient review form accepts separate street/number, postcode and
city inputs, and saves explicit components when approved. Dates use the browser's
locale in the interface and remain ISO dates in JSON and filenames.

The PDF viewer persists page choices in `document_pages`. Scanned pages with very
little dark interior content and no confident OCR text are suggested for exclusion;
printed forms and photos are retained. Empty embedded-text pages also require a
visual blank check. Suggested exclusions force review before automatic filing.
Users can restore any suggested page, compare with the original, and preview the
selected PDF. Approval files that selection. Original scans and OCR blocks retain
all source pages and their original numbering; page cuts do not erase extraction
evidence. At least one page must remain. Reprocessing resets page decisions.
