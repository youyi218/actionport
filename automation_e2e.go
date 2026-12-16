//go:build e2e

package main

// Lets tests and agents drive the app over MYGO_AUTOMATION's socket. Only in
// builds with -tags e2e.
import (
	"os"

	_ "github.com/egoist/mygo/plugins/automation"
)

func init() {
	// Native save and folder panels cannot be driven by automation: with
	// this set, exports go straight to the folder it names.
	exportDirForTests = os.Getenv("DJI_PREVIEW_EXPORT_DIR")
}
