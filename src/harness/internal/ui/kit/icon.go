package kit

import (
	"slices"

	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/assets"
)

// Icon is a symbol of the glyph sprite (ui/assets Glyphs, DH-D-UIKIT-9), named
// in upstream's glyph and weight form; the zero value draws none. It is drawn
// 16 by 16 CSS pixels (width and height on the <svg>, bounded without a
// stylesheet) and decorative, hidden from assistive technology: the control
// around it carries the name.
type Icon string

// The kit's icons, one per standard label of the kit namespace.
const (
	IconClose    Icon = "dsh-icon-close-regular"
	IconCopy     Icon = "dsh-icon-copy-regular"
	IconCopied   Icon = "dsh-icon-check-regular"
	IconMore     Icon = "dsh-icon-more-regular"
	IconShowMore Icon = "dsh-icon-chevron-down-regular"
)

var icons = []Icon{IconClose, IconCopy, IconCopied, IconMore, IconShowMore}

// Icons are the icons the kit references, in declaration order; the sprite test
// holds them equal to the glyph sprite's symbols.
func Icons() []Icon { return slices.Clone(icons) }

// Validate refuses an icon the kit does not declare.
func (i Icon) Validate() error {
	if i != "" && !slices.Contains(icons, i) {
		return invalid("icon", "%q is not a kit icon", string(i))
	}
	return nil
}

// Href is the address the icon's <use> draws from.
func (i Icon) Href() string { return assets.Symbol(assets.Glyphs, string(i)) }
