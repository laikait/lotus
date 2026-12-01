// Command mkwelcome writes the sample page of the Windows installer, installer/index.html, from the same code that
// makes the welcome page of a new site (internal/sitefile/welcome.go), so the two can't drift apart:
//
//	go run ./tools/mkwelcome
//
// A test in internal/sitefile fails when the file is not what this command would write.
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/laikait/lotus/internal/sitefile"
)

func main() {
	out := flag.String("o", "installer/index.html", "file to write")
	flag.Parse()
	if err := os.WriteFile(*out, []byte(sitefile.WelcomePage(sitefile.WelcomeInstaller, "", false)), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "mkwelcome:", err)
		os.Exit(1)
	}
	fmt.Println("wrote", *out)
}
