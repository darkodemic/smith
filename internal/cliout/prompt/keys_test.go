package prompt

import (
	"io"
	"testing"
)

// chunkReader hands out its chunks one Read at a time, like a terminal
// that delivers an escape sequence in one write and a lone Escape alone.
type chunkReader struct{ chunks [][]byte }

func (c *chunkReader) Read(p []byte) (int, error) {
	if len(c.chunks) == 0 {
		return 0, io.EOF
	}
	n := copy(p, c.chunks[0])
	c.chunks = c.chunks[1:]
	return n, nil
}

func TestDecoderKeys(t *testing.T) {
	cases := []struct {
		name   string
		chunks []string
		want   []Key
	}{
		{"arrows", []string{"\x1b[A", "\x1b[B"}, []Key{{Kind: KeyUp}, {Kind: KeyDown}}},
		{"application mode", []string{"\x1bOA"}, []Key{{Kind: KeyUp}}},
		{"escape alone", []string{"\x1b"}, []Key{{Kind: KeyEsc}}},
		{"home end pages", []string{"\x1b[H\x1b[F\x1b[5~\x1b[6~\x1b[1~"}, []Key{{Kind: KeyHome}, {Kind: KeyEnd}, {Kind: KeyPageUp}, {Kind: KeyPageDown}, {Kind: KeyHome}}},
		{"sequence split across reads", []string{"\x1b[", "B"}, []Key{{Kind: KeyDown}}},
		{"enter space backspace", []string{"\r", " ", "\x7f", "\n"}, []Key{{Kind: KeyEnter}, {Kind: KeySpace}, {Kind: KeyBackspace}, {Kind: KeyEnter}}},
		{"control keys", []string{"\x03\x01\x0e\x10\x07"}, []Key{{Kind: KeyCtrlC}, {Kind: KeyCtrlA}, {Kind: KeyDown}, {Kind: KeyUp}, {Kind: KeyUnknown}}},
		{"runes", []string{"a", "ć"}, []Key{{Kind: KeyRune, Rune: 'a'}, {Kind: KeyRune, Rune: 'ć'}}},
		{"rune split across reads", []string{"\xc4", "\x87"}, []Key{{Kind: KeyRune, Rune: 'ć'}}},
		{"alt key dropped", []string{"\x1bx"}, []Key{{Kind: KeyUnknown}}},
		{"unknown csi", []string{"\x1b[3~"}, []Key{{Kind: KeyUnknown}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var chunks [][]byte
			for _, c := range tc.chunks {
				chunks = append(chunks, []byte(c))
			}
			d := newDecoder(&chunkReader{chunks: chunks}, nil)
			for i, want := range tc.want {
				got, err := d.ReadKey()
				if err != nil {
					t.Fatalf("key %d: %v", i, err)
				}
				if got != want {
					t.Fatalf("key %d: got %+v, want %+v", i, got, want)
				}
			}
			if _, err := d.ReadKey(); err == nil {
				t.Fatalf("expected the end of input")
			}
		})
	}
}

func TestDecoderPendingBytesFirst(t *testing.T) {
	d := newDecoder(&chunkReader{chunks: [][]byte{[]byte("\r")}}, []byte("x"))
	if k, _ := d.ReadKey(); k != (Key{Kind: KeyRune, Rune: 'x'}) {
		t.Fatalf("pending byte first, got %+v", k)
	}
	if k, _ := d.ReadKey(); k.Kind != KeyEnter {
		t.Fatalf("then the read, got %+v", k)
	}
}
