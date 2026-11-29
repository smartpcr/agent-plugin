package assets

import (
	"slices"
	"strings"
	"testing"
)

// A sprite is plain shapes in id'd symbols; anything that runs, styles, reaches
// out or repeats an id is refused (DH-D-UIKIT-9).
//
//dsh:test DH-T-UIKIT-18
func TestParseSprite(t *testing.T) {
	ids, err := parseSprite("ok", []byte(`<svg xmlns="http://www.w3.org/2000/svg"><symbol id="a" viewBox="0 0 1 1"><g><path d="M0 0"/></g></symbol><symbol id="b"><title>b</title></symbol></svg>`))
	if err != nil || !slices.Equal(ids, []string{"a", "b"}) {
		t.Fatalf("ids %v, %v; want [a b]", ids, err)
	}
	for name, src := range map[string]string{
		"script":      `<svg><symbol id="a"><script>x</script></symbol></svg>`,
		"style":       `<svg><style>*{}</style><symbol id="a"/></svg>`,
		"handler":     `<svg><symbol id="a"><path onload="x"/></symbol></svg>`,
		"href":        `<svg><symbol id="a"><path href="http://x/"/></symbol></svg>`,
		"xlink":       `<svg xmlns:xlink="http://www.w3.org/1999/xlink"><symbol id="a"><path xlink:href="#b"/></symbol></svg>`,
		"style attr":  `<svg><symbol id="a"><path style="fill:red"/></symbol></svg>`,
		"foreign":     `<svg><symbol id="a"><foreignObject/></symbol></svg>`,
		"no id":       `<svg><symbol><path/></symbol></svg>`,
		"repeated id": `<svg><symbol id="a"/><symbol id="a"/></svg>`,
		"nested":      `<svg><symbol id="a"><symbol id="b"/></symbol></svg>`,
		"id on shape": `<svg><symbol id="a"><path id="p"/></symbol></svg>`,
		"no symbol":   `<svg></svg>`,
		"not svg":     `<symbol id="a"/>`,
		"directive":   `<!DOCTYPE svg><svg><symbol id="a"/></svg>`,
		"malformed":   `<svg><symbol id="a"></svg>`,
	} {
		if ids, err := parseSprite(name, []byte(src)); err == nil || !strings.Contains(err.Error(), "sprite "+name) {
			t.Errorf("%s: %v, %v; want refused", name, ids, err)
		}
	}
}
