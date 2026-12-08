package jobs

import "testing"

func TestByteRingOffsetsAndWrap(t *testing.T) {
	r := newByteRing(10)
	_, _ = r.Write([]byte("123456"))
	chunk, next, dropped, total := r.ReadFrom(0, 4)
	if chunk != "1234" || next != 4 || dropped != 0 || total != 6 {
		t.Fatalf("unexpected read 1: %q next=%d dropped=%d total=%d", chunk, next, dropped, total)
	}

	// Overwrite buffer capacity (total=16, earliest=6)
	_, _ = r.Write([]byte("7890abcdef"))
	chunk, next, dropped, total = r.ReadFrom(2, 100)
	if dropped != 4 || chunk != "7890abcdef" || next != 16 || total != 16 {
		t.Fatalf("unexpected wrapped read: %q next=%d dropped=%d total=%d", chunk, next, dropped, total)
	}
}
