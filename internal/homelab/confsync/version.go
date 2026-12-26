package confsync

import (
	"strconv"
	"strings"
)

// compatible returns true if a server with the version own can apply a bundle
// from a server with the version other.
//
// The bundle holds data in the form of the HTTP API.  Upstream can change the
// API in a minor release and does not change it in a patch release.  So two
// versions are compatible when their major and minor numbers are the same.  A
// version that does not have the form "v1.2..." is only compatible with
// itself.
func compatible(own, other string) (ok bool) {
	if own == other {
		return true
	}

	ownMajor, ownMinor, ok := majorMinor(own)
	if !ok {
		return false
	}

	otherMajor, otherMinor, ok := majorMinor(other)
	if !ok {
		return false
	}

	return ownMajor == otherMajor && ownMinor == otherMinor
}

// majorMinor returns the major and minor numbers of a version of the form
// "v1.2", "v1.2.3", or "v1.2.3-home.4".
func majorMinor(v string) (major, minor uint64, ok bool) {
	rest, ok := strings.CutPrefix(v, "v")
	if !ok {
		return 0, 0, false
	}

	parts := strings.SplitN(rest, ".", 3)
	if len(parts) < 2 {
		return 0, 0, false
	}

	major, err := strconv.ParseUint(parts[0], 10, 32)
	if err != nil {
		return 0, 0, false
	}

	// The minor number can be the last part, with a suffix: "v1.2-beta".
	minorText, _, _ := strings.Cut(parts[1], "-")
	minorText, _, _ = strings.Cut(minorText, "+")

	minor, err = strconv.ParseUint(minorText, 10, 32)
	if err != nil {
		return 0, 0, false
	}

	return major, minor, true
}
