module github.com/smartpcr/agent-plugin/src/harness

go 1.27.5

require (
	// The Azure Entra route's authentication, internal/llm/provider/azureentra (DH-D-LLM-9,
	// C186): chosen by docs/harness/libs/azure-sdk-for-go-azidentity.md for the
	// non-interactive Entra token credentials (azidentity) and their option and token
	// types (azcore). Linked only under the dsh_azure tag (D-M5-3, INV-M5-6) and imported
	// only by that package (archtest CloudModules rule 4); MIT, no cgo.
	github.com/Azure/azure-sdk-for-go/sdk/azcore v1.24.1
	// The Entra token credentials of the Azure Entra route (DH-D-LLM-9); as above.
	github.com/Azure/azure-sdk-for-go/sdk/azidentity v1.15.0
	// One semantic-version dialect for internal/util/version (DH-D-UTIL-4): chosen by
	// docs/harness/libs/semver.md DH-ADR-SEMVER-1 for npm-style ranges with
	// prereleases on request; MIT, no dependencies (RM-10).
	github.com/Masterminds/semver/v3 v3.5.0
	// The Bedrock route's authentication, internal/llm/provider/bedrock (DH-D-LLM-7, C184):
	// chosen by docs/harness/libs/aws-sdk-go-v2.md for the standard credential chain
	// (config), SigV4 (aws/signer/v4) and the response framing (aws/protocol/eventstream);
	// no service client. Linked only under the dsh_bedrock tag (D-M5-3, INV-M5-6) and
	// imported only by that package (archtest CloudModules rule 4); Apache-2.0, no cgo.
	github.com/aws/aws-sdk-go-v2 v1.49.0
	// The vnd.amazon.eventstream decoder of the Bedrock route (DH-D-LLM-7); as above.
	github.com/aws/aws-sdk-go-v2/aws/protocol/eventstream v1.7.29
	// The AWS standard credential chain of the Bedrock route (DH-D-LLM-7); as above.
	github.com/aws/aws-sdk-go-v2/config v1.33.27
	// Line diffs for internal/util/textdiff (DH-D-FS-2): chosen by
	// docs/harness/libs/diff.md; BSD-3-Clause and MIT, no requirements.
	github.com/aymanbagabas/go-udiff v0.4.2
	// One glob dialect, shared by internal/util/glob (DH-D-UTIL-4: chosen by
	// docs/harness/libs/picomatch.md DH-ADR-PICOMATCH-1 for `**` and `{a,b}`) and
	// internal/util/search (DH-D-FS-3: chosen by docs/harness/libs/vscode-ripgrep.md
	// and picomatch.md); MIT, no dependencies (RM-10), no cgo.
	github.com/bmatcuk/doublestar/v4 v4.10.4
	// test-only: DH-D-WEBAPP-6 keyless browser lane (C85)
	// The DevTools protocol types chromedp v0.24.0 requires, at its pinned version;
	// imported only by internal/testkit/browser with chromedp (archtest rule 9); MIT.
	github.com/chromedp/cdproto v0.160.1
	// test-only: DH-D-WEBAPP-6 keyless browser lane (C85)
	// Drives headless Chromium over the DevTools pipe for the browser lane: chosen by
	// docs/harness/libs/playwright.md DH-ADR-PLAYWRIGHT-1; imported only by
	// internal/testkit/browser (archtest rule 9), never linked into dsh (M3-C-5); MIT.
	github.com/chromedp/chromedp v0.24.0
	// The Agent Client Protocol over stdio (DH-D-SDK-9, C143): docs/harness/areas/sdk-acp-typert.md
	// names the upstream Go SDK for ACP in both directions; imported only by
	// internal/wire/acpwire (archtest M4 rule 1); Apache-2.0, no requirements (RM-10), no cgo.
	github.com/coder/acp-go-sdk v0.20.0
	// The browser terminal's socket (DH-D-API-8, C150): chosen by docs/harness/libs/ws.md
	// DH-ADR-WS-1 for a context on every read, write and ping; imported only by
	// internal/host/wsconn (archtest M4 rule 1); ISC-style licence, no requirements
	// (RM-10), no cgo.
	github.com/coder/websocket v1.8.15
	// The POSIX half of the pseudo-terminal in internal/world/proc (DH-D-EXEC-5, C112):
	// docs/harness/libs/node-pty.md names it the drop-in for the POSIX allocation; the
	// Windows half is own ConPTY code on golang.org/x/sys/windows. Imported only by
	// internal/world/proc (archtest M4 rule 1); MIT, no requirements, no cgo (RM-10, F-3).
	github.com/creack/pty v1.1.24
	// The Gherkin runner of the harness's e2e suites in test/e2e/harness-DSH (the
	// Gherkin feature files of each story stage); MIT. Test code only: no package of dsh
	// imports it, so it is never linked into the binary. The same version as
	// src/go/test/e2e and tools/harness-gate, so the repository has one Gherkin dialect.
	github.com/cucumber/godog v0.16.0
	// The mode names the screen adapter intercepts, from the parser go-headless-term
	// is built on; imported only by internal/world/terminal/screen/headless.go; MIT.
	github.com/danielgatis/go-ansicode v1.0.14
	// The host-side terminal emulator behind the harness Screen interface
	// (DH-D-EXEC-6, C113): chosen, provisionally, by docs/harness/libs/xterm.md
	// DH-ADR-XTERM-1; imported only by internal/world/terminal/screen/headless.go;
	// MIT, requires only MIT modules of the same author and uniwidth (RM-10), no cgo.
	github.com/danielgatis/go-headless-term v1.0.9
	// The expression engine behind the loader's Evaluator seam, internal/boot/expr
	// (DH-D-LOADER-5): chosen by docs/harness/libs/cordis-loader.md (DH-LIB-LOADEREXPR)
	// for typed checking and no side effects; MIT, no dependencies (RM-10).
	github.com/expr-lang/expr v1.17.8
	// Change notifications for internal/util/watch (DH-D-UTIL-3): chosen by
	// docs/harness/libs/chokidar.md DH-ADR-CHOKIDAR-1; BSD-3-Clause, requires only
	// golang.org/x/sys.
	github.com/fsnotify/fsnotify v1.10.1
	// Math passthrough for internal/ui/render (DH-D-UICONV-2): keeps $..$ and $$..$$ as
	// source so the sanitizer sees escaped text, chosen by docs/harness/libs/micromark.md
	// (DH-LIB-MICROMARKMATH); imported only by internal/ui/render (archtest rule 1);
	// Apache-2.0, requires only goldmark.
	github.com/gohugoio/hugo-goldmark-extensions/passthrough v0.6.0
	// Schema inference and full JSON Schema validation for internal/schema
	// (DH-D-UTIL-1): chosen by docs/harness/libs/zod.md DH-ADR-SCHEMA-1; MIT, no
	// non-test dependencies (RM-10).
	github.com/google/jsonschema-go v0.4.3
	// Stream multiplexer of the SSH world over the operator's OpenSSH client's standard
	// streams, internal/world/ssh only (DH-ADR-SANDBOX-7, archtest): the owner's answer to
	// the impl.md sec. 9.1 default (M4-C-10), smux the alternative; the transport is the
	// operator's ssh, not x/crypto/ssh. MPL-2.0, linked unmodified; no requirements
	// (RM-10), no cgo.
	github.com/hashicorp/yamux v0.1.2
	// Opt-in response gzip of host.listen, internal/host/listen (DH-D-HOST-1): chosen by
	// docs/harness/libs/compression.md DH-ADR-COMPRESSION-1 (package gzhttp, zstd
	// disabled); BSD-3-Clause and Apache-2.0, no requirements (RM-10), no cgo. Its
	// zstd decoder reads upstream format-4 sessions in internal/session/upstreamimport
	// (DH-D-STORE-10): docs/harness/libs/klauspost-compress-zstd.md.
	github.com/klauspost/compress v1.20.4
	// The Landlock ruleset of the launch stage, internal/world/sandbox/launch (DH-D-SANDBOX-4):
	// chosen by docs/harness/libs/node-addon-system.md (DH-LIB-GOLANDLOCK, DH-ADR-NATIVESYSTEM-1)
	// for its structure layouts and version table; only NewRulesetFD, PathAccess,
	// LandlockRestrictSelf and LandlockGetABIVersion are called, never Restrict*; MIT,
	// requires golang.org/x/sys and psx (RM-10).
	github.com/landlock-lsm/go-landlock v0.11.2
	// The MCP client and server of internal/connect/mcp/conn (DH-D-CONNECT-1, C130),
	// pinned by the M4 plan and architecture (DH-ADR-MCP-2: one wrapper is the sole
	// importer, archtest M4 rule 1). docs/harness/libs/modelcontextprotocol.md section 5
	// names the official go-sdk instead; this follows the plan and the doc is to be
	// reconciled (RM-10). MIT; links google/uuid, jsonschema-go, santhosh-tekuri/jsonschema,
	// spf13/cast and yosida95/uritemplate, no cgo.
	github.com/mark3labs/mcp-go v1.7.0
	// The allow-list HTML sanitizer of internal/ui/render (DH-D-UICONV-2, C76): chosen by
	// docs/harness/libs/micromark.md (DH-LIB-DOMPURIFY); imported only by internal/ui/render
	// (archtest rule 1); BSD-3-Clause, requires douceur, gorilla/css and golang.org/x/net.
	github.com/microcosm-cc/bluemonday v1.0.27
	// The cordis port (packages cordis, loader, timer) the harness is built on
	// (design.md sec. 4.2, DH-ADR-26, RM-4): pinned to a committed revision, never
	// replaced, so a GOWORK=off release build resolves it from this go.mod and go.sum.
	github.com/smartpcr/agent-plugin/src/go v0.1.5
	// The SDK module (jsonrpc codec, protocol message types and schema) the harness
	// serves (design.md sec. 4.2, DH-ADR-26, RM-4): pinned the same way.
	github.com/smartpcr/agent-plugin/src/sdk v0.0.0-20261203110653-1fc3ec8610ce
	// The fixed command tree, help routing and completion scripts of internal/cli
	// (DH-D-CLI-1): chosen by docs/harness/libs/commander.md section 5
	// (DH-LIB-COMMANDER); Apache-2.0, links pflag and, on Windows only, mousetrap.
	github.com/spf13/cobra v1.10.2
	// Option parsing of internal/cli/cmdline in both stages (DH-ADR-COMMANDER-1):
	// chosen by docs/harness/libs/commander.md section 5; BSD-3-Clause, no requirements.
	github.com/spf13/pflag v1.0.10
	// CommonMark and GFM to HTML for internal/ui/render (DH-D-UICONV-2, C76), raw HTML off:
	// chosen by docs/harness/libs/micromark.md (DH-LIB-MICROMARK); imported only by
	// internal/ui/render (archtest rule 1); MIT, no dependencies (RM-10).
	github.com/yuin/goldmark v1.8.7
	// The operating-system keychain that holds the secret store's data key,
	// internal/human/secret/keychain (DH-D-HUMAN-8, C136): chosen by
	// docs/harness/libs/README.md (DH-LIB-HUMANKEYRING) and
	// docs/harness/areas/interaction-credentials.md DH-ADR-HUMAN-9; imported only by
	// internal/human/secret/keychain (archtest M4 rule 1), and not on macOS, where it
	// would start /usr/bin/security itself. MIT; requires wincred (Windows) and
	// godbus/dbus (Linux), no cgo (RM-10, F-3).
	github.com/zalando/go-keyring v0.2.8
	// The one YAML dialect, imported only by internal/boot/yamlx (DH-D-BOOT-4,
	// DH-D-LOADER-2): chosen by docs/harness/libs/yaml.md DH-ADR-YAML-1 for comments
	// on nodes and positions; Apache-2.0 and MIT, no dependencies (RM-10).
	go.yaml.in/yaml/v4 v4.0.0
	// SSH server of the e2e suite's ephemeral scratch account (service:ssh-scratch-account,
	// test/e2e/harness-DSH-M4 only): the operator's OpenSSH client reaches it on loopback.
	// Test code only, never linked into dsh, whose ssh world runs OpenSSH (DH-ADR-SANDBOX-7);
	// BSD-3-Clause, requires golang.org/x/sys at the version pinned here.
	golang.org/x/crypto v0.60.0
	// The HTML tokenizer bluemonday sanitizes with, held at a current release so its
	// parser fixes reach the sanitizer; the render tests parse the output with its html
	// package (DH-T-UICONV-8); BSD-3-Clause.
	// Image decoding for attachments (DH-LIB-SHARP): chosen by docs/harness/libs/sharp.md;
	// its webp decoder validates a dsh headless --attach WebP file; BSD-3-Clause.
	// Also the font family names of the office missing-font report
	// (golang.org/x/image/font/sfnt, DH-ADR-LIBREOFFICEKIT-2).
	golang.org/x/image v0.48.0
	// Also the charset decoding of fetched pages in internal/connect/web/httpfetch
	// (golang.org/x/net/html/charset, DH-ADR-CONNECT-9, DH-LIB-CONNECT); BSD-3-Clause.
	// v0.64.0 fixes GO-2026-7052, which govulncheck reported against v0.63.0; it
	// requires golang.org/x/crypto v0.60.0, pinned above.
	golang.org/x/net v0.64.0
	// The Vertex route's authentication, internal/llm/provider/vertex (DH-D-LLM-8, C185):
	// chosen by docs/harness/libs/golang-oauth2-google.md for the Google
	// application-default credentials (oauth2/google) and their refreshing token
	// source; it requires cloud.google.com/go/compute/metadata v0.3.0. Linked only under
	// the dsh_vertex tag (D-M5-3, INV-M5-6) and imported only by that package (archtest
	// CloudModules rule 4); BSD-3-Clause, no cgo.
	golang.org/x/oauth2 v0.38.0
	// File identity, locks, POSIX rename and filesystem type for internal/util/fsx
	// (DH-D-FS-1): docs/harness/libs/node-fs-path-os-zlib.md; BSD-3-Clause.
	golang.org/x/sys v0.50.0
	// Unicode composition for the screen adapter, which joins a combining mark to the
	// character before it as go-headless-term keeps one rune per cell (DH-T-XTERM-9),
	// and the NFKD/NFC folding of the pick-list filter (DH-LIB-FUZZYSORT, chosen by
	// docs/harness/libs/fuzzysort.md); imported only by internal/world/terminal/screen
	// and internal/util/textsearch, and its language tags by internal/x/translate
	// (x-recommendations-misc.md §6.1); BSD-3-Clause, already in the module graph (RM-10).
	golang.org/x/text v0.44.0
	// The session store's engine, imported only by internal/session/store/sqlite
	// (DH-D-STORE-2): chosen by docs/harness/libs/sqlite.md DH-ADR-SQLITE-1 as pure
	// Go, so the harness stays a single static binary with no cgo and no system
	// SQLite (NG-4); BSD-3-Clause, requires only its modernc.org runtime (RM-10).
	// Measured by TestBudgetStoreAppend before anything was built on it (fact F-2).
	modernc.org/sqlite v1.62.0
	// The shell parser of internal/x/forge/bind (DH-D-XFORGE-5, C211): chosen by
	// docs/harness/libs/shell-quote.md to read a logged command line into its literal
	// words; only its syntax package is imported, and only there (archtest
	// SingleImporters). BSD-3-Clause, no cgo (RM-10).
	mvdan.cc/sh/v3 v3.14.1
)

require (
	cloud.google.com/go/compute/metadata v0.3.0 // indirect
	github.com/Azure/azure-sdk-for-go/sdk/internal v1.13.1 // indirect
	github.com/AzureAD/microsoft-authentication-library-for-go v1.10.1 // indirect
	github.com/aws/aws-sdk-go-v2/credentials v1.21.8 // indirect
	github.com/aws/aws-sdk-go-v2/feature/ec2/imds v1.20.12 // indirect
	github.com/aws/aws-sdk-go-v2/internal/configsources v1.5.15 // indirect
	github.com/aws/aws-sdk-go-v2/internal/endpoints/v2 v2.8.15 // indirect
	github.com/aws/aws-sdk-go-v2/internal/v4a v1.5.15 // indirect
	github.com/aws/aws-sdk-go-v2/service/internal/accept-encoding v1.13.27 // indirect
	github.com/aws/aws-sdk-go-v2/service/internal/presigned-url v1.14.15 // indirect
	github.com/aws/aws-sdk-go-v2/service/signin v1.14.3 // indirect
	github.com/aws/aws-sdk-go-v2/service/sso v1.39.8 // indirect
	github.com/aws/aws-sdk-go-v2/service/ssooidc v1.44.8 // indirect
	github.com/aws/aws-sdk-go-v2/service/sts v1.55.0 // indirect
	github.com/aws/smithy-go v1.28.11 // indirect
	// CSS parsing bluemonday links; the render policy allows no style, so it parses nothing
	// (DH-D-UICONV-2); MIT.
	github.com/aymerick/douceur v0.2.0 // indirect
	github.com/cucumber/gherkin/go/v42 v42.0.0 // indirect
	github.com/cucumber/messages/go/v34 v34.2.0 // indirect
	github.com/danielgatis/go-iterator v0.0.1 // indirect
	github.com/danielgatis/go-utf8 v1.0.1 // indirect
	github.com/danielgatis/go-vte v1.0.11 // indirect
	// The Windows Credential Manager calls go-keyring makes, on golang.org/x/sys/windows,
	// no cgo (DH-LIB-HUMANKEYRING); MIT.
	github.com/danieljoos/wincred v1.2.3 // indirect
	github.com/dustin/go-humanize v1.1.0 // indirect
	github.com/go-json-experiment/json v0.0.0-20260213210345-44df1a37e875 // indirect
	// The session-bus client go-keyring reaches the Linux Secret Service with: a unix socket,
	// pure Go (DH-LIB-HUMANKEYRING); BSD-2-Clause.
	github.com/godbus/dbus/v5 v5.2.2 // indirect
	github.com/golang-jwt/jwt/v5 v5.4.0 // indirect
	github.com/google/uuid v1.6.0 // indirect
	// The CSS scanner douceur requires (DH-D-UICONV-2); BSD-3-Clause.
	github.com/gorilla/css v1.0.1 // indirect
	github.com/hashicorp/go-immutable-radix v1.3.1 // indirect
	github.com/hashicorp/go-memdb v1.3.5 // indirect
	github.com/hashicorp/golang-lru v0.5.4 // indirect
	github.com/inconshreveable/mousetrap v1.1.0 // indirect
	github.com/kylelemons/godebug v1.1.0 // indirect
	github.com/mattn/go-isatty v0.0.24 // indirect
	github.com/ncruces/go-strftime v1.1.0 // indirect
	github.com/pkg/browser v0.0.0-20240102092130-5ac0b6a4141c // indirect
	github.com/remyoudompheng/bigfft v0.0.0-20230129092748-24d4a6f8daec // indirect
	github.com/santhosh-tekuri/jsonschema/v6 v6.0.2 // indirect
	github.com/spf13/cast v1.7.1 // indirect
	github.com/unilibs/uniwidth v0.1.0 // indirect
	github.com/yosida95/uritemplate/v3 v3.0.2 // indirect
	golang.org/x/sync v0.25.0 // indirect
	// Required by go-landlock's all-threads path, which the harness never calls; without cgo it
	// uses syscall.AllThreadsSyscall and compiles no C (node-addon-system.md); BSD-3-Clause OR
	// GPL-2.0-only.
	kernel.org/pub/linux/libs/security/libcap/psx v1.2.78 // indirect
	// The pinned libc translation the SQLite driver is generated against
	// (DH-ADR-SQLITE-1): modernc.org/sqlite builds only with the exact libc it was
	// transpiled with, so the pair is pinned together and moves only together after a
	// new F-2 measurement (docs/stories/harness-DSH-M1/evidence/DH-S-7.md); BSD-3-Clause.
	modernc.org/libc v1.80.1 // indirect
	modernc.org/mathutil v1.7.1 // indirect
	modernc.org/memory v1.12.1 // indirect
)
