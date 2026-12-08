package prompt

import (
	"io"
	"unicode/utf8"
)

// KeyKind classifies a key press of the list prompts.
type KeyKind int

// Key kinds. Keys the prompts do not use decode as KeyUnknown and are
// ignored, so an unexpected sequence never ends up in the filter text.
const (
	KeyRune KeyKind = iota
	KeyEnter
	KeyUp
	KeyDown
	KeyHome
	KeyEnd
	KeyPageUp
	KeyPageDown
	KeySpace
	KeyBackspace
	KeyEsc
	KeyCtrlC
	KeyCtrlA
	KeyUnknown
)

// Key is one decoded key press. Rune is set for KeyRune.
type Key struct {
	Kind KeyKind
	Rune rune
}

// KeyReader yields key presses. The terminal decoder implements it over
// the raw stdin; tests script it.
type KeyReader interface {
	ReadKey() (Key, error)
}

// decoder turns the bytes of a terminal in raw mode into keys. Arrow and
// navigation keys arrive as escape sequences (CSI, or SS3 in application
// mode); an escape byte that arrives alone in its read is the Escape key,
// which is how terminals deliver it.
type decoder struct {
	r   io.Reader
	buf []byte
}

func newDecoder(r io.Reader, pending []byte) *decoder {
	return &decoder{r: r, buf: append([]byte(nil), pending...)}
}

// fill reads more bytes; it fails only when the reader does.
func (d *decoder) fill() error {
	var tmp [64]byte
	n, err := d.r.Read(tmp[:])
	if n > 0 {
		d.buf = append(d.buf, tmp[:n]...)
		return nil
	}
	if err == nil {
		err = io.ErrNoProgress
	}
	return err
}

// ReadKey decodes the next key.
func (d *decoder) ReadKey() (Key, error) {
	for len(d.buf) == 0 {
		if err := d.fill(); err != nil {
			return Key{}, err
		}
	}
	b := d.buf[0]
	switch b {
	case 0x1b:
		return d.escape(), nil
	case '\r', '\n':
		return d.take(1, KeyEnter), nil
	case ' ':
		return d.take(1, KeySpace), nil
	case 0x7f, 0x08:
		return d.take(1, KeyBackspace), nil
	case 0x03:
		return d.take(1, KeyCtrlC), nil
	case 0x01:
		return d.take(1, KeyCtrlA), nil
	case 0x0e: // Ctrl-N
		return d.take(1, KeyDown), nil
	case 0x10: // Ctrl-P
		return d.take(1, KeyUp), nil
	}
	if b < 0x20 {
		return d.take(1, KeyUnknown), nil
	}
	for !utf8.FullRune(d.buf) {
		if err := d.fill(); err != nil {
			d.buf = d.buf[:0]
			return Key{Kind: KeyUnknown}, nil
		}
	}
	r, size := utf8.DecodeRune(d.buf)
	d.buf = d.buf[size:]
	if r == utf8.RuneError {
		return Key{Kind: KeyUnknown}, nil
	}
	return Key{Kind: KeyRune, Rune: r}, nil
}

func (d *decoder) take(n int, k KeyKind) Key {
	d.buf = d.buf[n:]
	return Key{Kind: k}
}

// escape decodes the escape sequence at the start of buf.
func (d *decoder) escape() Key {
	if len(d.buf) == 1 {
		return d.take(1, KeyEsc)
	}
	switch d.buf[1] {
	case '[':
		return d.csi()
	case 'O':
		if len(d.buf) < 3 && d.fill() != nil {
			return d.take(len(d.buf), KeyUnknown)
		}
		if len(d.buf) < 3 {
			return d.take(len(d.buf), KeyUnknown)
		}
		k := finalKey(d.buf[2], "")
		return d.take(3, k)
	}
	// Alt plus a key: not used; drop the escape and the key.
	_, size := utf8.DecodeRune(d.buf[1:])
	return d.take(1+size, KeyUnknown)
}

// csi decodes "ESC [ params final": parameter bytes are 0x30 to 0x3f,
// intermediates 0x20 to 0x2f, the final byte 0x40 to 0x7e.
func (d *decoder) csi() Key {
	i := 2
	for {
		for i >= len(d.buf) {
			if d.fill() != nil {
				return d.take(len(d.buf), KeyUnknown)
			}
		}
		b := d.buf[i]
		if b >= 0x40 && b <= 0x7e {
			k := finalKey(b, string(d.buf[2:i]))
			return d.take(i+1, k)
		}
		if b < 0x20 || b > 0x3f {
			// Not a sequence after all.
			return d.take(i, KeyUnknown)
		}
		i++
	}
}

// finalKey maps the final byte and parameters of a sequence to a key.
func finalKey(final byte, params string) KeyKind {
	switch final {
	case 'A':
		return KeyUp
	case 'B':
		return KeyDown
	case 'H':
		return KeyHome
	case 'F':
		return KeyEnd
	case '~':
		switch params {
		case "1", "7":
			return KeyHome
		case "4", "8":
			return KeyEnd
		case "5":
			return KeyPageUp
		case "6":
			return KeyPageDown
		}
	}
	return KeyUnknown
}
