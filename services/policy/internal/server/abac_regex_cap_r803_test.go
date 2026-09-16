package httpserver

import (
	"fmt"
	"sync"
	"testing"
)

// (#803 R39) the regex cache is bounded: filling it past the cap evicts, so
// the entry count never exceeds abacRegexCacheMax (the key is
// request-controlled - an unbounded map was a memory amplifier).
func TestABACRegexCacheBounded_R803(t *testing.T) {
	abacRegexCache = sync.Map{} // fresh
	for i := 0; i < abacRegexCacheMax+50; i++ {
		if _, err := compileABACRegex(fmt.Sprintf("^p%d$", i)); err != nil {
			t.Fatalf("compile: %v", err)
		}
	}
	n := 0
	abacRegexCache.Range(func(_, _ any) bool { n++; return true })
	if n > abacRegexCacheMax {
		t.Fatalf("cache size %d exceeds cap %d", n, abacRegexCacheMax)
	}
}

// Cache hit path still returns the same compiled instance; invalid patterns
// are never cached (#59 R29 semantics).
func TestABACRegexCacheSemantics_R803(t *testing.T) {
	abacRegexCache = sync.Map{}
	a1, _ := compileABACRegex("^x+$")
	a2, _ := compileABACRegex("^x+$")
	if a1 != a2 {
		t.Fatal("expected cached instance reuse")
	}
	if _, err := compileABACRegex("("); err == nil {
		t.Fatal("invalid pattern must error")
	}
	n := 0
	abacRegexCache.Range(func(_, _ any) bool { n++; return true })
	if n != 1 {
		t.Fatalf("invalid pattern cached or valid lost: n=%d", n)
	}
}
