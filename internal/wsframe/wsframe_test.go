package wsframe

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"io"
	"testing"
)

func TestEncodeAndReadMessageRoundTrip(t *testing.T) {
	sizes := []int{0, 1, 7, 8, 15, 125, 126, 127, 4096, 70000}
	for _, masked := range []bool{false, true} {
		for _, sz := range sizes {
			payload := make([]byte, sz)
			_, _ = rand.Read(payload)
			wire := Encode(OpBinary, payload, masked)

			op, got, raw, err := ReadMessage(bufio.NewReader(bytes.NewReader(wire)), 1<<20, nil)
			if err != nil {
				t.Fatalf("masked=%v sz=%d ReadMessage: %v", masked, sz, err)
			}
			if op != OpBinary {
				t.Fatalf("masked=%v sz=%d op=%d, want %d", masked, sz, op, OpBinary)
			}
			if !bytes.Equal(got, payload) {
				t.Fatalf("masked=%v sz=%d payload mismatch", masked, sz)
			}
			if !bytes.Equal(raw, wire) {
				t.Fatalf("masked=%v sz=%d raw mismatch", masked, sz)
			}

			op2, got2, err := ReadMessagePayload(bufio.NewReader(bytes.NewReader(wire)), 1<<20, nil)
			if err != nil {
				t.Fatalf("masked=%v sz=%d ReadMessagePayload: %v", masked, sz, err)
			}
			if op2 != OpBinary || !bytes.Equal(got2, payload) {
				t.Fatalf("masked=%v sz=%d ReadMessagePayload mismatch", masked, sz)
			}
		}
	}
}

func TestWriteUnmaskedMatchesEncode(t *testing.T) {
	for _, sz := range []int{0, 5, 125, 126, 65535, 65536} {
		payload := make([]byte, sz)
		_, _ = rand.Read(payload)
		want := Encode(OpText, payload, false)
		var buf bytes.Buffer
		if err := WriteUnmasked(&buf, OpText, payload); err != nil {
			t.Fatalf("sz=%d WriteUnmasked: %v", sz, err)
		}
		if !bytes.Equal(buf.Bytes(), want) {
			t.Fatalf("sz=%d WriteUnmasked output mismatch", sz)
		}
	}
}

func TestReadMessageFragmentedWithInterleavedPing(t *testing.T) {
	// Fragment 1 (not fin): "hello "
	f1 := []byte{OpText, 6}
	f1 = append(f1, []byte("hello ")...)
	// Control ping: "ping"
	ping := Encode(OpPing, []byte("ping"), false)
	// Fragment 2 (fin): "world"
	f2 := []byte{0x80 | OpCont, 5}
	f2 = append(f2, []byte("world")...)

	var wire []byte
	wire = append(wire, f1...)
	wire = append(wire, ping...)
	wire = append(wire, f2...)

	var gotPing []byte
	op, payload, raw, err := ReadMessage(bufio.NewReader(bytes.NewReader(wire)), 1024, func(f Frame) error {
		if f.Op == OpPing {
			gotPing = append([]byte(nil), f.Payload...)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("ReadMessage: %v", err)
	}
	if op != OpText || string(payload) != "hello world" || string(gotPing) != "ping" {
		t.Fatalf("got op=%d payload=%q ping=%q", op, payload, gotPing)
	}
	wantRaw := append(append([]byte(nil), f1...), f2...)
	if !bytes.Equal(raw, wantRaw) {
		t.Fatalf("raw mismatch")
	}
}

func BenchmarkEncodeMasked256KB(b *testing.B) {
	p := make([]byte, 256<<10)
	b.SetBytes(int64(len(p)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = Encode(OpText, p, true)
	}
}

func BenchmarkWriteUnmasked256KB(b *testing.B) {
	p := make([]byte, 256<<10)
	b.SetBytes(int64(len(p)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = WriteUnmasked(io.Discard, OpBinary, p)
	}
}

func BenchmarkReadMessageUnmasked1MB(b *testing.B) {
	p := make([]byte, 1<<20)
	wire := Encode(OpText, p, false)
	br := bufio.NewReaderSize(nil, 64<<10)
	b.SetBytes(int64(len(p)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		br.Reset(bytes.NewReader(wire))
		if _, _, _, err := ReadMessage(br, 4<<20, nil); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkReadMessagePayloadMasked256KB(b *testing.B) {
	p := make([]byte, 256<<10)
	wire := Encode(OpBinary, p, true)
	br := bufio.NewReaderSize(nil, 64<<10)
	b.SetBytes(int64(len(p)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		br.Reset(bytes.NewReader(wire))
		if _, _, err := ReadMessagePayload(br, 4<<20, nil); err != nil {
			b.Fatal(err)
		}
	}
}
