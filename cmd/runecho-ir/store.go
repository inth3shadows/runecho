package main

import (
	"fmt"
	"os"

	"github.com/inth3shadows/runecho/internal/snapshot"
)

// runStoreVerify checks the contents that snapshots share. quick_check, which
// the other commands run, sees damaged pages but not a wrong row in a sound one.
func runStoreVerify(repair bool) int {
	db, code := mustOpenDBVerified()
	if code != 0 {
		return code
	}
	defer db.Close()
	check := db.VerifyContents
	if repair {
		check = db.RepairContents
	}
	r, err := check()
	if err != nil {
		return printErr(err)
	}
	return reportContents(r, repair)
}

func reportContents(r snapshot.ContentReport, repair bool) int {
	fmt.Printf("%d contents checked\n", r.Contents)
	if r.Sound() {
		return ExitOK
	}
	if r.Snapshots > 0 {
		fmt.Printf("%d damaged and %d files without content, in %d snapshot(s)\n", len(r.Damaged), r.LostFiles, r.Snapshots)
	}
	fmt.Printf("%d wrong counts, %d stray rows, %d unused contents\n", len(r.Miscounted), r.Stray, r.Unused)
	if !repair {
		if r.Snapshots > 0 {
			fmt.Fprintln(os.Stderr, "`runecho-ir store verify --repair` deletes those snapshots. To keep them, take a `runecho-ir backup` first.")
		} else {
			fmt.Fprintln(os.Stderr, "No snapshot lost anything. `runecho-ir store verify --repair` cleans this up.")
		}
		return ExitError
	}
	fmt.Println("Repaired.")
	if r.Snapshots > 0 {
		fmt.Println("Run `runecho-ir repo reindex --all` to index those repos again.")
	}
	return ExitOK
}
