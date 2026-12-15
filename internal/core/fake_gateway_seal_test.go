package core

import (
	"crypto/rand"
	"testing"
)

// The fake sealer opens every value it sealed: its tag can never hold the
// zero byte that separates the parts (review: a raw hash did, and 275 of
// 10,000 random values did not open).
func TestFakeSealerOpensEveryValueItSealed(t *testing.T) {
	f := NewFakeSealer()
	for i := 0; i < 10000; i++ {
		plain := make([]byte, 32)
		if _, err := rand.Read(plain); err != nil {
			t.Fatal(err)
		}
		sealed, err := f.Seal("t1", FieldIdentity, plain)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Open("t1", FieldIdentity, sealed); err != nil {
			t.Fatalf("value %d did not open: %v", i, err)
		}
	}
}
