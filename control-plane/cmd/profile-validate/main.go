// Command profile-validate validates a device identity profile against the
// eleven-layer schema and the cross-field rules from Fleet Addendum Part 4.3.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"github.com/zelodroid/control-plane/internal/profile"
)

func main() {
	var (
		schemaPath  = flag.String("schema", "../config/profile-schema.json", "path to profile-schema.json")
		profilePath = flag.String("profile", "", "path to a profile .json or .yaml file")
		asJSON      = flag.Bool("json", false, "emit a machine-readable result")
	)
	flag.Parse()

	if *profilePath == "" {
		fmt.Fprintln(os.Stderr, "usage: profile-validate -profile FILE [-schema FILE] [-json]")
		os.Exit(2)
	}

	failures := profile.ValidateIdentityFile(*profilePath, *schemaPath)
	valid := len(failures) == 0

	if *asJSON {
		result := map[string]any{"valid": valid, "profile": *profilePath, "errors": failures}
		encoder := json.NewEncoder(os.Stdout)
		encoder.SetIndent("", "  ")
		_ = encoder.Encode(result)
	} else if valid {
		fmt.Printf("%s: valid\n", *profilePath)
	} else {
		for _, failure := range failures {
			fmt.Fprintln(os.Stderr, failure.Error())
		}
	}

	if !valid {
		os.Exit(1)
	}
}