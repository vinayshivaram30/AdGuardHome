package confsync

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCanonical(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name string
		in   string
		want string
	}{{
		name: "sorts_keys",
		in:   `{"b":1,"a":{"d":true,"c":"x"}}`,
		want: `{"a":{"c":"x","d":true},"b":1}`,
	}, {
		name: "removes_empty_members",
		in:   `{"a":null,"b":[],"c":{},"d":{"e":null},"f":[1]}`,
		want: `{"f":[1]}`,
	}, {
		name: "keeps_false_zero_and_empty_string",
		in:   `{"a":false,"b":0,"c":""}`,
		want: `{"a":false,"b":0,"c":""}`,
	}, {
		name: "keeps_array_order",
		in:   `["b","a","c"]`,
		want: `["b","a","c"]`,
	}, {
		name: "keeps_empty_items_of_arrays",
		in:   `[null,[],{"a":null},"x"]`,
		want: `[null,[],{},"x"]`,
	}, {
		name: "keeps_number_text",
		in:   `{"big":12345678901234567890,"frac":0.10}`,
		want: `{"big":12345678901234567890,"frac":0.10}`,
	}, {
		name: "empty_array_is_null",
		in:   `[]`,
		want: `null`,
	}, {
		name: "empty_object_is_null",
		in:   `{"a":[]}`,
		want: `null`,
	}, {
		name: "null",
		in:   ` null `,
		want: `null`,
	}}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := canonical([]byte(tc.in))
			require.NoError(t, err)
			assert.Equal(t, tc.want, string(got))
		})
	}
}

func TestCanonical_bad(t *testing.T) {
	t.Parallel()

	for _, in := range []string{``, `{`, `{"a":1} {"b":2}`, `not json`} {
		_, err := canonical([]byte(in))
		assert.Error(t, err, "input %q", in)
	}
}

func TestSameSettings(t *testing.T) {
	t.Parallel()

	same, err := sameSettings(
		[]byte(`{"ids":["a","b"],"schedule":{"time_zone":"UTC"},"extra":[]}`),
		[]byte(`{"schedule":{"time_zone":"UTC","mon":null},"ids":["a","b"]}`),
	)
	require.NoError(t, err)
	assert.True(t, same)

	same, err = sameSettings([]byte(`{"ids":["a","b"]}`), []byte(`{"ids":["b","a"]}`))
	require.NoError(t, err)
	assert.False(t, same, "the order of a list is a part of the settings")

	_, err = sameSettings([]byte(`{`), []byte(`{}`))
	assert.Error(t, err)

	_, err = sameSettings([]byte(`{}`), []byte(`{`))
	assert.Error(t, err)
}

func TestFingerprint(t *testing.T) {
	t.Parallel()

	a := fingerprint([]byte("ab"), []byte("c"))
	b := fingerprint([]byte("a"), []byte("bc"))

	assert.Len(t, a, 64)
	assert.NotEqual(t, a, b, "the borders of the parts are a part of the hash")
	assert.Equal(t, a, fingerprint([]byte("ab"), []byte("c")))
}
