package scenario

import (
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
)

// Tree's tree is disposed when the test that built it ends: an effect loaded on
// it is released by then, with no release in the test itself.
func TestTree(t *testing.T) {
	disposed := make(chan struct{})
	t.Run("build", func(t *testing.T) {
		root := Tree(t)
		if _, err := root.Effect("probe", func() (cordis.Disposer, error) {
			return func() error { close(disposed); return nil }, nil
		}); err != nil {
			t.Fatalf("loading the probe effect: %v", err)
		}
		select {
		case <-disposed:
			t.Fatal("the probe effect was released while its test still runs")
		default:
		}
	})
	select {
	case <-disposed:
	default:
		t.Fatal("the probe effect was not released when the test that built the tree ended")
	}
}
