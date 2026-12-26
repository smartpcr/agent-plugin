// Package speech is the contract of the experimental speech capability
// (DH-D-XCUA-4, C206; docs/harness/areas/x-cua-browser-voice.md §6.1): a
// registry of transcription providers by exact id, a transcription call that
// resolves exactly one provider and never falls back to another, and the
// selection of the default provider. The core (speech/core) implements Service;
// a provider (speech/command, speech/remote) registers itself as an effect of
// its own fiber. Nothing here keeps a recording or a transcript: a recording
// lives in memory for one call and the text is returned to the caller.
package speech

import (
	"context"
	"slices"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// The reasons a speech call fails with.
const (
	// ReasonUnavailable is a provider that cannot run (its program is missing)
	// or no provider to call.
	ReasonUnavailable herr.Reason = "speech/unavailable"
	// ReasonUnknownProvider names no registered provider; a duplicate id at
	// registration fails with it too.
	ReasonUnknownProvider herr.Reason = "speech/unknown-provider"
	// ReasonUnsupportedLanguage is a language the provider does not list.
	ReasonUnsupportedLanguage herr.Reason = "speech/unsupported-language"
	// ReasonInvalidAudio is a body that is not a canonical recording or is
	// longer than allowed.
	ReasonInvalidAudio herr.Reason = "speech/invalid-audio"
	// ReasonTooLarge is a body over the byte limit.
	ReasonTooLarge herr.Reason = "speech/too-large"
	// ReasonBusy is a provider whose queue is full.
	ReasonBusy herr.Reason = "speech/busy"
	// ReasonTimeout is a recognition that ran past its deadline.
	ReasonTimeout herr.Reason = "speech/timeout"
	// ReasonFailed is a recognition that ran and failed.
	ReasonFailed herr.Reason = "speech/failed"
	// ReasonSharingOff is a cloud provider asked to send while the sharing gate
	// does not permit speech audio, and nothing was sent; or the gate withdrew its
	// permit while the request ran, and the endpoint may have part of the audio.
	ReasonSharingOff herr.Reason = "speech/sharing-off"
)

// Reasons lists every reason above, for declaration tests and documentation.
var Reasons = []herr.Reason{
	ReasonUnavailable, ReasonUnknownProvider, ReasonUnsupportedLanguage,
	ReasonInvalidAudio, ReasonTooLarge, ReasonBusy, ReasonTimeout, ReasonFailed,
	ReasonSharingOff,
}

// AutoLanguage asks the provider to detect the language.
const AutoLanguage = "auto"

// Location says where a provider's recognition runs.
type Location string

// The locations.
const (
	// HostLocal recognises on this machine: the recording never leaves it.
	HostLocal Location = "host-local"
	// Cloud sends the recording to a remote endpoint: the provider is a sender
	// and needs a speech-audio permit from the sharing gate.
	Cloud Location = "cloud"
)

// Info describes a provider; it does not change while the provider is mounted.
type Info struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Location  Location `json:"location"`
	Languages []string `json:"languages"`
	// Endpoint is the cloud provider's origin, for the settings fragment; empty
	// for a host-local one.
	Endpoint string `json:"endpoint,omitempty"`
}

// Supports reports whether the provider lists language.
func (i Info) Supports(language string) bool { return slices.Contains(i.Languages, language) }

// State is whether a provider can transcribe now.
type State string

// The states.
const (
	StateReady       State = "ready"
	StateUnavailable State = "unavailable"
)

// Status is a provider's current state with a reason a person can read.
type Status struct {
	State  State  `json:"state"`
	Reason string `json:"reason,omitempty"`
	// Confinement is how the provider's child runs (command provider), for the
	// settings fragment; empty for others.
	Confinement string `json:"confinement,omitempty"`
}

// Transcript is one recognition's result.
type Transcript struct {
	Text               string  `json:"text"`
	AudioSeconds       float64 `json:"audioSeconds"`
	RecognitionSeconds float64 `json:"recognitionSeconds"`
}

// Provider is one transcription backend.
type Provider interface {
	Info() Info
	Status() Status
	// Transcribe recognises a canonical recording the core has validated, in
	// language (one Info.Languages lists). It keeps neither the bytes nor the text.
	Transcribe(ctx context.Context, wav []byte, language string) (Transcript, error)
}

// Request is one transcription: the provider id (empty is the selected
// default), the language (empty is the configured one) and the recording.
type Request struct {
	Provider string
	Language string
	WAV      []byte
}

// Entry is one provider as the catalogue lists it.
type Entry struct {
	Info     Info   `json:"info"`
	Status   Status `json:"status"`
	Selected bool   `json:"selected"`
}

// Catalog is every registered provider, sorted by id, and the selected one.
type Catalog struct {
	Selected  string  `json:"selected,omitempty"`
	Providers []Entry `json:"providers"`
}

// Usable reports whether the selected provider is registered and ready.
func (c Catalog) Usable() bool {
	for _, e := range c.Providers {
		if e.Selected {
			return e.Status.State == StateReady
		}
	}
	return false
}

// Service is the speech registry the core provides under Key.
type Service interface {
	// Register adds p under its exact id; a duplicate id fails with
	// ReasonUnknownProvider and changes nothing. The returned function removes
	// it, and is what the provider's fiber disposes.
	Register(p Provider) (unregister func(), err error)
	// Catalog is the current list.
	Catalog() Catalog
	// Transcribe validates the request and calls exactly one provider.
	Transcribe(ctx context.Context, r Request) (Transcript, error)
	// Select makes id the default provider; an unknown id fails with
	// ReasonUnknownProvider, one that does not list the default language with
	// ReasonUnsupportedLanguage, and "" clears the selection.
	Select(id string) error
}

// Key is the service the core provides.
var Key = cordis.NewServiceKey[Service]("x.speech")

// StatusChanged carries the whole catalogue after a provider is registered,
// removed or selected. Changes made while one is told are told together, so the
// last catalogue told is the current one.
var StatusChanged = cordis.NewEvent[Catalog]("speech.StatusChanged")
