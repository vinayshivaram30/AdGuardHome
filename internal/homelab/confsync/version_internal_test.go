package confsync

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestCompatible(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		own   string
		other string
		want  assert.BoolAssertionFunc
	}{
		{own: "v1.0.3-home.3", other: "v1.0.3-home.3", want: assert.True},
		{own: "v1.0.3-home.3", other: "v1.0.3-home.9", want: assert.True},
		{own: "v1.0.3-home.3", other: "v1.0.4", want: assert.True},
		{own: "v1.0.3", other: "v1.0", want: assert.True},
		{own: "v1.0.3", other: "v1.0-beta.1", want: assert.True},
		{own: "v1.0.3-home.3", other: "v1.1.0-home.1", want: assert.False},
		{own: "v1.0.3", other: "v2.0.3", want: assert.False},
		{own: "v1.0.3", other: "v10.0.3", want: assert.False},
		{own: "v1.0.3", other: "1.0.3", want: assert.False},
		{own: "v1.0.3", other: "", want: assert.False},
		{own: "v1.0.3", other: "v1", want: assert.False},
		{own: "v1.0.3", other: "vx.0.3", want: assert.False},
		{own: "v1.0.3", other: "v1.x.3", want: assert.False},
		{own: "dev", other: "v1.0.3", want: assert.False},
		// A version without the usual form is only compatible with itself.
		{own: "dev", other: "dev", want: assert.True},
		{own: "", other: "", want: assert.True},
	}

	for _, tc := range testCases {
		t.Run(tc.own+"_"+tc.other, func(t *testing.T) {
			t.Parallel()

			tc.want(t, compatible(tc.own, tc.other))
			tc.want(t, compatible(tc.other, tc.own), "the rule must be the same in both directions")
		})
	}
}
