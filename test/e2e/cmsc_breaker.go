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
	"fmt"
	"sync"
	"time"
)

// cmscBreaker is the suite's circuit breaker. The first recovery that cannot
// return the stack to the settled state trips it; every later spec would only
// burn another full recovery budget against a stack that is already broken, so
// the suite is aborted instead and AfterSuite takes a single non-waiting
// snapshot. The first reason wins: later trips never overwrite it.
type cmscBreaker struct {
	mu     sync.Mutex
	reason string
}

// cmscStackBroken is the package-level breaker shared by the suite hooks.
var cmscStackBroken cmscBreaker

// trip records why recovery failed and reports whether this call was the first.
func (b *cmscBreaker) trip(reason string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.reason != "" {
		return false
	}
	if reason == "" {
		reason = "recovery failed"
	}
	b.reason = reason
	return true
}

// tripped returns the recorded reason and whether the breaker has tripped.
func (b *cmscBreaker) tripped() (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.reason, b.reason != ""
}

// cmscBrokenMessage is what the suite prints when the breaker trips. specFailure
// is the failing spec's own failure message ("" when the spec passed and only its
// cleanup failed); it is repeated here because aborting replaces the spec's
// reported failure with this message.
func cmscBrokenMessage(spec, specFailure, why string, budget time.Duration) string {
	msg := fmt.Sprintf("CMSC stack is broken: recovery after %q did not return it to Ready within %s: %s. "+
		"Aborting the suite; the remaining specs are skipped. Forensics for the first failure were collected above.", spec, budget, why)
	if specFailure != "" {
		msg += fmt.Sprintf(" First failure of this spec: %s", specFailure)
	}
	return msg
}
