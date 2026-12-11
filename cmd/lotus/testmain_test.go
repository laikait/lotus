package main

import (
	"os"
	"testing"
)

// envActAsLotus makes the test binary behave as the lotus program: tests that need a real separate process (binary
// upgrade) run the test binary itself with this set, so no Go toolchain is needed to build one (a WSL run).
const envActAsLotus = "LOTUS_TEST_ACT_AS_LOTUS"

func TestMain(m *testing.M) {
	if os.Getenv(envActAsLotus) == "1" {
		os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
	}
	os.Exit(m.Run())
}
