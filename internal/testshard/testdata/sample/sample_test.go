// Package sample has the tests that testshard's own tests run.
package sample

import (
	"fmt"
	"os"
	"testing"

	"github.com/haplydev/hagos/internal/testshard"
)

func TestMain(m *testing.M) {
	if os.Getenv("SAMPLE_PART") != "" {
		os.Exit(testshard.RunPart(m))
	}
	os.Exit(testshard.Run(m))
}

func TestShards(t *testing.T) { testshard.Shards(t) }

// ran notes that a test ran, and in which process.
func ran(t *testing.T) {
	t.Helper()
	f, err := os.OpenFile(os.Getenv("SAMPLE_RAN"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	fmt.Fprintln(f, t.Name(), os.Getpid())
}

func Test01(t *testing.T) { ran(t) }
func Test02(t *testing.T) { ran(t) }
func Test03(t *testing.T) { ran(t) }
func Test04(t *testing.T) { ran(t) }
func Test05(t *testing.T) { ran(t) }
func Test06(t *testing.T) { ran(t) }
func Test07(t *testing.T) { ran(t) }
func Test08(t *testing.T) { ran(t) }
func Test09(t *testing.T) { ran(t) }

// Test10 reads a file, or fails without one.
func Test10(t *testing.T) {
	ran(t)
	if _, err := os.ReadFile(os.Getenv("SAMPLE_READS")); err != nil {
		t.Fatal("cannot read:", err)
	}
}
