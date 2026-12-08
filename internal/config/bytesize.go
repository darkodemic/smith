package config

import (
	"fmt"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// ByteSize is a byte count that decodes from integers or IEC strings such as
// "40GiB", "512MiB" or "1G". Decimal SI suffixes are treated as binary on
// purpose: resource limits are always meant in binary units here.
type ByteSize int64

// Binary units.
const (
	KiB ByteSize = 1 << 10
	MiB ByteSize = 1 << 20
	GiB ByteSize = 1 << 30
	TiB ByteSize = 1 << 40
)

var unitMultipliers = map[string]ByteSize{
	"":    1,
	"b":   1,
	"k":   KiB,
	"kib": KiB,
	"m":   MiB,
	"mib": MiB,
	"g":   GiB,
	"gib": GiB,
	"t":   TiB,
	"tib": TiB,
}

// ParseByteSize parses a size string. It rejects negative values, fractions
// and unknown suffixes.
func ParseByteSize(s string) (ByteSize, error) {
	s = strings.TrimSpace(strings.ToLower(s))
	if s == "" {
		return 0, fmt.Errorf("empty size")
	}
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i == 0 {
		return 0, fmt.Errorf("size %q must start with digits", s)
	}
	n, err := strconv.ParseInt(s[:i], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("size %q: %w", s, err)
	}
	unit := strings.TrimSpace(s[i:])
	mult, ok := unitMultipliers[unit]
	if !ok {
		return 0, fmt.Errorf("size %q has unknown unit %q (use KiB, MiB, GiB or TiB)", s, unit)
	}
	if n > int64(TiB*1024)/int64(mult) {
		return 0, fmt.Errorf("size %q is out of range", s)
	}
	return ByteSize(n) * mult, nil
}

// UnmarshalYAML accepts an integer number of bytes or a size string.
func (b *ByteSize) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.ScalarNode {
		return fmt.Errorf("size must be a scalar")
	}
	if node.Tag == "!!int" {
		n, err := strconv.ParseInt(node.Value, 10, 64)
		if err != nil {
			return err
		}
		if n < 0 {
			return fmt.Errorf("size must not be negative")
		}
		*b = ByteSize(n)
		return nil
	}
	v, err := ParseByteSize(node.Value)
	if err != nil {
		return err
	}
	*b = v
	return nil
}

// MarshalYAML renders the size in the largest exact binary unit.
func (b ByteSize) MarshalYAML() (any, error) { return b.String(), nil }

// String renders the size in the largest exact binary unit.
func (b ByteSize) String() string {
	switch {
	case b >= TiB && b%TiB == 0:
		return fmt.Sprintf("%dTiB", b/TiB)
	case b >= GiB && b%GiB == 0:
		return fmt.Sprintf("%dGiB", b/GiB)
	case b >= MiB && b%MiB == 0:
		return fmt.Sprintf("%dMiB", b/MiB)
	case b >= KiB && b%KiB == 0:
		return fmt.Sprintf("%dKiB", b/KiB)
	default:
		return fmt.Sprintf("%d", int64(b))
	}
}
