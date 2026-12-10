# cortext.go

Pure Go package for [Cortext](https://github.com/augmem/cortext) — no CGO required.

Natives and EmbeddingGemma-2 model shards are **not** in this module. On first
use the package downloads the matching
[augmem/cortext.cpp](https://github.com/augmem/cortext.cpp/releases) release
asset, verifies its SHA-256, and unpacks it:

```text
cortext-assets-<version>.tar.gz
cortext-assets-<version>.tar.gz.sha256
```

Default assets version: **3.0.0** (`AssetsVersion`), i.e. engine v3.0.0.
Shipping native targets: `linux-aarch64`, `linux-x86_64`, `macos-aarch64`,
`macos-x86_64`, `windows-x86_64`.

## Install

The module path is `github.com/augmem/cortext.go/v3` from v3.0.0 on (Go's
major-version rule). Upgrading from v2 means changing the import path:

```go
import cortext "github.com/augmem/cortext.go/v3"
```

```bash
go get github.com/augmem/cortext.go/v3@v3.0.0
```

## Use

```go
package main

import (
	"fmt"

	cortext "github.com/augmem/cortext.go/v3"
)

func main() {
	engine, err := cortext.New(":memory:", nil)
	if err != nil {
		panic(err)
	}
	defer engine.Close()

	ctx, err := engine.ProcessText("Bailey likes tennis balls.", "chat/main")
	if err != nil {
		panic(err)
	}
	fmt.Println(ctx["should_interrupt"])

	embedding, err := engine.EmbedText("embed without storing")
	if err != nil {
		panic(err)
	}
	fmt.Println(len(embedding)) // 512 by default (EmbeddingGemma-2)
}
```

> `cortext.go/v3` requires engine v3.0.0 or later, which the default assets
> version provides. `New` probes the loaded native's `cortext_config` struct
> size (48 bytes on 64-bit) and rejects incompatible older natives cleanly.

### Context packet

A query context leads with `standing_memory` (standing directives such as
"Always ...", outside the retrieved ranking; show it ahead of
`retrieved_memory` and do not count it against a cut of the retrieved list),
then `retrieved_memory`, then `working_memory`.

Each memory carries `content`: every signal payload of the memory as
`{size_bytes, mimetype, timestamp, base64}`, in signal order. `timestamp` is
that payload's stored signal time in ms since the Unix epoch (0 when unknown).
`modality` is the modality the signals share, or `"mixed"` when they differ
(for example a turn's text and the photo sent with it under one source), and
the memory's `mimetype` is that of its first signal. Memories come back whole
unless you set an evidence budget.

### Evidence budget

`ProcessOptions.EvidenceBudgetBytes` (zero = whole memories) fits
`standing_memory` plus `retrieved_memory` within a byte budget on any process
call: text counts its UTF-8 bytes, other payloads 480 bytes each, grouped
memories keep their members most similar to the query, and more distinct
memories are kept trimmed before lower-ranked ones are left out (8,000 tokens
at 4.35 chars/token is 34,800 bytes).

```go
ctx, err := engine.ProcessTextWithOptions("When is the marathon long run?", "query/main",
	&cortext.ProcessOptions{Retention: cortext.RetentionEphemeral, EvidenceBudgetBytes: 34_800})
```

### Reference time

A query (`RetentionEphemeral`) call can be asked about a point in time.
`ProcessOptions.ReferenceTime` adds the long-term memories nearest that time
(past or future) to the retrieval candidates; nothing is dropped for being
later. `AsOf: true` also hides memories that start after it. The zero
`ReferenceTime` leaves retrieval unchanged; non-query calls ignore it.

```go
ctx, err := engine.ProcessTextWithOptions("Which pier does the ferry leave from?", "query/main",
	&cortext.ProcessOptions{
		Retention:     cortext.RetentionEphemeral,
		ReferenceTime: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC),
		AsOf:          true,
	})
```

An option the loaded native cannot read (an evidence budget or reference time
on an older engine) returns an error instead of being ignored.

### Text with media

`ProcessTextWithMedia` (and its `JSON` / `AndOptions` variants) encodes the
text but stores `Media.Data` as the signal's payload under `Media.MimeType`.
Nil or empty media stores the text itself. A `text/*` payload is used as text
(keyword index, standing memories, packet text); any other MIME type is an
opaque payload. Natives without the text-media entry point return an error.

```go
withMedia, err := engine.ProcessTextWithMedia(
	"A photo of the parking ticket.", "chat/main",
	&cortext.Media{Data: jpegBytes, MimeType: "image/jpeg"},
)
```

## Assets

| Env | Purpose |
| --- | --- |
| `CORTEXT_ASSETS_VERSION` | Release version to fetch (default `3.0.0`) |
| `CORTEXT_ASSETS_DIR` | Pre-unpacked release tree (`native/` + `models/`) — skips download |
| `CORTEXT_ASSETS_URL` | Override archive URL |
| `CORTEXT_ASSETS_SHA256` | Override expected archive checksum |
| `CORTEXT_ASSET_CACHE_DIR` | Parent cache dir for downloaded versions |
| `CORTEXT_LIBRARY_PATH` | Explicit shared library path (skips asset native selection) |
| `CORTEXT_GEMMA2_MODEL_PATH` | Explicit `embeddinggemma-2-Q8_0.gguf` file path |
| `CORTEXT_GEMMA2_MMPROJ_PATH` | Explicit multimodal projector `mmproj-embeddinggemma-2-Q8_0.gguf` path |
| `CORTEXT_MODEL_DIR` | Directory containing pre-assembled EmbeddingGemma-2 GGUF files |
| `CORTEXT_MODEL_CACHE_DIR` | Where `MaterializeModel` writes reassembled GGUF models |
| `CORTEXT_GEMMA2_GPU_LAYERS` | GPU offload layer count (`0` forces CPU, useful on macOS VMs) |

There is no vendored `native/` or `models/` tree and no sibling-checkout search.
Load order:

1. `CORTEXT_LIBRARY_PATH` if set
2. Otherwise `EnsureAssets()` → `native/<platform-tag>/…` from the release tarball

Release natives from v3.0.0 on do **not** embed weights. The engine requires
external EmbeddingGemma-2 Q8_0 (`embeddinggemma-2-Q8_0.gguf`) and its sibling
multimodal projector (`mmproj-embeddinggemma-2-Q8_0.gguf`), producing 512-dim
embeddings by default. When both `CORTEXT_GEMMA2_MODEL_PATH` and
`CORTEXT_MODEL_DIR` are unset, `New` automatically calls `MaterializeModel`
(reassembling and SHA-256 verifying both GGUF files from the release asset
tree into the model cache) and passes their paths to the native library during
creation. Explicit `CORTEXT_GEMMA2_MODEL_PATH`, `CORTEXT_GEMMA2_MMPROJ_PATH`,
and `CORTEXT_MODEL_DIR` overrides are validated fail-fast and forwarded to the
native (including through the CRT on Windows).

Offline prep:

```bash
./scripts/fetch_assets.sh /path/to/assets
export CORTEXT_ASSETS_DIR=/path/to/assets
```

## Develop

```bash
CGO_ENABLED=0 go test . -timeout 20m
CGO_ENABLED=0 go test . -short   # no network
CORTEXT_REQUIRE_ENGINE_V5=1 CGO_ENABLED=0 go test . -timeout 20m  # as CI: v5 tests fail instead of skipping
```

## Release

```bash
git tag -a v3.0.0 -m "cortext.go v3.0.0"
git push origin v3.0.0
```

Bump `AssetsVersion` in `version.go` when pinning a new augmem/cortext.cpp assets line.
