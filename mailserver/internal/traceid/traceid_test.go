package traceid

import "testing"

func TestNewIdsHaveTheDesignedFormAndDoNotRepeat(t *testing.T) {
	seen := make(map[string]bool)
	for range 1000 {
		id := New()
		if len(id) != 29 || !Valid(id) {
			t.Fatalf("%q is not a valid connection id", id)
		}
		if seen[id] {
			t.Fatalf("%q came twice", id)
		}
		seen[id] = true
	}
}

func TestMessageIdsNumberTheMessagesOfAConnection(t *testing.T) {
	id := New()
	if got := Message(id, 1); got != id+".1" || !Valid(got) {
		t.Fatalf("Message(id, 1) = %q", got)
	}
	if got := Message(id, 12); got != id+".12" || !Valid(got) {
		t.Fatalf("Message(id, 12) = %q", got)
	}
}

func TestValidRefusesOtherShapes(t *testing.T) {
	id := New()
	for _, s := range []string{
		"",
		"tr_",
		id[:len(id)-1],
		id + "A",
		"xx_" + id[3:],
		id[:5] + "a" + id[6:], // lower case is not the alphabet
		id[:5] + "1" + id[6:], // nor is 1
		id + ".",
		id + ".0",
		id + ".01",
		id + ".1x",
		id + ".1.2",
		id + ".1234567890",
	} {
		if Valid(s) {
			t.Fatalf("%q was taken as valid", s)
		}
	}
}
