package confsync

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"

	"github.com/AdguardTeam/golibs/errors"
)

// canonical returns the canonical form of the JSON value data.  Two values
// with the same meaning for the settings have the same canonical form:
//
//   - the keys of an object are sorted;
//   - a key with the value null, with an empty array, or with an empty object
//     is removed, because the API of the server gives any of the three for a
//     list that has no items;
//   - for the same reason, a value that is itself an empty array or an empty
//     object becomes null;
//   - numbers keep their text.
//
// The order of the items of an array is kept, because it has a meaning for
// some settings, for example for the filtering rules.
func canonical(data []byte) (canon []byte, err error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()

	var v any
	err = dec.Decode(&v)
	if err != nil {
		return nil, fmt.Errorf("decoding: %w", err)
	}

	if dec.More() {
		return nil, errors.Error("decoding: unexpected data after the value")
	}

	v = normalize(v)
	if isEmpty(v) {
		v = nil
	}

	canon, err = json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("encoding: %w", err)
	}

	return canon, nil
}

// normalize returns v without the empty members of objects, see [canonical].
func normalize(v any) (res any) {
	switch v := v.(type) {
	case map[string]any:
		m := make(map[string]any, len(v))
		for k, item := range v {
			item = normalize(item)
			if !isEmpty(item) {
				m[k] = item
			}
		}

		return m
	case []any:
		arr := make([]any, 0, len(v))
		for _, item := range v {
			arr = append(arr, normalize(item))
		}

		return arr
	default:
		return v
	}
}

// isEmpty returns true if v is null, an empty array, or an empty object.
func isEmpty(v any) (ok bool) {
	switch v := v.(type) {
	case nil:
		return true
	case map[string]any:
		return len(v) == 0
	case []any:
		return len(v) == 0
	default:
		return false
	}
}

// sameSettings returns true if the JSON values a and b have the same canonical
// form.
func sameSettings(a, b []byte) (ok bool, err error) {
	ca, err := canonical(a)
	if err != nil {
		return false, err
	}

	cb, err := canonical(b)
	if err != nil {
		return false, err
	}

	return bytes.Equal(ca, cb), nil
}

// fingerprint returns the hexadecimal SHA-256 hash of the parts, each with its
// length in front, so that different lists of parts give different hashes.
func fingerprint(parts ...[]byte) (hash string) {
	h := sha256.New()
	for _, p := range parts {
		_, _ = fmt.Fprintf(h, "%d:", len(p))
		_, _ = h.Write(p)
	}

	return hex.EncodeToString(h.Sum(nil))
}
