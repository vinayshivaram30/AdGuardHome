package confsync

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/AdguardTeam/AdGuardHome/internal/homelab/localapi"
)

// Bundle is the data that a follower fetches from the main server.
type Bundle struct {
	// Sections maps the name of a section to its settings on the main server,
	// in the form in which the API of the server gives them.
	Sections map[string]json.RawMessage `json:"sections"`

	// Version is the version of the main server.
	Version string `json:"version"`

	// Schema is the version of the format of the bundle, see [SchemaVersion].
	Schema int `json:"schema"`
}

// buildBundle reads the sections from the API of this server.
func buildBundle(
	ctx context.Context,
	api *localapi.API,
	sections []section,
	ver string,
) (b *Bundle, err error) {
	b = &Bundle{
		Sections: make(map[string]json.RawMessage, len(sections)),
		Version:  ver,
		Schema:   SchemaVersion,
	}

	for _, s := range sections {
		var state json.RawMessage
		state, err = s.read(ctx, api)
		if err != nil {
			return nil, fmt.Errorf("section %q: %w", s.name(), err)
		}

		b.Sections[s.name()] = state
	}

	return b, nil
}

// fingerprint returns a hash of the bundle that only changes when the meaning
// of the bundle changes, see [canonical].
func (b *Bundle) fingerprint() (hash string, err error) {
	names := make([]string, 0, len(b.Sections))
	for name := range b.Sections {
		names = append(names, name)
	}

	slices.Sort(names)

	parts := [][]byte{
		fmt.Appendf(nil, "schema=%d", b.Schema),
		[]byte(b.Version),
	}

	for _, name := range names {
		var canon []byte
		canon, err = canonical(b.Sections[name])
		if err != nil {
			return "", fmt.Errorf("section %q: %w", name, err)
		}

		parts = append(parts, []byte(name), canon)
	}

	return fingerprint(parts...), nil
}

// validate returns an error if a server with the version ownVersion and the
// sections must not apply the bundle.  An error of type *versionError means
// that the bundle is good but comes from a version that is not compatible.
func (b *Bundle) validate(ownVersion string, sections []section) (err error) {
	if b.Schema != SchemaVersion || !compatible(ownVersion, b.Version) {
		return &versionError{
			ownVersion:  ownVersion,
			mainVersion: b.Version,
			mainSchema:  b.Schema,
		}
	}

	for _, s := range sections {
		state, ok := b.Sections[s.name()]
		if !ok {
			return fmt.Errorf("bundle has no section %q", s.name())
		}

		_, err = canonical(state)
		if err != nil {
			return fmt.Errorf("section %q: %w", s.name(), err)
		}
	}

	return nil
}

// versionError is the error for a bundle from a main server whose version or
// schema is not compatible with this server.
type versionError struct {
	ownVersion  string
	mainVersion string
	mainSchema  int
}

// type check
var _ error = (*versionError)(nil)

// Error implements the error interface for *versionError.
func (err *versionError) Error() (msg string) {
	return fmt.Sprintf(
		"main server has version %q and schema %d, this server has version %q and schema %d",
		err.mainVersion,
		err.mainSchema,
		err.ownVersion,
		SchemaVersion,
	)
}
