package main

import (
	"strings"
	"testing"
)

func TestRemoteGuardRejectsInvalidOperationsAndBoot(t *testing.T) {
	for _, op := range []string{"remote-exec", "remote-model", "other"} {
		for _, args := range [][]string{nil, {"vm"}, {strings.Repeat("0", 36)}, {strings.Repeat("0", 36), "unexpected"}} {
			if err := remoteExec(op, args); err == nil {
				t.Fatal("unverified remote execution")
			}
		}
	}
}
