package core_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech/wave"
)

type fake struct {
	info  speech.Info
	err   error
	calls int
	langs []string
	// status, when set, is what Status reports instead of ready.
	status *speech.Status
}

func (f *fake) Info() speech.Info { return f.info }
func (f *fake) Status() speech.Status {
	if f.status != nil {
		return *f.status
	}
	return speech.Status{State: speech.StateReady}
}
func (f *fake) Transcribe(_ context.Context, _ []byte, lang string) (speech.Transcript, error) {
	f.calls++
	f.langs = append(f.langs, lang)
	if f.err != nil {
		return speech.Transcript{}, f.err
	}
	return speech.Transcript{Text: "hello from " + f.info.ID}, nil
}

func local() *fake {
	return &fake{info: speech.Info{ID: "local", Location: speech.HostLocal, Languages: []string{"auto", "en"}}}
}

func cloud() *fake {
	return &fake{info: speech.Info{ID: "remote", Location: speech.Cloud, Languages: []string{"auto", "en", "zh"}}}
}

func newRegistry(t *testing.T, cfg core.Config, ps ...speech.Provider) (*core.Registry, *[]speech.Catalog) {
	t.Helper()
	var seen []speech.Catalog
	r, err := core.New(cfg, func(c speech.Catalog) { seen = append(seen, c) })
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range ps {
		if _, err := r.Register(p); err != nil {
			t.Fatal(err)
		}
	}
	return r, &seen
}

func TestRegisterSelectCatalog(t *testing.T) {
	l, c := local(), cloud()
	r, seen := newRegistry(t, core.Config{DefaultProvider: "local"}, l)
	if _, err := r.Register(local()); !herr.Has(err, speech.ReasonUnknownProvider) {
		t.Fatalf("duplicate id: %v", err)
	}
	unregister, err := r.Register(c)
	if err != nil {
		t.Fatal(err)
	}
	cat := r.Catalog()
	if cat.Selected != "local" || len(cat.Providers) != 2 || cat.Providers[0].Info.ID != "local" || !cat.Providers[0].Selected || cat.Providers[1].Selected || !cat.Usable() {
		t.Fatalf("catalog: %+v", cat)
	}
	if err := r.Select("nope"); !herr.Has(err, speech.ReasonUnknownProvider) {
		t.Fatalf("select unknown: %v", err)
	}
	if err := r.Select("remote"); err != nil || r.Catalog().Selected != "remote" {
		t.Fatalf("select remote: %v", err)
	}
	unregister()
	unregister()
	if cat := r.Catalog(); len(cat.Providers) != 1 || cat.Usable() {
		t.Fatalf("after unregister: %+v", cat)
	}
	// two registrations, a selection and one removal were announced
	if len(*seen) != 4 {
		t.Fatalf("announced %d catalogues, want 4", len(*seen))
	}
}

// A change made while another one is being told is told after it, so the last
// catalogue told is the current one.
func TestTheLastCatalogueToldIsCurrent(t *testing.T) {
	var r *core.Registry
	var told []string
	r, err := core.New(core.Config{}, func(c speech.Catalog) {
		if c.Selected == "local" {
			if err := r.Select("remote"); err != nil {
				t.Error(err)
			}
		}
		told = append(told, c.Selected)
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []speech.Provider{local(), cloud()} {
		if _, err := r.Register(p); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.Select("local"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"", "", "local", "remote"}; !slices.Equal(told, want) {
		t.Fatalf("told %q, want %q", told, want)
	}
}

// A provider that lists no auto is selectable only with a language it lists:
// every accepted selection transcribes a request naming no language, and a
// refused one changes nothing.
func TestSelectionNeedsALanguageTheProviderLists(t *testing.T) {
	explicit := &fake{info: speech.Info{ID: "explicit", Location: speech.HostLocal, Languages: []string{"en", "zh"}}}
	r, _ := newRegistry(t, core.Config{DefaultProvider: "local"}, local(), explicit)
	for _, lang := range []string{"", speech.AutoLanguage, "fr"} {
		if err := r.Check("explicit", lang); !herr.Has(err, speech.ReasonUnsupportedLanguage) {
			t.Errorf("check %q: %v", lang, err)
		}
		if err := r.Configure("explicit", lang); !herr.Has(err, speech.ReasonUnsupportedLanguage) {
			t.Errorf("configure %q: %v", lang, err)
		}
	}
	if err := r.Select("explicit"); !herr.Has(err, speech.ReasonUnsupportedLanguage) {
		t.Errorf("select while the default language is auto: %v", err)
	}
	if r.Catalog().Selected != "local" || r.Language() != speech.AutoLanguage {
		t.Fatalf("a refused selection left %q %q", r.Catalog().Selected, r.Language())
	}
	if err := r.Configure("explicit", "zh"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Transcribe(t.Context(), speech.Request{WAV: wave.Silence(time.Second)}); err != nil || explicit.langs[0] != "zh" {
		t.Fatalf("after an accepted selection: %v, languages %v", err, explicit.langs)
	}
}

// A selection changed while requests run is taken whole: a request that names
// neither never pairs the old provider with the new language, which two providers
// listing no language in common would refuse.
func TestTranscribeReadsTheSelectionWhole(t *testing.T) {
	en := &fake{info: speech.Info{ID: "english", Location: speech.HostLocal, Languages: []string{"en"}}}
	zh := &fake{info: speech.Info{ID: "chinese", Location: speech.HostLocal, Languages: []string{"zh"}}}
	r, _ := newRegistry(t, core.Config{}, en, zh)
	if err := r.Configure("english", "en"); err != nil {
		t.Fatal(err)
	}
	stop, done := make(chan struct{}), make(chan error, 1)
	release := sync.OnceFunc(func() { close(stop) })
	t.Cleanup(release)
	go func() {
		for {
			select {
			case <-stop:
				done <- nil
				return
			default:
			}
			if err := errors.Join(r.Configure("chinese", "zh"), r.Configure("english", "en")); err != nil {
				done <- err
				return
			}
			if !r.Update(core.Config{DefaultProvider: "chinese", Language: "zh"}) {
				done <- errors.New("the live update was not taken")
				return
			}
		}
	}()
	clip := wave.Silence(10 * time.Millisecond)
	for range 100_000 {
		if _, err := r.Transcribe(t.Context(), speech.Request{WAV: clip}); err != nil {
			t.Errorf("a request during a change of selection: %v", err)
			break
		}
	}
	release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestTranscribeResolvesExactlyOneProvider(t *testing.T) {
	l, c := local(), cloud()
	r, _ := newRegistry(t, core.Config{DefaultProvider: "local"}, l, c)
	clip := wave.Silence(time.Second)
	got, err := r.Transcribe(t.Context(), speech.Request{WAV: clip})
	if err != nil || got.Text != "hello from local" || got.AudioSeconds != 1 || l.langs[0] != "auto" {
		t.Fatalf("default provider: %+v, %v, %v", got, err, l.langs)
	}
	if _, err := r.Transcribe(t.Context(), speech.Request{Provider: "nope", WAV: clip}); !herr.Has(err, speech.ReasonUnknownProvider) {
		t.Fatalf("unknown provider: %v", err)
	}
	if _, err := r.Transcribe(t.Context(), speech.Request{Language: "zh", WAV: clip}); !herr.Has(err, speech.ReasonUnsupportedLanguage) {
		t.Fatalf("unsupported language: %v", err)
	}
	l.err = errors.New("the recogniser crashed")
	if _, err := r.Transcribe(t.Context(), speech.Request{WAV: clip}); !herr.Has(err, speech.ReasonFailed) {
		t.Fatalf("failing local provider: %v", err)
	}
	l.err = herr.New(speech.ReasonBusy, "queue full")
	if _, err := r.Transcribe(t.Context(), speech.Request{WAV: clip}); !herr.Has(err, speech.ReasonBusy) || herr.Has(err, speech.ReasonFailed) {
		t.Fatalf("a provider's own reason is kept: %v", err)
	}
	l.err = context.DeadlineExceeded
	if _, err := r.Transcribe(t.Context(), speech.Request{WAV: clip}); !herr.Has(err, speech.ReasonTimeout) {
		t.Fatalf("deadline: %v", err)
	}
	if c.calls != 0 {
		t.Fatalf("the cloud provider received %d recordings meant for the local one", c.calls)
	}
	if err := r.Select(""); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Transcribe(t.Context(), speech.Request{WAV: clip}); !herr.Has(err, speech.ReasonUnavailable) {
		t.Fatalf("no selection: %v", err)
	}
}

func TestTranscribeRefusesBeforeAnyProvider(t *testing.T) {
	l := local()
	r, _ := newRegistry(t, core.Config{DefaultProvider: "local", MaxAudioBytes: 64 << 10, MaxDurationSeconds: 1}, l)
	for name, tc := range map[string]struct {
		wav    []byte
		reason herr.Reason
	}{
		"oversized":  {wave.Silence(3 * time.Second), speech.ReasonTooLarge},
		"too long":   {wave.Silence(1500 * time.Millisecond), speech.ReasonInvalidAudio},
		"not a wave": {[]byte("hello, this is not audio at all, just some text"), speech.ReasonInvalidAudio},
		"empty":      {nil, speech.ReasonInvalidAudio},
	} {
		if _, err := r.Transcribe(t.Context(), speech.Request{WAV: tc.wav}); !herr.Has(err, tc.reason) {
			t.Errorf("%s: %v, want %s", name, err, tc.reason)
		}
	}
	if l.calls != 0 {
		t.Fatalf("the provider was called %d times", l.calls)
	}
}

func TestConfigDefaults(t *testing.T) {
	c, err := core.Config{}.WithDefaults()
	if err != nil || c.Language != "auto" || c.MaxAudioBytes != 4<<20 || c.MaxDurationSeconds != 120 {
		t.Fatalf("%+v, %v", c, err)
	}
	if _, err := (core.Config{MaxAudioBytes: -1}).WithDefaults(); err == nil {
		t.Fatal("a negative limit was accepted")
	}
}
