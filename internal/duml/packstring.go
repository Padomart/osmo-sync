package duml

import (
	"errors"
	"fmt"
)

// ErrPackString reports a malformed or oversized length-prefixed string.
var ErrPackString = errors.New("duml: bad PackString")

// PackString encodes s as [len:u8][utf8 bytes]. $SRC/duml/Payloads.kt:7-13.
func PackString(s string) ([]byte, error) {
	if len(s) > 0xFF {
		return nil, fmt.Errorf("%w: %d bytes > 255", ErrPackString, len(s))
	}
	return append([]byte{byte(len(s))}, s...), nil
}

// ReadPackString decodes one [len:u8][bytes] string from the start of b and returns
// it with the remaining bytes.
func ReadPackString(b []byte) (s string, rest []byte, err error) {
	if len(b) < 1 {
		return "", nil, fmt.Errorf("%w: empty", ErrPackString)
	}
	n := int(b[0])
	if len(b) < 1+n {
		return "", nil, fmt.Errorf("%w: need %d bytes, have %d", ErrPackString, n, len(b)-1)
	}
	return string(b[1 : 1+n]), b[1+n:], nil
}
