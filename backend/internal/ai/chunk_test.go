package ai

import (
	"strings"
	"testing"
)

func TestChunk(t *testing.T) {
	text := strings.Repeat("আমাদের অফিস সকাল ৯টা থেকে খোলা। ", 40) + "\n\nPrices start at 500 taka. Delivery takes two days."
	ch := Chunk(text, 200)
	if len(ch) < 5 {
		t.Fatalf("expected several chunks, got %d", len(ch))
	}
	for _, c := range ch {
		if len([]rune(c)) > 200 {
			t.Fatalf("chunk too long: %d", len([]rune(c)))
		}
	}
	if !strings.Contains(ch[len(ch)-1], "Delivery takes two days.") {
		t.Fatalf("last paragraph lost: %q", ch[len(ch)-1])
	}
	if w := words("অফিস খোলা কখন?"); !w["অফিস"] || !w["খোলা"] {
		t.Fatalf("Bangla words split wrongly: %v", w)
	}
}
