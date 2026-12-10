// Package validation holds the rules for values a request names that more than one request type checks, with no
// dependency on the HTTP transport.
package validation

import (
	"strings"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/validation/field"
)

// reservedUserIDPrefix starts the user ids Stream keeps for itself, such as anonymous users'.
const reservedUserIDPrefix = "!"

// ReservedUserID reports whether id, with the spaces around it trimmed, is one Stream keeps for itself.
func ReservedUserID(id string) bool {
	return strings.HasPrefix(strings.TrimSpace(id), reservedUserIDPrefix)
}

// UserID refuses a user id that Stream keeps for itself, and returns nil for any other. name is the field the id came
// in, and the error names it.
//
// Why: the router acts as the ids it is handed with the app's own credentials. Chat refuses storing a reserved id
// on its own writes, but not the token the router signs locally or the call it joins, so the router checks them
// where they come in.
func UserID(name, id string) *field.Error {
	if !ReservedUserID(id) {
		return nil
	}
	return field.Invalid(name, `must not start with "`+reservedUserIDPrefix+`"`, id)
}
