package matrix

import (
	"encoding/json"
	"fmt"
)

// RawMessage is the raw JSON of an event content block. Repositories persist
// content verbatim so unknown fields survive a round trip.
type RawMessage = json.RawMessage

// Object is an arbitrary JSON object, used for small inline payloads such as
// unsigned blocks and filters.
type Object = map[string]any

// Array is an arbitrary JSON array.
type Array = []any

// ThreePID is one third-party identifier - an email address or a phone number -
// linked to a Matrix account. medium is "email" or "msisdn".
type ThreePID struct {
	Medium      string `json:"medium"`
	Address     string `json:"address"`
	AddedAt     int64  `json:"added_at,omitempty"`
	ValidatedAt int64  `json:"validated_at,omitempty"`
}

// MustParseObject decodes raw into a generic object, returning an empty object
// for invalid or empty input.
func MustParseObject(raw []byte) Object {
	out := Object{}
	if len(raw) == 0 {
		return out
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return Object{}
	}
	return out
}

// WholeNumber reads an integer out of a value that came from decoded JSON. It takes
// the three shapes an integer arrives in - int64 and int from a value this server
// built itself, json.Number from a decoder told to keep numbers exact - and answers
// anything else in wording meant to sit behind a field name, so a caller can write
// `the transaction's origin_server_ts is not a number: yesterday`.
//
// A float64 is deliberately not accepted. A sender that means a whole number sends
// one; a value that reached this server as a float has either been through a
// JavaScript client that lost the digits or is not the number the field claims, and
// silently rounding it is how a timestamp arrives a second off. A caller that wants
// to accept a whole float - room version 1's power levels allow one - says so
// itself, on top of this.
func WholeNumber(value any) (int64, error) {
	switch typed := value.(type) {
	case int64:
		return typed, nil
	case int:
		return int64(typed), nil
	case json.Number:
		parsed, err := typed.Int64()
		if err != nil {
			return 0, fmt.Errorf("is not a whole number: %s", typed.String())
		}
		return parsed, nil
	default:
		return 0, fmt.Errorf("is not a number: %v", value)
	}
}
