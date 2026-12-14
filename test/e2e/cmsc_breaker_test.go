//go:build cluster_e2e

/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package e2e

import (
	"strings"
	"testing"
	"time"
)

// Plain Go test (no cluster): `go test -tags cluster_e2e -run TestCMSCBreaker ./test/e2e/`.
func TestCMSCBreaker(t *testing.T) {
	var b cmscBreaker
	if reason, tripped := b.tripped(); tripped || reason != "" {
		t.Fatalf("a new breaker must not be tripped: %q", reason)
	}
	if !b.trip("phase is \"Degraded\", want Ready") {
		t.Fatal("the first trip must report it was first")
	}
	if b.trip("something later") {
		t.Fatal("a second trip must not report first")
	}
	if reason, tripped := b.tripped(); !tripped || reason != "phase is \"Degraded\", want Ready" {
		t.Fatalf("the first reason must win, got %q (tripped=%v)", reason, tripped)
	}

	var empty cmscBreaker
	empty.trip("")
	if reason, tripped := empty.tripped(); !tripped || reason == "" {
		t.Fatalf("an empty reason must still trip with a default, got %q", reason)
	}
}

func TestCMSCBrokenMessage(t *testing.T) {
	msg := cmscBrokenMessage("OP-E2E-005", "Timed out waiting for Job", "Available is not True", 20*time.Minute)
	for _, want := range []string{
		"OP-E2E-005", "20m0s", "Available is not True", "remaining specs are skipped",
		"First failure of this spec: Timed out waiting for Job",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("message %q lacks %q", msg, want)
		}
	}
	if strings.Contains(cmscBrokenMessage("x", "", "why", time.Minute), "First failure") {
		t.Error("a passing spec has no first failure to repeat")
	}
}
