package main

import (
	"fmt"
	"io"
	"strings"

	osmosync "github.com/Padomart/osmo-sync"
)

func init() {
	commands = append(commands, &command{
		name:    "licenses",
		summary: "print the license of osmo-sync and those of the code compiled into it",
		plain:   printLicenses,
	})
}

// printLicenses writes LICENSE, THIRD_PARTY_LICENSES and THIRD_PARTY_LICENSES_GO as
// they are embedded in the binary: plain text, for a pager.
func printLicenses(w io.Writer, args []string) error {
	if len(args) > 0 {
		return fmt.Errorf("licenses takes no arguments")
	}
	rule := strings.Repeat("=", 80)
	for i, part := range []struct{ name, text string }{
		{"LICENSE", osmosync.License},
		{"THIRD_PARTY_LICENSES", osmosync.ThirdParty},
		{"THIRD_PARTY_LICENSES_GO", osmosync.ThirdPartyGo},
	} {
		if i > 0 {
			fmt.Fprintln(w)
		}
		fmt.Fprintf(w, "%s\n%s\n%s\n\n%s", rule, part.name, rule, strings.TrimRight(part.text, "\n")+"\n")
	}
	return nil
}
