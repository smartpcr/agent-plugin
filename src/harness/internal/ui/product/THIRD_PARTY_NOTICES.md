# Third-party notices: dsh

`dsh` is MIT-licensed (see the repository `LICENSE`). It links the Go modules
below; each keeps its own licence, whose full text ships in that module's
source at the version named here. The list is the module graph of
`go list -deps ./cmd/dsh` on Linux and Windows, plus the modules of
`internal/ui/render` (DH-D-UICONV-2), which the web transcript links. Test-only
modules (chromedp, godog, x/net/html in tests) are not linked and are not listed.
Until the `DH-LIB-NOTICES` generator lands (docs/harness/libs/build-test-toolchain.md),
this file is kept by hand: a change to `src/harness/go.mod` that adds or moves a
linked module updates its row here.

| Module | Version | Licence | Linked by |
|---|---|---|---|
| `github.com/aymerick/douceur` | v0.2.0 | MIT | bluemonday (render) |
| `github.com/danieljoos/wincred` | v1.2.3 | MIT | go-keyring (human/secret/keychain, Windows) |
| `github.com/dustin/go-humanize` | v1.1.0 | MIT | modernc.org/libc |
| `github.com/expr-lang/expr` | v1.17.8 | MIT | internal/boot/expr |
| `github.com/fsnotify/fsnotify` | v1.10.1 | BSD-3-Clause | internal/util/watch |
| `github.com/gohugoio/hugo-goldmark-extensions/passthrough` | v0.6.0 | Apache-2.0 | internal/ui/render |
| `github.com/godbus/dbus/v5` | v5.2.2 | BSD-2-Clause | go-keyring (human/secret/keychain, Linux) |
| `github.com/google/jsonschema-go` | v0.4.3 | MIT | internal/schema |
| `github.com/google/uuid` | v1.6.0 | BSD-3-Clause | modernc.org/libc (Linux), mcp-go (connect/mcp/conn) |
| `github.com/gorilla/css` | v1.0.1 | BSD-3-Clause | douceur (render) |
| `github.com/hashicorp/yamux` | v0.1.2 | MPL-2.0 (unmodified; source at github.com/hashicorp/yamux) | internal/world/ssh |
| `github.com/inconshreveable/mousetrap` | v1.1.0 | Apache-2.0 | cobra (Windows) |
| `github.com/klauspost/compress` | v1.20.4 | BSD-3-Clause, Apache-2.0 | internal/host/listen, internal/session/upstreamimport |
| `github.com/landlock-lsm/go-landlock` | v0.11.2 | MIT | internal/world/sandbox/launch (Linux) |
| `github.com/mark3labs/mcp-go` | v1.7.0 | MIT | internal/connect/mcp/conn |
| `github.com/mattn/go-isatty` | v0.0.24 | MIT | modernc.org/libc (Windows) |
| `github.com/microcosm-cc/bluemonday` | v1.0.27 | BSD-3-Clause | internal/ui/render |
| `github.com/ncruces/go-strftime` | v1.1.0 | MIT | modernc.org/libc (Windows) |
| `github.com/remyoudompheng/bigfft` | v0.0.0-20230129092748-24d4a6f8daec | BSD-3-Clause | modernc.org/mathutil |
| `github.com/santhosh-tekuri/jsonschema/v6` | v6.0.2 | Apache-2.0 | mcp-go (connect/mcp/conn) |
| `github.com/spf13/cast` | v1.7.1 | MIT | mcp-go (connect/mcp/conn) |
| `github.com/spf13/cobra` | v1.10.2 | Apache-2.0 | internal/cli |
| `github.com/spf13/pflag` | v1.0.10 | BSD-3-Clause | internal/cli |
| `github.com/yosida95/uritemplate/v3` | v3.0.2 | BSD-3-Clause | mcp-go (connect/mcp/conn) |
| `github.com/yuin/goldmark` | v1.8.7 | MIT | internal/ui/render |
| `github.com/zalando/go-keyring` | v0.2.8 | MIT | internal/human/secret/keychain (Windows, Linux) |
| `go.yaml.in/yaml/v4` | v4.0.0 | Apache-2.0, MIT | internal/boot/yamlx |
| `golang.org/x/net` | v0.63.0 | BSD-3-Clause | bluemonday (render) |
| `golang.org/x/sys` | v0.50.0 | BSD-3-Clause | internal/util/fsx |
| `golang.org/x/text` | v0.44.0 | BSD-3-Clause | internal/world/terminal/screen, spf13/cast (connect/mcp/conn) |
| `kernel.org/pub/linux/libs/security/libcap/psx` | v1.2.78 | BSD-3-Clause OR GPL-2.0-only (used under BSD-3-Clause) | go-landlock (Linux) |
| `modernc.org/libc` | v1.80.1 | BSD-3-Clause | modernc.org/sqlite |
| `modernc.org/mathutil` | v1.7.1 | BSD-3-Clause | modernc.org/libc |
| `modernc.org/memory` | v1.12.1 | BSD-3-Clause | modernc.org/libc |
| `modernc.org/sqlite` | v1.62.0 | BSD-3-Clause | internal/session/store/sqlite |

The repository's own modules `github.com/smartpcr/agent-plugin/src/go` and
`github.com/smartpcr/agent-plugin/src/sdk` are under the repository's MIT licence.
