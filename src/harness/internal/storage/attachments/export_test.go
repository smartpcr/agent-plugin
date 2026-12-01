package attachments

import (
	"image"
	"testing"
)

// SetSyncDir replaces the directory sync for one test.
func SetSyncDir(t testing.TB, f func(string) error) {
	old := syncDir
	syncDir = f
	t.Cleanup(func() { syncDir = old })
}

// SetBeforePublish replaces the hook run between staging and publishing a
// request image, for one test.
func SetBeforePublish(t testing.TB, f func(tmp string) error) {
	old := beforePublish
	beforePublish = f
	t.Cleanup(func() { beforePublish = old })
}

// SetDecodeFull replaces the full image decode for one test.
func SetDecodeFull(t testing.TB, f func(typ string, data []byte) (image.Image, error)) {
	old := decodeFull
	decodeFull = f
	t.Cleanup(func() { decodeFull = old })
}

// DecodeFull is the production full decode.
var DecodeFull = decodeFull

// SetDecodePixels replaces the process-wide decode gate with one of n pixels,
// for one test.
func SetDecodePixels(t testing.TB, n int64) {
	old := decodeGate
	decodeGate = newPixelGate(n)
	t.Cleanup(func() { decodeGate = old })
}
