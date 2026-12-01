package archtest

import (
	"fmt"
	"go/ast"
	"go/token"
	"io/fs"
	"path"
	"slices"
	"strconv"
)

// ImageOwner is the directory, relative to the harness module root, below which
// non-test code may decode an image (DH-D-STORAGE-4): attachments admission is
// the only decoder of untrusted images, so every image is bounded in bytes,
// pixels and sides before a decoder sees it.
const ImageOwner = "internal/storage/attachments"

// imageDecoders are the image packages and the functions of each that decode.
var imageDecoders = map[string][]string{
	"image":                    {"Decode", "DecodeConfig"},
	"image/png":                {"Decode", "DecodeConfig"},
	"image/jpeg":               {"Decode", "DecodeConfig"},
	"image/gif":                {"Decode", "DecodeAll", "DecodeConfig"},
	"golang.org/x/image/webp":  {"Decode", "DecodeConfig"},
	"golang.org/x/image/bmp":   {"Decode", "DecodeConfig"},
	"golang.org/x/image/tiff":  {"Decode", "DecodeConfig"},
	"golang.org/x/image/vp8":   {"NewDecoder"},
	"golang.org/x/image/vp8l":  {"Decode", "DecodeConfig"},
	"golang.org/x/image/ccitt": {"NewReader", "DecodeIntoGray"},
}

// imageFormats are the packages whose import registers a decoder with image.Decode.
var imageFormats = []string{"image/png", "image/jpeg", "image/gif", "golang.org/x/image/webp", "golang.org/x/image/bmp", "golang.org/x/image/tiff"}

// ImageDecoders is the sole-decoder rule of DH-D-STORAGE-4: it parses every
// non-test Go file of fsys (the harness module tree) outside ImageOwner,
// TestkitDir and testdata directories, and names each image decode -- a call or
// reference to a decoding function of an image package (image.Decode,
// png.DecodeConfig, gif.DecodeAll, webp.Decode, ...), a blank import of a format
// package (which registers a decoder), or a dot import of one.
func ImageDecoders(fsys fs.FS) ([]string, error) {
	var found []string
	err := eachSource(fsys, []string{ImageOwner, TestkitDir}, func(fset *token.FileSet, _ string, f *ast.File) {
		found = append(found, imageDecodersIn(fset, f)...)
	})
	if err != nil {
		return nil, err
	}
	slices.Sort(found)
	return found, nil
}

func imageDecodersIn(fset *token.FileSet, f *ast.File) []string {
	var found []string
	local := map[string]string{} // local name -> import path
	for _, imp := range f.Imports {
		p, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		if _, ok := imageDecoders[p]; !ok {
			continue
		}
		name := path.Base(p)
		if imp.Name != nil {
			name = imp.Name.Name
		}
		switch name {
		case "_":
			if slices.Contains(imageFormats, p) {
				found = append(found, fmt.Sprintf("%s: a blank import of %s registers an image decoder outside %s", fset.Position(imp.Pos()), p, ImageOwner))
			}
		case ".":
			found = append(found, fmt.Sprintf("%s: dot import of %s hides its decoders from the image check", fset.Position(imp.Pos()), p))
		default:
			local[name] = p
		}
	}
	if len(local) == 0 {
		return found
	}
	ast.Inspect(f, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		id, ok := sel.X.(*ast.Ident)
		if !ok {
			return true
		}
		if p, ok := local[id.Name]; ok && slices.Contains(imageDecoders[p], sel.Sel.Name) {
			found = append(found, fmt.Sprintf("%s: %s.%s decodes an image outside %s", fset.Position(sel.Pos()), p, sel.Sel.Name, ImageOwner))
		}
		return true
	})
	return found
}
