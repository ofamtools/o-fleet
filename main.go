// Command o-fleet registers your machines (the fleet) and runs read-only
// checks across them over ssh and Tailscale, built on Ochazuke v2 and Oden v2.
//
//	o-fleet [tui] [--no-status] [--smoke]
//	o-fleet list | show NAME | add NAME ... | set NAME ... | remove NAME
//	o-fleet status [MACHINE...] | df [MACHINE...] | ping [MACHINE...] | discover [--apply]
//	o-fleet ssh NAME [COMMAND...] [--print]
//	o-fleet check list | show NAME | run CHECK [MACHINE...]
//	o-fleet machine <verb> ...           (v1 noun-verb compatibility)
//	o-fleet probe <verb> ...             (v1 noun-verb compatibility)
//	o-fleet catalog | query | capabilities | binding | inspect | config | version | smoke
package main

import (
	"io"
	"os"

	"ofam.dev/oden"
)

func main() {
	os.Exit(oden.Report(os.Stderr, progName(), Main(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)))
}

func progName() string {
	if parent := os.Getenv("ODEN_PARENT"); parent != "" {
		return parent + " fleet"
	}
	return "o-fleet"
}

// Main runs one invocation of o-fleet.
func Main(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	a := NewApp()
	a.Stdin, a.Stdout, a.Stderr = stdin, stdout, stderr
	return a.RunCLI(args)
}
