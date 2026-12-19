package bittle

import (
	"testing"

	trak "github.com/desx/trak/go"
)

// TestSchema checks the syntax of the generated schema.
func TestSchema(t *testing.T) {
	if _, err := trak.ParseSchema(schemaText()); err != nil {
		t.Fatal(err)
	}
	for _, defs := range [][]Setting{sessionSettings, globalSettings} {
		for _, d := range defs {
			if err := d.check(d.Default); err != nil {
				t.Errorf("default: %v", err)
			}
		}
	}
}
