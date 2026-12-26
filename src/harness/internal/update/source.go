package update

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Bounds on what a feed may send: a manifest or checksums file is small, an
// archive is bounded by the size the verified manifest names.
const (
	MaxManifestBytes = 1 << 20
	MaxSumsBytes     = 1 << 20
	// MaxSilence is how long a body may send nothing before the read is
	// abandoned; each byte received restarts it, so a slow archive that keeps
	// arriving still completes.
	MaxSilence = time.Minute
)

// Source is one channel's feed: Base is the URL of the directory that holds
// update.json beside the archives. Client is handed out by internal/util/egress
// under an update-check permit; nothing in this package builds one. Requests
// carry no identifier, version or platform (DH-R-ELECTRONUPDATER-5).
type Source struct {
	Base   string
	Client *http.Client
	// Channel is the channel asked for, which the verified manifest must name;
	// empty is DefaultChannel.
	Channel string
	// Silence bounds the gap between bytes of a body; zero is MaxSilence.
	Silence time.Duration
}

// DefaultChannel is the channel read when none is named.
const DefaultChannel = "stable"

// channels are the release channels a dsh build reads (app-cli.md).
var channels = []string{DefaultChannel, "nightly"}

// Channels lists them, the default first: the choices of dsh update --channel.
func Channels() []string { return slices.Clone(channels) }

// CheckChannel refuses a channel that is not one of Channels, so the host's
// configured channel is held to the list the command's flag has; empty is
// DefaultChannel.
func CheckChannel(channel string) error {
	if channel == "" || slices.Contains(channels, channel) {
		return nil
	}
	return herr.Newf(ReasonNoSource, "no update source: channel %q is not one of %s", channel, strings.Join(channels, ", "))
}

// ChannelSource is channel's feed under root, the feed's root address: its files
// are at <root>/<channel>/. An empty channel is DefaultChannel.
func ChannelSource(root, channel string) Source {
	if channel == "" {
		channel = DefaultChannel
	}
	return Source{Base: strings.TrimSuffix(root, "/") + "/" + channel, Channel: channel}
}

// URL is the address of file in the feed.
func (s Source) URL(file string) (string, error) {
	base, err := url.Parse(strings.TrimRight(s.Base, "/") + "/")
	if err != nil || base.Host == "" || (base.Scheme != "https" && base.Scheme != "http") {
		return "", herr.Newf(ReasonNoSource, "update source %q is not an http(s) address", s.Base)
	}
	return base.JoinPath(file).String(), nil
}

// Origin is scheme://host of the feed: the address the updater names before it
// connects.
func (s Source) Origin() string {
	u, err := url.Parse(s.Base)
	if err != nil || u.Host == "" {
		return s.Base
	}
	return u.Scheme + "://" + u.Host
}

// Fetch reads file, refusing a body over limit bytes.
func (s Source) Fetch(ctx context.Context, file string, limit int64) ([]byte, error) {
	body, err := s.open(ctx, file)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	data, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil {
		return nil, herr.Newf(ReasonFetch, "reading %s: %v", file, err)
	}
	if int64(len(data)) > limit {
		return nil, herr.Newf(ReasonFetch, "%s is larger than %d bytes", file, limit)
	}
	return data, nil
}

// Download writes file to w, refusing a body over limit bytes, and returns its
// SHA-256 and length.
func (s Source) Download(ctx context.Context, file string, limit int64, w io.Writer) (string, int64, error) {
	body, err := s.open(ctx, file)
	if err != nil {
		return "", 0, err
	}
	defer body.Close()
	sum, n, err := Digest(io.TeeReader(io.LimitReader(body, limit+1), w))
	if err != nil {
		return "", n, herr.Newf(ReasonFetch, "reading %s: %v", file, err)
	}
	if n > limit {
		return "", n, herr.Newf(ReasonDigest, "%s is larger than the %d bytes the manifest names", file, limit)
	}
	return sum, n, nil
}

func (s Source) open(ctx context.Context, file string) (io.ReadCloser, error) {
	if s.Client == nil {
		return nil, herr.New(ReasonNoSource, "no update source: no client")
	}
	addr, err := s.URL(file)
	if err != nil {
		return nil, err
	}
	silence := s.Silence
	if silence <= 0 {
		silence = MaxSilence
	}
	rctx, cancel := context.WithCancelCause(ctx)
	req, err := http.NewRequestWithContext(rctx, http.MethodGet, addr, nil)
	if err != nil {
		cancel(nil)
		return nil, herr.Newf(ReasonFetch, "%s: %v", file, err)
	}
	req.Header.Set("User-Agent", "dsh")
	resp, err := s.Client.Do(req)
	if err != nil {
		cancel(nil)
		return nil, herr.Newf(ReasonFetch, "fetching %s from %s: %v", file, s.Origin(), err)
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		cancel(nil)
		return nil, herr.Newf(ReasonFetch, "fetching %s from %s: %s", file, s.Origin(), resp.Status)
	}
	stalled := herr.Newf(ReasonFetch, "%s from %s sent nothing for %v", file, s.Origin(), silence)
	b := &idleBody{body: resp.Body, ctx: rctx, cancel: cancel, silence: silence}
	b.timer = time.AfterFunc(silence, func() { cancel(stalled) })
	return b, nil
}

// idleBody ends its request when silence passes with no byte read: the header
// wait of the egress client does not cover a body that stops after its first
// bytes.
type idleBody struct {
	body    io.ReadCloser
	ctx     context.Context
	cancel  context.CancelCauseFunc
	silence time.Duration
	timer   *time.Timer
	once    sync.Once
}

func (b *idleBody) Read(p []byte) (int, error) {
	n, err := b.body.Read(p)
	if n > 0 {
		b.timer.Reset(b.silence)
	}
	if err != nil && err != io.EOF {
		if cause := context.Cause(b.ctx); cause != nil && b.ctx.Err() != nil {
			err = cause
		}
	}
	return n, err
}

func (b *idleBody) Close() error {
	b.once.Do(func() { b.timer.Stop(); b.cancel(nil) })
	return b.body.Close()
}

// Manifest fetches update.json and its signature and verifies them: the whole
// of what an automatic or a "check now" check sends (architecture.md F4). A
// release signed for another channel is refused: the signature says who
// published it, not that it was meant for this channel.
func (s Source) Manifest(ctx context.Context, v Verifier) (Manifest, error) {
	if v.Root.Empty() {
		return Manifest{}, herr.New(ReasonNoSource, "no update source: this build has no update key")
	}
	raw, err := s.Fetch(ctx, ManifestFile, MaxManifestBytes)
	if err != nil {
		return Manifest{}, err
	}
	sig, err := s.Fetch(ctx, ManifestSigFile, MaxSignatureBytes)
	if err != nil {
		return Manifest{}, err
	}
	m, err := v.Manifest(raw, sig)
	if err != nil {
		return Manifest{}, err
	}
	want := s.Channel
	if want == "" {
		want = DefaultChannel
	}
	if m.Channel != want {
		return Manifest{}, malformed(fmt.Sprintf("update.json is channel %q, not the %q asked for", m.Channel, want), nil)
	}
	return m, nil
}

// Archive fetches SHA256SUMS and its signature, then p's archive into a file in
// dir, and checks the archive against both the manifest and the checksums. It
// returns the archive's path; on any failure it removes the file.
func (s Source) Archive(ctx context.Context, v Verifier, p Platform, dir string) (string, error) {
	rawSums, err := s.Fetch(ctx, SumsFile, MaxSumsBytes)
	if err != nil {
		return "", err
	}
	sig, err := s.Fetch(ctx, SumsSigFile, MaxSignatureBytes)
	if err != nil {
		return "", err
	}
	sums, err := v.Sums(rawSums, sig)
	if err != nil {
		return "", err
	}
	if sums[p.File] == "" {
		return "", herr.Newf(ReasonDigest, "SHA256SUMS does not list %s", p.File)
	}
	f, err := os.CreateTemp(dir, ".dsh-update-*")
	if err != nil {
		return "", fmt.Errorf("update: %w", err)
	}
	sum, n, err := s.Download(ctx, p.File, p.Size, f)
	if cerr := f.Close(); err == nil && cerr != nil {
		err = cerr
	}
	if err == nil {
		err = CheckArchive(p, sums, sum, n)
	}
	if err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}
