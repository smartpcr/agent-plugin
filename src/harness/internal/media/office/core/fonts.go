package core

import (
	"archive/zip"
	"encoding/xml"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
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

// fontRule says which attribute of which element names a font family in the
// parts whose names match glob.
type fontRule struct {
	glob, element, attr string
}

// fontRules are the parts and attributes that name the font families a
// document requests, per format family (DH-ADR-LIBREOFFICEKIT-2). Binary
// formats have none, so they report an empty list.
var fontRules = map[office.Format][]fontRule{
	office.FormatDOCX: {{"word/fontTable.xml", "font", "name"}},
	office.FormatXLSX: {{"xl/styles.xml", "name", "val"}},
	office.FormatPPTX: {
		{"ppt/theme/*.xml", "latin", "typeface"}, {"ppt/slides/*.xml", "latin", "typeface"},
		{"ppt/slideMasters/*.xml", "latin", "typeface"}, {"ppt/slideLayouts/*.xml", "latin", "typeface"},
	},
	office.FormatODT: odfFontRules, office.FormatODS: odfFontRules, office.FormatODP: odfFontRules,
}

var odfFontRules = []fontRule{{"styles.xml", "font-face", "font-family"}, {"content.xml", "font-face", "font-family"}}

// requestedFonts returns the font families the document at in names, in first
// appearance order, without case-insensitive duplicates. The archive's limits
// were checked before this reads it.
func requestedFonts(in string, f office.Format) []string {
	rules := fontRules[f]
	if len(rules) == 0 {
		return nil
	}
	zr, err := zip.OpenReader(in)
	if err != nil {
		return nil
	}
	defer zr.Close()
	var out []string
	seen := map[string]bool{}
	for _, zf := range zr.File {
		for _, r := range rules {
			if ok, _ := path.Match(r.glob, zf.Name); ok {
				fontNames(zf, r, func(name string) bool {
					if k := strings.ToLower(name); !seen[k] {
						seen[k] = true
						out = append(out, name)
					}
					return len(out) < maxReportedFamily
				})
			}
		}
		if len(out) >= maxReportedFamily {
			break
		}
	}
	return out
}

// fontNames calls add with each family part zf names under rule r until add
// returns false. A theme reference (+mj-lt) names no family.
func fontNames(zf *zip.File, r fontRule, add func(string) bool) {
	rc, err := zf.Open()
	if err != nil {
		return
	}
	defer rc.Close()
	d := xml.NewDecoder(io.LimitReader(rc, maxFontPartBytes))
	for {
		tok, err := d.Token()
		if err != nil {
			return
		}
		se, ok := tok.(xml.StartElement)
		if !ok || se.Name.Local != r.element {
			continue
		}
		for _, a := range se.Attr {
			if a.Name.Local != r.attr {
				continue
			}
			name := strings.Trim(strings.TrimSpace(a.Value), `'"`)
			if name == "" || strings.HasPrefix(name, "+") {
				continue
			}
			if !add(name) {
				return
			}
		}
	}
}

// fonts is the set of installed font families, read once from the configured
// directories with sfnt.
type fonts struct {
	dirs     []string
	once     sync.Once
	families map[string]bool
}

// missing returns the families of requested that no installed font supplies.
func (fo *fonts) missing(requested []string) []string {
	if len(requested) == 0 {
		return []string{}
	}
	fo.once.Do(fo.scan)
	out := []string{}
	for _, name := range requested {
		if !fo.families[strings.ToLower(name)] {
			out = append(out, name)
		}
	}
	return out
}

func (fo *fonts) scan() {
	fo.families = map[string]bool{}
	files := 0
	errStop := errors.New("enough font files")
	for _, dir := range fo.dirs {
		err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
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
			fo.read(p, d)
			return nil
		})
		if errors.Is(err, errStop) {
			return
		}
	}
}

// read adds the family and typographic family names of every face in the font
// file p.
func (fo *fonts) read(p string, d os.DirEntry) {
	info, err := d.Info()
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxFontFileBytes {
		return
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return
	}
	c, err := sfnt.ParseCollection(b)
	if err != nil {
		return
	}
	var buf sfnt.Buffer
	for i := range c.NumFonts() {
		f, err := c.Font(i)
		if err != nil {
			continue
		}
		for _, id := range []sfnt.NameID{sfnt.NameIDFamily, sfnt.NameIDTypographicFamily} {
			if name, err := f.Name(&buf, id); err == nil && name != "" {
				fo.families[strings.ToLower(name)] = true
			}
		}
	}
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
