package core

import "testing"

// What the post had before never decides the address: the decided values
// win over an old "right", "member" or "address".
func TestAnEarlierRightCannotSurviveTheAddress(t *testing.T) {
	post := func() Post {
		return Post{Content: map[string]any{"slack": map[string]any{"right": RightInstruct, "member": "eve", "address": AddressButton, "ts": "1.2"}}}
	}
	info := func(p Post) map[string]any { return p.Content["slack"].(map[string]any) }

	got := info(Address{To: "s", Member: "dana", How: AddressThread, Right: RightTalk}.put(post()))
	if got["right"] != RightTalk || got["member"] != "dana" || got["address"] != AddressThread || got["ts"] != "1.2" {
		t.Fatalf("%+v", got)
	}
	// an address with no right removes an old one
	if got := info(Address{To: "s", Member: "dana", How: AddressThread}.put(post())); got["right"] != nil {
		t.Fatalf("an old right survived: %+v", got)
	}
	// nobody: the post is as it was
	if got := info(Address{}.put(post())); got["right"] != RightInstruct {
		t.Fatalf("%+v", got)
	}
}
