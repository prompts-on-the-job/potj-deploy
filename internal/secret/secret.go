// Package secret (from gomcp) keeps values such as API keys out of logs, errors and
// JSON, after the secrecy crate of Rust. Every way to print or marshal a
// String gives [REDACTED]; only Expose returns the value.
package secret

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
)

// redacted is what a String shows instead of its value.
const redacted = "[REDACTED]"

// String holds a secret text. The zero value is unset, which is not the same
// as a secret that is set to the empty text: see IsSet and IsEmpty.
type String struct {
	// A pointer, so fmt prints an address, not the text, for a String in an
	// unexported field: fmt can not call the methods of one.
	value *string
}

// New returns a String holding value.
func New(value string) String {
	return String{&value}
}

// Expose returns the secret, or "" if it is unset. Call it only where the
// value is used, never to log or show it.
func (s String) Expose() string {
	if s.value == nil {
		return ""
	}
	return *s.value
}

// IsSet reports whether the secret holds a value, the empty text included: it
// is false only for the zero value.
func (s String) IsSet() bool {
	return s.value != nil
}

// IsEmpty reports whether the secret is unset or empty, so whether there is
// nothing to use.
func (s String) IsEmpty() bool {
	return s.Expose() == ""
}

// String implements fmt.Stringer.
func (String) String() string {
	return redacted
}

// GoString implements fmt.GoStringer, for %#v.
func (String) GoString() string {
	return redacted
}

// Format implements fmt.Formatter, for every verb and flag.
func (String) Format(f fmt.State, _ rune) {
	_, _ = io.WriteString(f, redacted)
}

// LogValue implements slog.LogValuer.
func (String) LogValue() slog.Value {
	return slog.StringValue(redacted)
}

// MarshalJSON implements json.Marshaler.
func (String) MarshalJSON() ([]byte, error) {
	return json.Marshal(redacted)
}

// MarshalText implements encoding.TextMarshaler.
func (String) MarshalText() ([]byte, error) {
	return []byte(redacted), nil
}
