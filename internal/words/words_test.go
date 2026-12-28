package words

import (
	"regexp"
	"testing"

	"ghostchat/internal/roomkey"
)

func TestList(t *testing.T) {
	if len(List) < 512 {
		t.Fatalf("only %d words; need at least 512 for strong passphrases", len(List))
	}
	ok := regexp.MustCompile(`^[a-z]{2,8}$`)
	for _, w := range List {
		if !ok.MatchString(w) {
			t.Errorf("hard-to-type word %q", w)
		}
	}
	if b := PassphraseBits(); b < 40 {
		t.Fatalf("passphrase entropy %.1f bits is too low", b)
	}
}

func TestGenerated(t *testing.T) {
	re := regexp.MustCompile(`^[a-z]+-[a-z]+-[a-z]+-[a-z]+-[1-9][0-9]$`)
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		p := Passphrase()
		if !re.MatchString(p) || seen[p] {
			t.Fatalf("bad or repeated passphrase %q", p)
		}
		seen[p] = true
		if _, err := roomkey.NormalizeRoom(RoomName()); err != nil {
			t.Fatal(err)
		}
	}
}
