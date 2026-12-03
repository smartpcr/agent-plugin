package core

import (
	"archive/zip"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"

	"golang.org/x/image/font/sfnt"

	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office"
)

// The font report's own bounds: it reads at most this many font files of at
// most this size, at most this many bytes of each document part, and names at
// most this many families.
const (
	maxFontFiles      = 10_000
	maxFontFileBytes  = 64 * mib
	maxFontPartBytes  = 16 * mib
	maxReportedFamily = 256
)

// fontRule says which attributes of which element name a font family in the
// parts whose names match glob. themeAttrs name theme slots (minorHAnsi) that
// the document's theme resolves to a family.
type fontRule struct {
	glob, element string
	attrs         []string
	themeAttrs    []string
}

var docxParts = []string{"word/document.xml", "word/styles.xml", "word/header*.xml", "word/footer*.xml",
	"word/footnotes.xml", "word/endnotes.xml", "word/numbering.xml"}

func docxRules() []fontRule {
	rules := []fontRule{{glob: "word/fontTable.xml", element: "font", attrs: []string{"name"}}}
	for _, g := range docxParts {
		rules = append(rules, fontRule{glob: g, element: "rFonts", attrs: []string{"ascii", "hAnsi", "eastAsia", "cs"},
			themeAttrs: []string{"asciiTheme", "hAnsiTheme", "eastAsiaTheme", "cstheme"}})
	}
	return rules
}

func latin(glob string) fontRule {
	return fontRule{glob: glob, element: "latin", attrs: []string{"typeface"}}
}

// fontRules are the parts and attributes that name the font families a
// document requests, per format family (DH-ADR-LIBREOFFICEKIT-2). Binary
// formats have none, so they report an empty list.
var fontRules = map[office.Format][]fontRule{
	office.FormatDOCX: docxRules(),
	office.FormatXLSX: {{glob: "xl/styles.xml", element: "name", attrs: []string{"val"}}},
	office.FormatPPTX: {latin("ppt/theme/*.xml"), latin("ppt/slides/*.xml"), latin("ppt/slideMasters/*.xml"), latin("ppt/slideLayouts/*.xml")},
	office.FormatODT:  odfFontRules, office.FormatODS: odfFontRules, office.FormatODP: odfFontRules,
}

var odfFontRules = []fontRule{
	{glob: "styles.xml", element: "font-face", attrs: []string{"font-family"}},
	{glob: "content.xml", element: "font-face", attrs: []string{"font-family"}},
}

// themeScript maps the script half of a theme slot to the theme element that
// names its family.
var themeScript = map[string]string{"Ascii": "latin", "HAnsi": "latin", "EastAsia": "ea", "Bidi": "cs"}

// errTooManyFamilies stops a scan that has named maxReportedFamily families.
var errTooManyFamilies = errors.New("more font families than the report names")

// requestedFonts returns the font families the document at in names, in first
// appearance order, without case-insensitive duplicates. The archive's limits
// were checked before this reads it. A non-nil error says the list is
// incomplete and why: a part could not be read or decoded, was over the part
// limit, or the document names more families than the report holds.
func requestedFonts(in string, f office.Format) ([]string, error) {
	rules := fontRules[f]
	if len(rules) == 0 {
		return nil, nil
	}
	zr, err := zip.OpenReader(in)
	if err != nil {
		return nil, fmt.Errorf("reading the document's fonts: %w", err)
	}
	defer zr.Close()
	var out []string
	var errs []error
	seen := map[string]bool{}
	add := func(name string) error {
		name = strings.Trim(strings.TrimSpace(name), `'"`)
		// A PPTX theme reference (+mj-lt) names no family.
		if name == "" || strings.HasPrefix(name, "+") {
			return nil
		}
		if k := strings.ToLower(name); !seen[k] {
			if len(out) >= maxReportedFamily {
				return errTooManyFamilies
			}
			seen[k] = true
			out = append(out, name)
		}
		return nil
	}
	slots := map[string]bool{}
	for _, zf := range zr.File {
		for _, r := range rules {
			if ok, _ := path.Match(r.glob, zf.Name); !ok {
				continue
			}
			err := walkPart(zf, func(se xml.StartElement) error {
				if se.Name.Local != r.element {
					return nil
				}
				for _, a := range se.Attr {
					if slices.Contains(r.themeAttrs, a.Name.Local) {
						slots[a.Value] = true
					} else if slices.Contains(r.attrs, a.Name.Local) {
						if err := add(a.Value); err != nil {
							return err
						}
					}
				}
				return nil
			})
			if errors.Is(err, errTooManyFamilies) {
				return out, errors.Join(append(errs, err)...)
			}
			if err != nil {
				errs = append(errs, err)
			}
		}
	}
	if len(slots) > 0 {
		if err := themeFonts(zr, slots, add); err != nil {
			errs = append(errs, err)
		}
	}
	return out, errors.Join(errs...)
}

// themeFonts adds the families word/theme names for the slots the document
// uses: minorHAnsi is the latin typeface of the theme's minorFont.
func themeFonts(zr *zip.ReadCloser, slots map[string]bool, add func(string) error) error {
	var errs []error
	for _, zf := range zr.File {
		if ok, _ := path.Match("word/theme/*.xml", zf.Name); !ok {
			continue
		}
		var scheme string // "major" or "minor" inside a:majorFont / a:minorFont
		err := walkPart(zf, func(se xml.StartElement) error {
			switch se.Name.Local {
			case "": // the end of a majorFont or minorFont
				scheme = ""
				return nil
			case "majorFont", "minorFont":
				scheme = strings.TrimSuffix(se.Name.Local, "Font")
				return nil
			case "font": // a per-script override names a script, not a slot
				return nil
			}
			if scheme == "" {
				return nil
			}
			for script, el := range themeScript {
				if el == se.Name.Local && slots[scheme+script] {
					for _, a := range se.Attr {
						if a.Name.Local == "typeface" {
							if err := add(a.Value); err != nil {
								return err
							}
						}
					}
					break
				}
			}
			return nil
		}, "majorFont", "minorFont")
		if err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// walkPart calls visit with every start element of zf, up to maxFontPartBytes
// of it; the end of an element named in scopes is reported as a start element
// with no name, so a caller can leave that scope. The part's normal end is nil;
// a part that cannot be opened or decoded, or that is over the limit, is an
// error naming it.
func walkPart(zf *zip.File, visit func(xml.StartElement) error, scopes ...string) error {
	if zf.UncompressedSize64 > maxFontPartBytes {
		return fmt.Errorf("%s: %d bytes is over the %d-byte font-report part limit", zf.Name, zf.UncompressedSize64, maxFontPartBytes)
	}
	rc, err := zf.Open()
	if err != nil {
		return fmt.Errorf("%s: %w", zf.Name, err)
	}
	defer rc.Close()
	lr := &io.LimitedReader{R: rc, N: maxFontPartBytes + 1}
	d := xml.NewDecoder(lr)
	for {
		tok, err := d.Token()
		if lr.N <= 0 {
			return fmt.Errorf("%s: over the %d-byte font-report part limit", zf.Name, maxFontPartBytes)
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("%s: %w", zf.Name, err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if err := visit(t); err != nil {
				return err
			}
		case xml.EndElement:
			if slices.Contains(scopes, t.Name.Local) {
				if err := visit(xml.StartElement{}); err != nil {
					return err
				}
			}
		}
	}
}

// fonts is the set of installed font families, read once from the configured
// directories with sfnt. err says the set is incomplete and why: a directory or
// font file could not be read, a file was over the size limit, or there were
// more font files than the scan reads.
type fonts struct {
	dirs     []string
	once     sync.Once
	families map[string]bool
	err      error
}

// missing returns the families of requested that no installed font supplies,
// and why the installed set is incomplete, if it is.
func (fo *fonts) missing(requested []string) ([]string, error) {
	if len(requested) == 0 {
		return []string{}, nil
	}
	fo.once.Do(fo.scan)
	out := []string{}
	for _, name := range requested {
		if !fo.families[strings.ToLower(name)] {
			out = append(out, name)
		}
	}
	return out, fo.err
}

// maxFontErrors bounds the reasons a scan keeps.
const maxFontErrors = 8

func (fo *fonts) scan() {
	fo.families = map[string]bool{}
	files := 0
	var errs []error
	note := func(err error) {
		if len(errs) < maxFontErrors {
			errs = append(errs, err)
		}
	}
	errStop := fmt.Errorf("more than %d font files; the rest were not read", maxFontFiles)
	defer func() { fo.err = errors.Join(errs...) }()
	for _, dir := range fo.dirs {
		err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
			if err != nil {
				// An absent font directory is not a gap in the set.
				if !(p == dir && errors.Is(err, fs.ErrNotExist)) {
					note(err)
				}
				return nil
			}
			if d.IsDir() {
				return nil
			}
			switch strings.ToLower(filepath.Ext(p)) {
			case ".ttf", ".otf", ".ttc", ".otc":
			default:
				return nil
			}
			if files++; files > maxFontFiles {
				return errStop
			}
			if err := fo.read(p, d); err != nil {
				note(fmt.Errorf("%s: %w", p, err))
			}
			return nil
		})
		if errors.Is(err, errStop) {
			note(errStop)
			return
		}
	}
}

// read adds the family and typographic family names of every face in the font
// file p.
func (fo *fonts) read(p string, d os.DirEntry) error {
	info, err := d.Info()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return nil
	}
	if info.Size() > maxFontFileBytes {
		return fmt.Errorf("%d bytes is over the %d-byte font file limit", info.Size(), maxFontFileBytes)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	c, err := sfnt.ParseCollection(b)
	if err != nil {
		return err
	}
	var buf sfnt.Buffer
	for i := range c.NumFonts() {
		f, err := c.Font(i)
		if err != nil {
			return err
		}
		for _, id := range []sfnt.NameID{sfnt.NameIDFamily, sfnt.NameIDTypographicFamily} {
			if name, err := f.Name(&buf, id); err == nil && name != "" {
				fo.families[strings.ToLower(name)] = true
			}
		}
	}
	return nil
}

// defaultFontDirs are the platform's system and per-user font directories.
func defaultFontDirs() []string {
	home, _ := os.UserHomeDir()
	var dirs []string
	switch runtime.GOOS {
	case "windows":
		if w := os.Getenv("WINDIR"); w != "" {
			dirs = append(dirs, filepath.Join(w, "Fonts"))
		}
		if l := os.Getenv("LOCALAPPDATA"); l != "" {
			dirs = append(dirs, filepath.Join(l, "Microsoft", "Windows", "Fonts"))
		}
	case "darwin":
		dirs = append(dirs, "/System/Library/Fonts", "/Library/Fonts")
		if home != "" {
			dirs = append(dirs, filepath.Join(home, "Library", "Fonts"))
		}
	default:
		dirs = append(dirs, "/usr/share/fonts", "/usr/local/share/fonts")
		if home != "" {
			dirs = append(dirs, filepath.Join(home, ".local", "share", "fonts"), filepath.Join(home, ".fonts"))
		}
	}
	return dirs
}
