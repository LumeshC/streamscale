// Command loadtest drives the Phase 12.4 load and failure tests against a test deployment.
// It runs inside the test cluster (infrastructure/k8s/tests.sh starts it) and prints one JSON
// object per command on stdout; nothing it reports is estimated.
//
//	loadtest events   -run ID -count N [-rate R] [-dup F] [-late F -late-sec S]
//	loadtest stored   -run ID -expect N -since T      every accepted event stored exactly once
//	loadtest windows  -from T -to T                   1-minute windows equal the stored events
//	loadtest api      -duration D -concurrency C      analytics API latency
//	loadtest extract  -run ID -sources N -per-job K   extraction throughput and latency
//	loadtest visits   -run ID -sites N -duration D    visits for the collector (Phase 14)
//	loadtest visits-stored -run ID -expect N          every visit stored once and counted by the API
//	loadtest signin   -n N                            time to sign in
//	loadtest jobs     -ids a,b,c                      every job finished, sources stored once
package main

import (
	"encoding/json"
	"fmt"
	"os"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: loadtest events|stored|windows|api|extract|jobs|visits|visits-stored|signin [flags]")
		os.Exit(2)
	}
	cmds := map[string]func([]string) (any, error){
		"events":  runEvents,
		"stored":  runStored,
		"windows": runWindows,
		"api":     runAPI,
		"extract": runExtract,
		"jobs":    runJobs,
		"visits":  runVisits,
		"signin":  runSignin,

		"visits-stored": runVisitsStored,
	}
	cmd, ok := cmds[os.Args[1]]
	if !ok {
		fmt.Fprintf(os.Stderr, "unknown command %q\n", os.Args[1])
		os.Exit(2)
	}
	res, err := cmd(os.Args[2:])
	if res != nil {
		out := json.NewEncoder(os.Stdout)
		_ = out.Encode(res)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "loadtest:", err)
		os.Exit(1)
	}
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
