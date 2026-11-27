package dailybuild

import (
	"fmt"
	"math/big"
	"strings"
)

// RPMEVR represents an RPM package's Epoch, Version, and Release tuple.
type RPMEVR struct {
	Epoch   string
	Version string
	Release string
}

// CompareRPMEVR compares two RPM EVR tuples following RPM's Epoch, Version,
// and Release ordering rules. It returns -1 if a < b, 0 if a == b, and +1 if a > b.
func CompareRPMEVR(a, b RPMEVR) int {
	if cmp := compareEpoch(a.Epoch, b.Epoch); cmp != 0 {
		return cmp
	}
	if cmp := CompareRPMVersion(a.Version, b.Version); cmp != 0 {
		return cmp
	}
	return CompareRPMVersion(a.Release, b.Release)
}

func compareEpoch(a, b string) int {
	ea := parseEpoch(a)
	eb := parseEpoch(b)
	return ea.Cmp(eb)
}

func parseEpoch(s string) *big.Int {
	s = strings.TrimSpace(s)
	if s == "" {
		return big.NewInt(0)
	}
	v, ok := new(big.Int).SetString(s, 10)
	if !ok || v.Sign() < 0 {
		return big.NewInt(0)
	}
	return v
}

// ValidateEpoch verifies that an RPM epoch string is empty or a non-negative integer.
func ValidateEpoch(s string) error {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return fmt.Errorf("invalid RPM epoch %q", s)
		}
	}
	return nil
}

// CompareRPMVersion implements RPM's rpmvercmp algorithm for version/release strings,
// handling numeric segments, leading zero stripping, tilde (~), and caret (^).
func CompareRPMVersion(a, b string) int {
	if a == b {
		return 0
	}

	i, j := 0, 0
	for i < len(a) || j < len(b) {
		for i < len(a) && !isRPMVerChar(a[i]) {
			i++
		}
		for j < len(b) && !isRPMVerChar(b[j]) {
			j++
		}

		// Handle tilde (~): sorts before everything, including end-of-string.
		aTilde := i < len(a) && a[i] == '~'
		bTilde := j < len(b) && b[j] == '~'
		if aTilde || bTilde {
			if !aTilde {
				return 1
			}
			if !bTilde {
				return -1
			}
			i++
			j++
			continue
		}

		// Handle caret (^): sorts after end-of-string, before anything else.
		aCaret := i < len(a) && a[i] == '^'
		bCaret := j < len(b) && b[j] == '^'
		if aCaret || bCaret {
			if i >= len(a) {
				return -1
			}
			if j >= len(b) {
				return 1
			}
			if !aCaret {
				return 1
			}
			if !bCaret {
				return -1
			}
			i++
			j++
			continue
		}

		if i >= len(a) || j >= len(b) {
			break
		}

		isNumA := isRPMDigit(a[i])
		isNumB := isRPMDigit(b[j])

		startA := i
		if isNumA {
			for i < len(a) && isRPMDigit(a[i]) {
				i++
			}
		} else {
			for i < len(a) && isRPMAlpha(a[i]) {
				i++
			}
		}
		segA := a[startA:i]

		startB := j
		if isNumB {
			for j < len(b) && isRPMDigit(b[j]) {
				j++
			}
		} else {
			for j < len(b) && isRPMAlpha(b[j]) {
				j++
			}
		}
		segB := b[startB:j]

		// Numeric segments are always considered newer than alphabetic segments.
		if isNumA != isNumB {
			if isNumA {
				return 1
			}
			return -1
		}

		if isNumA {
			segA = strings.TrimLeft(segA, "0")
			segB = strings.TrimLeft(segB, "0")
			if len(segA) != len(segB) {
				if len(segA) > len(segB) {
					return 1
				}
				return -1
			}
			if segA != segB {
				return strings.Compare(segA, segB)
			}
		} else if segA != segB {
			return strings.Compare(segA, segB)
		}
	}

	if i >= len(a) && j >= len(b) {
		return 0
	}
	if i >= len(a) {
		return -1
	}
	return 1
}

func isRPMDigit(b byte) bool {
	return b >= '0' && b <= '9'
}

func isRPMAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func isRPMVerChar(b byte) bool {
	return isRPMDigit(b) || isRPMAlpha(b) || b == '~' || b == '^'
}
