package corpus

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/jpeg"
	"image/png"
)

// The image corpus of the attachment admission tests (DH-D-STORAGE-4): hostile
// and oversized inputs built deterministically, so every run admits the same
// bytes.

// BombPNG is a decompression bomb's header: a whole 1x1 greyscale PNG whose
// IHDR is rewritten, with a valid checksum, to claim w x h pixels. It is 70-odd
// bytes on disk; decoding what it claims would allocate w*h pixels.
func BombPNG(w, h uint32) []byte {
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewGray(image.Rect(0, 0, 1, 1))); err != nil {
		panic(err)
	}
	data := b.Bytes()
	// 8-byte signature, then IHDR: length (4), type (4), width (4), height (4), ...
	binary.BigEndian.PutUint32(data[16:], w)
	binary.BigEndian.PutUint32(data[20:], h)
	binary.BigEndian.PutUint32(data[29:], crc32.ChecksumIEEE(data[12:29]))
	return data
}

// PhotoJPEG is an opaque w x h JPEG at quality 90: a smooth three-channel
// gradient standing in for a camera photo.
func PhotoJPEG(w, h int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		row := img.Pix[y*img.Stride:]
		for x := range w {
			p := row[x*4 : x*4+4]
			p[0] = uint8(x * 255 / w)
			p[1] = uint8(y * 255 / h)
			p[2] = uint8((x + y) * 255 / (w + h))
			p[3] = 0xff
		}
	}
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: 90}); err != nil {
		panic(err)
	}
	return b.Bytes()
}
