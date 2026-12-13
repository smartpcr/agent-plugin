// Package p is lanediag's order-dependence fixture: TestB waits for ever unless
// TestA ran before it in the same test binary.
package p

import (
	"fmt"
	"os"
	"testing"
	"time"
)

var aRan bool

func TestA(t *testing.T) { aRan = true }

func TestB(t *testing.T) {
	if os.Getenv("ORDERDEP_PROBE") == "1" {
		fmt.Printf("orderdep: TestA ran first: %t\n", aRan)
		return
	}
	if !aRan {
		<-time.After(24 * time.Hour)
	}
}
