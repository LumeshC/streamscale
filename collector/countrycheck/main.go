// countrycheck fails unless a file is a usable country database (make country-db).
package main

import (
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"time"

	"github.com/LumeshC/streamscale/collector/internal/country"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: countrycheck FILE")
		os.Exit(2)
	}
	db := country.Open(os.Args[1], slog.New(slog.DiscardHandler))
	v4, v6 := db.Of(netip.MustParseAddr("8.8.8.8")), db.Of(netip.MustParseAddr("2001:4860:4860::8888"))
	if v4 != "US" || v6 == "" { // Google's public DNS; databases disagree about the second
		fmt.Fprintf(os.Stderr, "not a usable country database: 8.8.8.8 is in %q, an IPv6 address in %q\n", v4, v6)
		os.Exit(1)
	}
	fmt.Println("country database of", db.Built().Format(time.DateOnly))
}
