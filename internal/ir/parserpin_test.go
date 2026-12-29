package ir

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// parserPins records which gotreesitter release each IRVersion was built with.
// Add a row for every new version and leave old rows alone, also after going back
// to an older parser: an index written under a number may still be on disk, and
// it is reused as it is when the number comes back.
//
// 7 predates this check and was also used with v0.47.1, v0.51.0 and v0.55.1, so
// an index marked 7 can still hold what one of those read.
var parserPins = map[int]string{
	7: "v0.56.0",
	8: "v0.59.0",
}

// TestParserUpgradeBumpsIRVersion is a reminder that a parser upgrade needs a new
// IRVersion. Without one, unchanged files keep what the old parser read (#480).
func TestParserUpgradeBumpsIRVersion(t *testing.T) {
	mod, err := os.ReadFile(filepath.Join("..", "..", "go.mod"))
	if err != nil {
		t.Fatalf("read go.mod: %v", err)
	}
	m := regexp.MustCompile(`(?m)^\s*(?:require\s+)?github\.com/odvcencio/gotreesitter\s+(\S+)`).FindSubmatch(mod)
	if m == nil {
		t.Fatal("go.mod does not name github.com/odvcencio/gotreesitter; update this test if the parser was replaced")
	}
	if got, want := string(m[1]), parserPins[IRVersion]; got != want {
		t.Errorf("go.mod has gotreesitter %s, but IRVersion %d was built with %q.\n"+
			"A new parser can read unchanged files differently: raise IRVersion in storage.go "+
			"and add a row here for the new number. Do not edit an old row.", got, IRVersion, want)
	}
	for v := range parserPins {
		if v > IRVersion {
			t.Errorf("parserPins has a row for %d, but IRVersion is %d: a used number must not come back", v, IRVersion)
		}
	}
}
