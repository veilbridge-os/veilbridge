package main

import (
	"flag"
	"testing"
)

func TestKeepMustBeExplicitAndAlone(t *testing.T) {
	for _, args := range [][]string{
		{"-keep-current", "-force"},
		{"-keep-current"},
		{"-keep-current", "-force=false"},
		{"-keep-current", "-force", "-restore-network"},
		{"-keep-current", "-force", "-restore-point=x"},
		{"-keep-current", "-force", "-list-restore-points"},
		{"-keep-current", "-force", "-version"},
		{"-keep-current", "-force", "-config="},
		{"-keep-current", "-force", "extra"},
	} {
		flags := flag.NewFlagSet("rescue", flag.ContinueOnError)
		for _, name := range []string{"keep-current", "restore-network", "list-restore-points", "version"} {
			flags.Bool(name, false, "")
		}
		flags.String("restore-point", "", "")
		flags.String("config", "", "")
		force := flags.Bool("force", false, "")
		if err := flags.Parse(args); err != nil {
			t.Fatal(err)
		}
		if validKeepRequest(flags, *force) != (len(args) == 2 && args[1] == "-force") {
			t.Fatal("incorrect flag validation")
		}
	}
}
